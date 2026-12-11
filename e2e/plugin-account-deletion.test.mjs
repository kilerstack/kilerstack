// The account-deletion catalog plugin (plugins/account-deletion) in a real
// project: users signed up through auth ask for deletion with their JWTs;
// the cron procedure deletes them one transaction at a time. The panel page
// Requests (a ui function) approves, rejects and deletes.
//
//   KILERSTACK_FUNCTIONS=builtin KILERSTACK_FUNCTIONS_IMAGE=<local image> node --test plugin-account-deletion.test.mjs
import { test, before, after } from 'node:test'
import assert from 'node:assert/strict'
import crypto from 'node:crypto'
import { startServer, createProject, deleteProject } from './helpers/server.mjs'
import { BUILTIN, pluginContext, sqlAs, pluginLogin, sleep, findBlock } from './helpers/plugins.mjs'

const ID = 'account-deletion'
const S = 'plugin_account_deletion'
const stamp = Date.now()
const b = { skip: !BUILTIN && 'needs KILERSTACK_FUNCTIONS=builtin' }
let srv, proj, ctx, login

const q = (sql) => sqlAs(proj.ref, sql)
const asPlugin = (sql) => sqlAs(proj.ref, sql, login)
const fn = (slug, user, opts = {}) => ctx.fn(`${ID}-${slug}`, { jwt: user?.jwt, method: 'POST', ...opts })
const admin = (body, jwt) => ctx.fn(`${ID}-admin`, { jwt: jwt ?? proj.serviceKey, body })
const userExists = (u) => q(`select count(*) from auth.users where id = '${u.id}'`) === '1'
const hash = (id) => crypto.createHash('sha256').update(id).digest('hex')

// newUser signs up a user with a profile row that must cascade.
async function newUser() {
  const u = await ctx.signUp()
  q(`insert into public.ad_profiles (id, name) values ('${u.id}', 'p')`)
  return u
}
const makeDue = (reqId, minutesAgo = 1) => q(`update ${S}.requests set due_at = now() - interval '${minutesAgo} minutes' where id = ${reqId}`)

before(async () => {
  srv = await startServer()
  proj = await createProject(srv, `e2e-account-deletion-${stamp}`)
  ctx = await pluginContext(srv, proj)
  login = pluginLogin(proj.ref, ID)
  q(`create table public.ad_profiles (id uuid primary key references auth.users (id) on delete cascade, name text);
     create table public.ad_blocker (user_id uuid references auth.users (id) on delete restrict)`)
})

after(async () => {
  await ctx?.close()
  if (proj) await deleteProject(srv, proj.ref).catch(() => {})
  await srv?.stop()
})

test('installs from the embedded catalog with its permissions and the cron job', b, async () => {
  const dry = await ctx.api('POST', '/install-from-catalog?dry_run=true', { id: ID })
  assert.equal(dry.status, 200, dry.text)
  assert.deepEqual(dry.json.permissions, ['read:auth.users(id)', 'write:auth.users', 'cron'])
  const r = await ctx.installCatalog(ID)
  assert.equal(r.status, 'installed')
  assert.equal((await ctx.health(ID)).healthy, true)
  assert.equal(q(`select schedule || ' ' || username from cron.job where jobname = 'plugin:${ID}:process-due'`), `*/10 * * * * ${login}`)
})

test('the plugin can delete users but cannot read their e-mail or password hash', b, async () => {
  const u = await newUser()
  assert.equal(asPlugin(`select count(*) from auth.users where id = '${u.id}'`), '1', 'id is readable')
  for (const sql of ['select email from auth.users', 'select encrypted_password from auth.users', 'select * from auth.users',
    'select phone from auth.users', `delete from auth.users where id = '${u.id}' returning email`,
    `update auth.users set email = email where id = '${u.id}' returning encrypted_password`,
    'select * from auth.identities', 'select * from public.ad_profiles']) {
    assert.throws(() => asPlugin(sql), /permission denied/, sql)
  }
  assert.ok(userExists(u), 'the failed statements changed nothing')
})

test('request, status and cancel with the user JWT; a request is idempotent while open', b, async () => {
  const u = await newUser()
  assert.equal((await fn('request', null)).status, 401, 'the anon key is not a user')
  assert.equal((await fn('request', u, { body: '{bad' })).status, 400)
  assert.equal((await fn('request', u, { body: { reason: 'x'.repeat(1001) } })).status, 400)
  let r = await fn('request', u, { body: { reason: 'too many apps' } })
  assert.equal(r.status, 200, r.text)
  const first = r.json.request
  assert.equal(first.status, 'requested')
  assert.equal(first.reason, 'too many apps')
  const days = (Date.parse(first.due_at) - Date.parse(first.requested_at)) / 86400e3
  assert.ok(Math.abs(days - 7) < 0.01, `grace 7 days, got ${days}`)
  r = await fn('request', u, { body: { reason: 'again' } })
  assert.equal(r.json.request.id, first.id, 'the open request comes back')
  r = await fn('request', u)
  assert.equal(r.json.request.id, first.id, 'an empty body is fine')
  r = await fn('status', u, { method: 'GET' })
  assert.equal(r.json.request.id, first.id)
  assert.equal('error' in r.json.request, false, 'the user never sees error text')
  r = await fn('cancel', u)
  assert.equal(r.status, 200, r.text)
  assert.equal(r.json.request.status, 'cancelled')
  assert.equal((await fn('cancel', u)).status, 404)
  assert.equal((await fn('status', u, { method: 'GET' })).json.request.status, 'cancelled')
  r = await fn('request', u)
  assert.notEqual(r.json.request.id, first.id, 'a new request after a cancel')
  await fn('cancel', u)
  // Another user sees only their own request.
  const other = await newUser()
  assert.equal((await fn('status', other, { method: 'GET' })).json.request, null)
  assert.ok(userExists(u))
})

test('grace 0 in auto mode deletes at once; the app rows cascade; the audit has only a hash', b, async () => {
  await ctx.settings(ID, { grace_days: 0 })
  const u = await newUser()
  const r = await fn('request', u, { body: { reason: 'bye' } })
  assert.equal(r.status, 200, r.text)
  assert.equal(r.json.request.status, 'completed')
  assert.equal(userExists(u), false)
  assert.equal(q(`select count(*) from public.ad_profiles where id = '${u.id}'`), '0', 'on delete cascade')
  assert.equal(q(`select count(*) from auth.identities where user_id = '${u.id}'`), '0')
  assert.equal(q(`select user_hash || '|' || grace_days || '|' || mode from ${S}.audit order by id desc limit 1`), `${hash(u.id)}|0|auto`)
  assert.equal(q(`select coalesce(user_id::text, 'null') || '|' || reason from ${S}.requests where id = ${r.json.request.id}`), 'null|',
    'anonymize_audit clears the user id and reason')
  assert.equal(q(`select count(*) from ${S}.audit where user_hash like '%${u.id}%'`), '0')
  // anonymize_audit off keeps the user id on the request row.
  await ctx.settings(ID, { anonymize_audit: false })
  const k = await newUser()
  const rk = await fn('request', k, { body: { reason: 'keep' } })
  assert.equal(rk.json.request.status, 'completed')
  assert.equal(q(`select user_id || '|' || reason from ${S}.requests where id = ${rk.json.request.id}`), `${k.id}|keep`)
  await ctx.settings(ID, { grace_days: null, anonymize_audit: null })
})

test('process_due: cancelled requests stay, a failure marks only its own request, the others go on', b, async () => {
  const [a, bb, c, d, notDue] = [await newUser(), await newUser(), await newUser(), await newUser(), await newUser()]
  q(`insert into public.ad_blocker (user_id) values ('${c.id}')`)
  const ids = {}
  for (const [k, u] of Object.entries({ a, bb, c, d, notDue })) ids[k] = (await fn('request', u)).json.request.id
  await fn('cancel', bb)
  makeDue(ids.c, 3) // the failing one first
  makeDue(ids.a, 2)
  makeDue(ids.bb, 2)
  makeDue(ids.d, 1)
  asPlugin(`call ${S}.process_due()`)
  const st = (id) => q(`select status from ${S}.requests where id = ${id}`)
  assert.equal(st(ids.a), 'completed')
  assert.equal(st(ids.bb), 'cancelled')
  assert.equal(st(ids.c), 'failed')
  assert.equal(st(ids.d), 'completed', 'the request after the failure was processed')
  assert.equal(st(ids.notDue), 'requested', 'not due yet')
  assert.match(q(`select error from ${S}.requests where id = ${ids.c}`), /foreign key/)
  assert.deepEqual([userExists(a), userExists(bb), userExists(c), userExists(d), userExists(notDue)], [false, true, true, false, true])
  assert.equal(q(`select count(*) from public.ad_profiles where id = '${c.id}'`), '1', 'the failed deletion rolled back')
  // A failed request is not retried by the job; the user sees it as open.
  asPlugin(`call ${S}.process_due()`)
  assert.equal(st(ids.c), 'failed')
  assert.equal((await fn('status', c, { method: 'GET' })).json.request.status, 'failed')
  // The operator fixes the data and deletes now.
  q(`delete from public.ad_blocker where user_id = '${c.id}'`)
  const r = await admin({ action: 'delete-now', id: ids.c })
  assert.equal(r.status, 200, r.text)
  assert.equal(r.json.request.status, 'completed')
  assert.equal(userExists(c), false)
  await fn('cancel', notDue)
})

test('manual mode waits for the approval; reject and delete-now; only service_role may use admin', b, async () => {
  await ctx.settings(ID, { mode: 'manual', grace_days: 0 })
  const [e, f, g] = [await newUser(), await newUser(), await newUser()]
  const re = await fn('request', e)
  assert.equal(re.json.request.status, 'requested', 'manual mode does not delete at once, even with grace 0')
  const rf = (await fn('request', f)).json.request
  const rg = (await fn('request', g)).json.request
  asPlugin(`call ${S}.process_due()`)
  assert.ok(userExists(e), 'due but not approved')
  assert.equal((await admin({ action: 'list' }, e.jwt)).status, 403, 'user JWT')
  assert.equal((await ctx.fn(`${ID}-admin`, { body: { action: 'list' } })).status, 403, 'anon key')
  for (const [body, status] of [[{ action: 'approve', id: 'x' }, 400], [{ action: 'approve', id: 999999 }, 404], [{ action: 'zap' }, 400],
    [{ action: 'list', status: 'nope' }, 400], [{ action: 'list', limit: 0 }, 400]]) {
    assert.equal((await admin(body)).status, status, JSON.stringify(body))
  }
  let r = await admin({ action: 'list', status: 'requested' })
  assert.ok(r.json.requests.some((x) => x.id === re.json.request.id))
  r = await admin({ action: 'approve', id: re.json.request.id })
  assert.equal(r.json.request.status, 'approved')
  assert.equal((await admin({ action: 'approve', id: re.json.request.id })).status, 409, 'approve twice')
  asPlugin(`call ${S}.process_due()`)
  assert.equal(userExists(e), false, 'approved and due: deleted')
  r = await admin({ action: 'reject', id: rf.id, note: 'support case' })
  assert.equal(r.json.request.status, 'cancelled')
  assert.equal(r.json.request.note, 'rejected by an operator: support case')
  assert.equal((await fn('status', f, { method: 'GET' })).json.request.status, 'cancelled')
  r = await admin({ action: 'delete-now', id: rg.id })
  assert.equal(r.json.request.status, 'completed')
  assert.deepEqual([userExists(f), userExists(g)], [true, false])
  assert.equal((await admin({ action: 'delete-now', id: rg.id })).status, 409, 'not open any more')
  await ctx.settings(ID, { mode: null, grace_days: null })
})

test('the cron job runs process_due as the plugin login, one commit per user', b, async () => {
  const u = await newUser()
  const id = (await fn('request', u)).json.request.id
  makeDue(id)
  q(`update cron.job set schedule = '2 seconds' where jobname = 'plugin:${ID}:process-due'`)
  const end = Date.now() + 60000
  while (userExists(u)) {
    if (Date.now() > end) assert.fail('the cron job did not delete the user')
    await sleep(500)
  }
  assert.equal(q(`select status from ${S}.requests where id = ${id}`), 'completed')
  const run = q(`select d.status || '|' || d.username from cron.job_run_details d join cron.job j using (jobid)
    where j.jobname = 'plugin:${ID}:process-due' order by d.runid desc limit 1`)
  assert.equal(run, `succeeded|${login}`)
  q(`update cron.job set schedule = '*/10 * * * *' where jobname = 'plugin:${ID}:process-due'`)
})

test('ui page Requests: stats, status tabs, paging, approve, reject, delete now, details', b, async () => {
  await ctx.settings(ID, { mode: 'manual', grace_days: 3 })
  const [h, i, j] = [await newUser(), await newUser(), await newUser()]
  const [rh, ri, rj] = [(await fn('request', h)).json.request, (await fn('request', i)).json.request, (await fn('request', j)).json.request]
  const ui = (body) => ctx.ui(ID, 'requests', body)
  let a = await ui({})
  const st = Object.fromEntries(findBlock(a.blocks, (x) => x.type === 'stats').items.map((x) => [x.label, x.value]))
  assert.equal(st.Open, 3)
  let t = findBlock(a.blocks, (x) => x.type === 'table')
  assert.deepEqual(t.rows.map((r) => r.id).sort(), [rh.id, ri.id, rj.id].sort())
  assert.deepEqual(t.paging, { page: 1, page_size: 25, total: 3, action: 'page' })
  assert.deepEqual(t.rows[0].status, { text: 'requested', tone: 'info' })
  assert.match(t.row_actions.find((x) => x.action === 'delete_now').confirm, /cannot be undone/)
  // Approve one; the tab "Approved" then lists it (the tab is kept in the signed state).
  a = await ui({ action: 'approve', state: a.state, values: { id: rh.id } })
  assert.equal(a.toast.text, `Approved request ${rh.id}`)
  assert.equal((await ui({ action: 'approve', state: a.state, values: { id: rh.id } })).toast.tone, 'warn', 'approve twice')
  a = await ui({ action: 'tab', state: a.state, values: { tab: 'approved' } })
  assert.equal(findBlock(a.blocks, (x) => x.type === 'tabs').active, 'approved')
  assert.deepEqual(findBlock(a.blocks, (x) => x.type === 'table').rows.map((r) => r.id), [rh.id])
  const kept = await ui({ state: a.state })
  assert.equal(findBlock(kept.blocks, (x) => x.type === 'tabs').active, 'approved', 'the state brings the tab back')
  // Paging past the end gives an empty page; the panel sends {page, page_size}.
  t = findBlock((await ui({ action: 'page', state: a.state, values: { page: 2, page_size: 25 } })).blocks, (x) => x.type === 'table')
  assert.equal(t.paging.page, 2)
  assert.equal(t.rows.length, 0)
  // Reject and delete now; details open a dialog.
  a = await ui({ action: 'reject', values: { id: ri.id } })
  assert.equal(a.toast.text, `Rejected request ${ri.id}`)
  // The note names the caller (here the admin token) for the audit trail.
  assert.match(q(`select status || '|' || note from ${S}.requests where id = ${ri.id}`), /^cancelled\|rejected by e2e-plugin-\S+ in the panel$/)
  a = await ui({ action: 'delete_now', values: { id: rj.id } })
  assert.equal(a.toast.text, `Deleted the user of request ${rj.id}`)
  assert.equal(userExists(j), false)
  a = await ui({ action: 'detail', values: { id: rj.id } })
  const m = findBlock(a.blocks, (x) => x.type === 'modal')
  assert.equal(m.open, true)
  assert.equal(findBlock(m.blocks, (x) => x.type === 'json').value.status, 'completed')
  assert.equal((await ui({ action: 'detail', values: { id: 'x' } })).toast.tone, 'warn')
  // The ui function is for the panel only.
  assert.equal((await ctx.fn(`${ID}-ui`, { jwt: proj.serviceKey, body: { ui: 1, page: 'requests', action: 'delete_now', values: { id: rh.id } } })).status, 404)
  assert.ok(userExists(h))
  await admin({ action: 'reject', id: rh.id })
  await ctx.settings(ID, { mode: null, grace_days: null })
})

test('Overview page counts open, due, completed and failed requests', b, async () => {
  const p = await ctx.page(ID, 'overview')
  const stats = Object.fromEntries(p.blocks[0].items.map((i) => [i.label, Number(i.value)]))
  assert.equal(stats['Completed (30 days)'], Number(q(`select count(*) from ${S}.audit`)))
  assert.ok(stats['Completed (30 days)'] >= 7, JSON.stringify(stats))
  assert.equal(stats.Failed, 0)
  const table = p.blocks.find((x) => x.type === 'table')
  assert.ok(!table.error, table.error)
  assert.ok(table.rows.length > 0)
})

test('uninstall removes the grants on auth.users and the cron job', b, async () => {
  await ctx.uninstall(ID)
  assert.equal(q(`select count(*) from cron.job where jobname like 'plugin:${ID}:%'`), '0')
  assert.equal(q("select count(*) from pg_policy where polname like 'plugin_account_deletion_%'"), '0')
  assert.equal(q(`select count(*) from pg_roles where rolname = '${login}'`), '0')
})
