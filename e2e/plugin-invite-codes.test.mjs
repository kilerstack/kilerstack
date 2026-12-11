// The invite-codes catalog plugin (plugins/invite-codes) in a real project:
// batches from the operator function, redeem with real user JWTs (every
// refusal), parallel redeems against a use limit, the limit on failed tries,
// the has_redeemed export, and the panel page.
//
//   KILERSTACK_FUNCTIONS=builtin KILERSTACK_FUNCTIONS_IMAGE=<local image> node --test plugin-invite-codes.test.mjs
import { test, before, after } from 'node:test'
import assert from 'node:assert/strict'
import crypto from 'node:crypto'
import { startServer, createProject, deleteProject } from './helpers/server.mjs'
import { BUILTIN, pluginContext, sqlAs, pluginLogin, findBlock } from './helpers/plugins.mjs'

const ID = 'invite-codes'
const S = 'plugin_invite_codes'
const stamp = Date.now()
const b = { skip: !BUILTIN && 'needs KILERSTACK_FUNCTIONS=builtin' }
let srv, proj, ctx, alice, bob, carol, beta

const q = (sql) => sqlAs(proj.ref, sql)
const admin = (body, jwt) => ctx.fn(`${ID}-admin`, { jwt: jwt ?? proj.serviceKey, body })
const redeem = (u, code) => ctx.fn(`${ID}-redeem`, { jwt: u.jwt, body: { code } })
const ui = (body) => ctx.ui(ID, 'codes', body)

before(async () => {
  srv = await startServer()
  proj = await createProject(srv, `e2e-invite-${stamp}`)
  ctx = await pluginContext(srv, proj)
})

after(async () => {
  await ctx?.close()
  if (proj) await deleteProject(srv, proj.ref).catch(() => {})
  await srv?.stop()
})

test('install; the admin function makes a batch and checks its input', b, async () => {
  const r = await ctx.installCatalog(ID)
  assert.equal(r.status, 'installed')
  assert.deepEqual(r.exports, ['plugin_invite_codes.has_redeemed(uuid)'])
  alice = await ctx.signUp()
  bob = await ctx.signUp()
  carol = await ctx.signUp()
  assert.equal((await admin({ action: 'create' }, alice.jwt)).status, 403)
  for (const [body, msg] of [[{ action: 'create', count: 0 }, /count must be 1-1000/], [{ action: 'create', prefix: 'bad!' }, /prefix/],
    [{ action: 'create', length: 5 }, /length must be 6-20/], [{ action: 'create', max_uses: 0 }, /max_uses/],
    [{ action: 'create', expires_at: '2000-01-01T00:00:00Z' }, /future/], [{ action: 'create', created_by: 'x' }, /created_by/],
    [{ action: 'create', metadata: [1] }, /metadata/], [{ action: 'disable', codes: [] }, /codes must be/], [{ action: 'zap' }, /action must be/]]) {
    const x = await admin(body)
    assert.equal(x.status, 400, `${JSON.stringify(body)}: ${x.text}`)
    assert.match(x.json.error, msg)
  }
  const c = await admin({ action: 'create', count: 5, prefix: 'beta', max_uses: 1, batch: 'beta', metadata: { plan: 'pro' } })
  assert.equal(c.status, 200, c.text)
  beta = c.json.codes
  assert.equal(beta.length, 5)
  assert.ok(beta.every((x) => /^BETA-[2-9A-HJ-NP-Z]{8}$/.test(x)), beta.join(' '))
  assert.equal(new Set(beta).size, 5)
  const l = await admin({ action: 'list', batch: 'beta' })
  assert.equal(l.json.total, 5)
})

test('redeem: success with metadata, and every refusal with its status', b, async () => {
  assert.equal((await ctx.fn(`${ID}-redeem`, { body: { code: beta[0] } })).status, 401, 'anon key')
  assert.equal((await redeem(alice, 'x')).status, 400)
  let r = await redeem(alice, beta[0].toLowerCase())
  assert.equal(r.status, 200, r.text)
  assert.deepEqual(r.json, { ok: true, code: beta[0], metadata: { plan: 'pro' } })
  assert.deepEqual([(await redeem(alice, beta[0])).status, (await redeem(alice, beta[0])).json.reason], [409, 'already_redeemed'])
  assert.deepEqual([(r = await redeem(alice, beta[1])).status, r.json.reason], [409, 'one_per_user'])
  assert.deepEqual([(r = await redeem(bob, beta[0])).status, r.json.reason], [410, 'used_up'])
  assert.deepEqual([(r = await redeem(bob, 'NOPE-NOPE')).status, r.json.reason], [404, 'not_found'])
  await admin({ action: 'disable', codes: [beta[2]] })
  assert.deepEqual([(r = await redeem(bob, beta[2])).status, r.json.reason], [410, 'disabled'])
  q(`update ${S}.codes set expires_at = now() - interval '1 minute' where code = '${beta[3]}'`)
  assert.deepEqual([(r = await redeem(bob, beta[3])).status, r.json.reason], [410, 'expired'])
  const ref = (await admin({ action: 'create', count: 1, created_by: carol.id, max_uses: 10, batch: 'referral' })).json.codes[0]
  assert.deepEqual([(r = await redeem(carol, ref)).status, r.json.reason], [409, 'own_code'])
  assert.equal((await redeem(bob, ref)).status, 200)
  assert.deepEqual((await ctx.fn(`${ID}-redeem`, { jwt: bob.jwt, body: { action: 'status' } })).json.redeemed.map((x) => x.code), [ref])
  assert.equal(q(`select uses from ${S}.codes where code = '${beta[0]}'`), '1')
})

test('parallel redeems never pass the use limit', b, async () => {
  const code = (await admin({ action: 'create', count: 1, max_uses: 3, batch: 'race' })).json.codes[0]
  const users = await Promise.all(Array.from({ length: 8 }, () => ctx.signUp()))
  const res = await Promise.all(users.map((u) => redeem(u, code)))
  assert.deepEqual(res.map((x) => x.status).sort(), [200, 200, 200, 410, 410, 410, 410, 410])
  assert.equal(q(`select uses || '/' || (select count(*) from ${S}.redemptions where code = '${code}') from ${S}.codes where code = '${code}'`), '3/3')
})

test('failed tries are limited per user; one_code_per_user off; has_redeemed', b, async () => {
  await ctx.settings(ID, { max_failed_per_hour: 3 })
  const dave = await ctx.signUp()
  const good = (await admin({ action: 'create', count: 2, batch: 'limit' })).json.codes
  for (let i = 0; i < 3; i++) assert.equal((await redeem(dave, `WRONG-${i}AAA`)).status, 404)
  let r = await redeem(dave, good[0])
  assert.deepEqual([r.status, r.json.reason], [429, 'rate_limited'], 'even a good code')
  q(`update ${S}.failures set at = now() - interval '2 hours' where user_id = '${dave.id}'`)
  assert.equal((await redeem(dave, good[0])).status, 200)
  assert.equal((await redeem(dave, good[1])).json.reason, 'one_per_user')
  await ctx.settings(ID, { one_code_per_user: false, max_failed_per_hour: null })
  assert.equal((await redeem(dave, good[1])).status, 200)
  await ctx.settings(ID, { one_code_per_user: null })
  const has = (u) => sqlAs(proj.ref, `select ${S}.has_redeemed('${u}')`, 'authenticated')
  assert.deepEqual([has(dave.id), has(carol.id), has(crypto.randomUUID())], ['t', 'f', 'f'])
  assert.throws(() => sqlAs(proj.ref, `select ${S}.redeem('${carol.id}', '${good[0]}')`, 'authenticated'), /permission denied/, 'only the export is open')
})

test('ui page Invite codes: create (field errors, the new codes), filter, details, disable, bulk, chart, CSV', b, async () => {
  let a = await ui({})
  const f = findBlock(a.blocks, (x) => x.type === 'form' && x.id === 'create')
  assert.deepEqual(f.fields.map((x) => `${x.name}:${x.type}`),
    ['count:number', 'prefix:text', 'length:number', 'max_uses:number', 'expires_at:datetime', 'batch:text', 'created_by:user', 'metadata:json'])
  assert.ok(findBlock(a.blocks, (x) => x.type === 'chart').series[0].points.at(-1).y >= 7)
  a = await ui({ action: 'create', target: 'create', values: { count: 0, prefix: 'b!', length: 8, max_uses: 1, expires_at: '2001-01-01T00:00', created_by: 'x', metadata: [1] } })
  assert.deepEqual(Object.keys(a.errors).sort(), ['count', 'created_by', 'expires_at', 'metadata', 'prefix'])
  a = await ui({ action: 'create', values: { count: 2, prefix: '', length: 8, max_uses: 1, created_by: crypto.randomUUID() } })
  assert.equal(a.errors.created_by, 'No user has this id.')
  a = await ui({ action: 'create', values: { count: 3, prefix: 'ui', length: 10, max_uses: 2, batch: 'panel', expires_at: '2999-01-01T00:00', metadata: { from: 'panel' } } })
  assert.equal(a.toast.text, 'Created 3 code(s)')
  const made = findBlock(a.blocks, (x) => x.type === 'code').text.split('\n')
  assert.ok(made.length === 3 && made.every((x) => /^UI-[2-9A-HJ-NP-Z]{10}$/.test(x)))
  // Filter by batch; the select lists the batches.
  const opts = findBlock(a.blocks, (x) => x.type === 'form' && x.id === 'filter').fields[0].options
  assert.ok(opts.includes('panel') && opts.includes('beta'))
  a = await ui({ action: 'filter', state: a.state, values: { batch: 'panel' } })
  let t = findBlock(a.blocks, (x) => x.type === 'table' && x.id === 'codes')
  assert.deepEqual(t.rows.map((r) => r.code).sort(), [...made].sort())
  assert.ok(t.rows.every((r) => r.uses === '0/2' && r.state.text === 'active'))
  // Details list who redeemed.
  assert.equal((await redeem(bob, made[0])).status, 409, 'bob has a code already')
  const erin = await ctx.signUp()
  assert.equal((await redeem(erin, made[0])).status, 200)
  a = await ui({ action: 'detail', state: a.state, values: { id: made[0] } })
  const m = findBlock(a.blocks, (x) => x.type === 'modal')
  assert.equal(m.blocks[0].value.uses, 1)
  assert.deepEqual(findBlock(m.blocks, (x) => x.type === 'table').rows.map((r) => r.email), [erin.email])
  // Disable, enable, bulk disable.
  a = await ui({ action: 'disable', state: a.state, values: { id: made[1] } })
  assert.equal(a.toast.text, 'Disabled 1 code(s)')
  assert.equal(findBlock(a.blocks, (x) => x.type === 'table' && x.id === 'codes').rows.find((r) => r.code === made[1]).state.text, 'disabled')
  assert.equal((await redeem(await ctx.signUp(), made[1])).json.reason, 'disabled')
  a = await ui({ action: 'enable', state: a.state, values: { id: made[1] } })
  a = await ui({ action: 'disable_many', state: a.state, values: { ids: made } })
  assert.equal(a.toast.text, 'Disabled 3 code(s)')
  // CSV of the filter.
  const d = await ui({ action: 'csv', state: a.state })
  assert.equal(d.download.filename, 'invite-codes-panel.csv')
  const lines = d.download.text.trim().split('\n')
  assert.equal(lines[0], 'code,batch,uses,max_uses,expires_at,disabled,created_by,metadata,created_at')
  assert.equal(lines.length, 4)
  assert.ok(lines.slice(1).every((l) => l.includes(',panel,') && l.includes(',true,') && l.includes('"{""from"":""panel""}"')))
  assert.equal((await ctx.fn(`${ID}-ui`, { jwt: proj.serviceKey, body: { ui: 1, page: 'codes', action: null } })).status, 404)
})

test('prune, uninstall', b, async () => {
  q(`update ${S}.failures set at = now() - interval '2 days'`)
  sqlAs(proj.ref, `select ${S}.prune()`, pluginLogin(proj.ref, ID))
  assert.equal(q(`select count(*) from ${S}.failures`), '0')
  await ctx.uninstall(ID)
  assert.equal(q(`select count(*) from pg_namespace where nspname = '${S}'`), '0')
})
