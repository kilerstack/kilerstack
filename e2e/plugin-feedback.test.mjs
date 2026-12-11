// The feedback catalog plugin (plugins/feedback) in a real project: submit with
// the anon key and with a user's JWT, input and size checks, the rate limits
// per user and per address (a client cannot dodge the address limit with its
// own X-Forwarded-For), no stored address, and the panel page with triage,
// bulk changes and the CSV download.
//
//   KILERSTACK_FUNCTIONS=builtin KILERSTACK_FUNCTIONS_IMAGE=<local image> node --test plugin-feedback.test.mjs
import { test, before, after } from 'node:test'
import assert from 'node:assert/strict'
import { startServer, createProject, deleteProject } from './helpers/server.mjs'
import { BUILTIN, pluginContext, sqlAs, findBlock } from './helpers/plugins.mjs'

const ID = 'feedback'
const S = 'plugin_feedback'
const stamp = Date.now()
const b = { skip: !BUILTIN && 'needs KILERSTACK_FUNCTIONS=builtin' }
let srv, proj, ctx, alice, bob

const q = (sql) => sqlAs(proj.ref, sql)
const submit = (body, { jwt, headers } = {}) => ctx.fn(`${ID}-submit`, { jwt, body, headers })
const ui = (body) => ctx.ui(ID, 'reports', body)

before(async () => {
  srv = await startServer()
  proj = await createProject(srv, `e2e-feedback-${stamp}`)
  ctx = await pluginContext(srv, proj)
})

after(async () => {
  await ctx?.close()
  if (proj) await deleteProject(srv, proj.ref).catch(() => {})
  await srv?.stop()
})

test('install', b, async () => {
  const r = await ctx.installCatalog(ID)
  assert.deepEqual(r.permissions, ['read:auth.users(email,id)'])
  assert.equal(r.status, 'installed')
  assert.equal((await ctx.health(ID)).healthy, true)
  await ctx.settings(ID, { per_ip_per_hour: 1000 })
  alice = await ctx.signUp()
  bob = await ctx.signUp()
})

test('submit: anonymous and signed in; input checks; a body over the limit answers 413', b, async () => {
  let r = await submit({ category: 'bug', message: 'Crash on save', app_version: '1.2.3', device: 'Pixel 8', screenshot_path: 'feedback/2026/12/a.png' })
  assert.equal(r.status, 200, r.text)
  assert.equal(q(`select coalesce(user_id::text, '-') || '|' || category || '|' || screenshot_path from ${S}.items where id = ${r.json.id}`),
    '-|bug|feedback/2026/12/a.png')
  r = await submit({ category: 'idea', message: 'Dark mode', contact: 'a@example.com' }, { jwt: alice.jwt })
  assert.equal(q(`select user_id from ${S}.items where id = ${r.json.id}`), alice.id)
  for (const [body, msg] of [[{ category: 'rant', message: 'x' }, /category must be one of bug, idea, question, other/],
    [{ category: 'bug' }, /message is required/], [{ category: 'bug', message: '   ' }, /message must be text/],
    [{ category: 'bug', message: 'x'.repeat(4001) }, /message must be text of 1-4000/], [{ category: 'bug', message: 'x', app_version: 'v'.repeat(51) }, /app_version/],
    [{ category: 'bug', message: 'x', device: 7 }, /device/], [{ category: 'bug', message: 'x', screenshot_path: '../../etc/passwd' }, /screenshot_path must be a storage path/],
    [{ category: 'bug', message: 'x', screenshot_path: 'feedback/../secret.png' }, /screenshot_path/], [{ category: 'bug', message: 'x', screenshot_path: 'https://evil.example/x.png' }, /screenshot_path/],
    [[1], /JSON object/]]) {
    r = await submit(body)
    assert.equal(r.status, 400, `${JSON.stringify(body).slice(0, 60)}: ${r.text}`)
    assert.match(r.json.error, msg)
  }
  r = await submit({ category: 'bug', message: 'x'.repeat(17 * 1024) })
  assert.equal(r.status, 413)
  await ctx.settings(ID, { categories: 'bug,praise', max_body_kb: 32, max_message: 20000 })
  assert.equal((await submit({ category: 'praise', message: 'x'.repeat(17 * 1024) })).status, 200)
  assert.equal((await submit({ category: 'idea', message: 'x' })).status, 400)
  await ctx.settings(ID, { categories: null, max_body_kb: null, max_message: null })
  // The address is never stored, only a salted hash.
  assert.equal(q(`select count(*) from information_schema.columns where table_schema = '${S}' and column_name ~ '^(ip|address|remote)' and column_name <> 'ip_hash'`), '0')
  assert.match(q(`select ip_hash from ${S}.items order by id desc limit 1`), /^[0-9a-f]{64}$/)
})

test('rate limits: per user, then per address; a forged X-Forwarded-For does not help', b, async () => {
  await ctx.settings(ID, { per_user_per_hour: 3 })
  let ok = 0
  for (let i = 0; i < 5; i++) {
    const r = await submit({ category: 'bug', message: `b${i}` }, { jwt: bob.jwt })
    if (r.status === 200) ok++
    else {
      assert.equal(r.status, 429)
      assert.match(r.json.error, /at most 3 reports per hour per user/)
    }
  }
  assert.equal(ok, 3)
  assert.equal((await submit({ category: 'bug', message: 'other user' }, { jwt: alice.jwt })).status, 200, 'another user still may')
  // Per address: every request of this test comes from one address.
  const used = Number(q(`select count(*) from ${S}.items where ip_hash = (select ip_hash from ${S}.items order by id desc limit 1) and created_at > now() - interval '1 hour'`))
  await ctx.settings(ID, { per_ip_per_hour: used + 2, per_user_per_hour: 100 })
  assert.equal((await submit({ category: 'bug', message: 'ip 1' })).status, 200)
  assert.equal((await submit({ category: 'bug', message: 'ip 2' }, { headers: { 'x-forwarded-for': '203.0.113.9' } })).status, 200)
  let r = await submit({ category: 'bug', message: 'ip 3' }, { headers: { 'x-forwarded-for': '203.0.113.10' } })
  assert.equal(r.status, 429, r.text)
  assert.match(r.json.error, /from one address/)
  r = await submit({ category: 'bug', message: 'ip 4' }, { jwt: alice.jwt })
  assert.equal(r.status, 429, 'the address limit holds for signed-in users too')
  await ctx.settings(ID, { per_ip_per_hour: 1000, per_user_per_hour: null })
})

test('ui page Feedback: tabs, details with triage (field errors), bulk, CSV with formula guard', b, async () => {
  const evil = (await submit({ category: 'bug', message: '=HYPERLINK("http://evil.example","x"), "quoted"\nline2', contact: '+1 555' }, { jwt: alice.jwt })).json.id
  let a = await ui({})
  const st = Object.fromEntries(findBlock(a.blocks, (x) => x.type === 'stats').items.map((i) => [i.label, i.value]))
  assert.equal(st.New, Number(q(`select count(*) from ${S}.items where status = 'new'`)))
  let t = findBlock(a.blocks, (x) => x.type === 'table')
  assert.equal(t.paging.total, st.New)
  assert.equal(t.rows.find((r) => r.id === evil).reporter, alice.email)
  // Details and triage.
  a = await ui({ action: 'detail', state: a.state, values: { id: evil } })
  const m = findBlock(a.blocks, (x) => x.type === 'modal')
  assert.equal(m.blocks[0].value.user_email, alice.email)
  const f = findBlock(m.blocks, (x) => x.type === 'form')
  assert.deepEqual(f.values, { id: evil })
  a = await ui({ action: 'triage', target: 'triage', state: a.state, values: { id: evil, status: 'closed', note: '' } })
  assert.match(a.errors.status, /Pick one of/)
  assert.equal(findBlock(a.blocks, (x) => x.type === 'modal').open, true, 'the dialog stays open with the error')
  a = await ui({ action: 'triage', state: a.state, values: { id: evil, status: 'in_progress', note: 'Looking at it' } })
  assert.equal(a.toast.text, `Report ${evil}: in_progress`)
  assert.equal(a.close, true)
  assert.equal(q(`select status || '|' || note from ${S}.items where id = ${evil}`), 'in_progress|Looking at it')
  // Tabs and bulk.
  a = await ui({ action: 'tab', state: a.state, values: { tab: 'in_progress' } })
  t = findBlock(a.blocks, (x) => x.type === 'table')
  assert.deepEqual(t.rows.map((r) => r.id), [evil])
  a = await ui({ action: 'tab', state: a.state, values: { tab: 'new' } })
  const ids = findBlock(a.blocks, (x) => x.type === 'table').rows.slice(0, 2).map((r) => String(r.id))
  a = await ui({ action: 'bulk_done', state: a.state, values: { ids } })
  assert.equal(a.toast.text, '2 report(s): done')
  // CSV of the open tab: quoting, the formula guard, the e-mail.
  a = await ui({ action: 'tab', state: a.state, values: { tab: 'all' } })
  const d = await ui({ action: 'csv', state: a.state })
  assert.equal(d.download.mime, 'text/csv')
  assert.equal(d.download.filename, 'feedback-all.csv')
  const lines = d.download.text.split('\n')
  assert.equal(lines[0], 'id,created_at,status,category,message,note,app_version,device,user_id,user_email,contact,screenshot_path')
  assert.equal(lines.length - 2, Number(q(`select count(*) from ${S}.items`)) + 1, 'the quoted message has one line break')
  assert.ok(d.download.text.includes(`"'=HYPERLINK(""http://evil.example"",""x""), ""quoted""\nline2"`), d.download.text.slice(0, 400))
  assert.ok(d.download.text.includes(`,'+1 555,`))
  assert.equal((await ctx.fn(`${ID}-ui`, { jwt: proj.serviceKey, body: { ui: 1, page: 'reports', action: null } })).status, 404)
})

test('uninstall', b, async () => {
  await ctx.uninstall(ID)
  assert.equal(q(`select count(*) from pg_namespace where nspname = '${S}'`), '0')
})
