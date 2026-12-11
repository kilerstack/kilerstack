// The audit-log catalog plugin (plugins/audit-log) in a real project: the row
// trigger on a table of the app (installed from a copy of the manifest that
// adds it), the write export and function, the append-only guard, the hash
// chain against a changed and a removed row, retention, and the panel page.
//
//   KILERSTACK_FUNCTIONS=builtin KILERSTACK_FUNCTIONS_IMAGE=<local image> node --test plugin-audit-log.test.mjs
import { test, before, after } from 'node:test'
import assert from 'node:assert/strict'
import fs from 'node:fs'
import os from 'node:os'
import path from 'node:path'
import { startServer, createProject, deleteProject } from './helpers/server.mjs'
import { BUILTIN, pluginContext, sqlAs, copyPlugin, pluginLogin, findBlock } from './helpers/plugins.mjs'

const ID = 'audit-log'
const S = 'plugin_audit_log'
const stamp = Date.now()
const b = { skip: !BUILTIN && 'needs KILERSTACK_FUNCTIONS=builtin' }
let srv, proj, ctx, work, alice, bob

const q = (sql) => sqlAs(proj.ref, sql)
const asUser = (u, sql) => sqlAs(proj.ref, `set request.jwt.claims = '{"sub": "${u.id}", "role": "authenticated"}'; ${sql}`, 'authenticated')
const ui = (body) => ctx.ui(ID, 'log', body)
const verify = () => JSON.parse(q(`select ${S}.verify(null)`))
const last = (cols) => q(`select ${cols} from ${S}.entries order by id desc limit 1`)

before(async () => {
  work = fs.mkdtempSync(path.join(os.tmpdir(), 'e2e-audit-'))
  srv = await startServer()
  proj = await createProject(srv, `e2e-audit-${stamp}`)
  ctx = await pluginContext(srv, proj)
})

after(async () => {
  await ctx?.close()
  if (proj) await deleteProject(srv, proj.ref).catch(() => {})
  await srv?.stop()
  if (work) fs.rmSync(work, { recursive: true, force: true })
})

test('the catalog package; a copy that audits public.orders is installed', b, async () => {
  const dry = await ctx.api('POST', '/install-from-catalog?dry_run=true', { id: ID })
  assert.equal(dry.status, 200, dry.text)
  assert.deepEqual(dry.json.exports, ['plugin_audit_log.write(text, text, jsonb)', 'plugin_audit_log.write(text, text, jsonb, uuid)'])
  assert.deepEqual(dry.json.triggers, [])
  q(`create table public.orders (id bigint primary key, item text not null, qty int not null default 1, secret text);
     grant select, insert, update, delete on public.orders to authenticated`)
  const dir = copyPlugin(work, ID, (m) => m.replace('  - cron\n', '  - cron\n  - read:public.orders\n')
    .replace('\nexports:', '\ntriggers:\n  - { table: public.orders, events: [insert, update, delete], run: plugin_audit_log.capture }\n\nexports:'))
  const r = await ctx.installDir(dir)
  assert.equal(r.status, 'installed')
  assert.deepEqual(r.triggers, ['plugin_audit_log__1: after insert, update, delete on public.orders -> plugin_audit_log.capture'])
  assert.equal((await ctx.health(ID)).healthy, true)
  alice = await ctx.signUp()
  bob = await ctx.signUp()
})

test('the row trigger: insert, changed columns only, delete; the actor from the JWT; redacted columns', b, async () => {
  asUser(alice, `insert into public.orders (id, item, secret) values (42, 'book', 's3cret')`)
  assert.deepEqual(JSON.parse(last(`json_build_object('a', action, 't', target, 'u', actor_id, 'r', actor, 's', source, 'd', details)`)), {
    a: 'insert', t: 'public.orders:42', u: alice.id, r: 'authenticated', s: 'trigger',
    d: { new: { id: 42, item: 'book', qty: 1, secret: '[redacted]' } },
  })
  asUser(bob, `update public.orders set qty = 3, secret = 'other' where id = 42`)
  assert.deepEqual(JSON.parse(last(`json_build_object('u', actor_id, 'd', details)`)), {
    u: bob.id, d: { changed: { qty: [1, 3], secret: ['[redacted]', '[redacted]'] } },
  })
  const n = q(`select count(*) from ${S}.entries`)
  q(`update public.orders set item = item where id = 42`)
  assert.equal(q(`select count(*) from ${S}.entries`), n, 'no change, no entry')
  q(`insert into public.orders (id, item) values (7, 'pen'); delete from public.orders where id = 7`)
  assert.deepEqual(JSON.parse(last(`json_build_object('a', action, 'r', actor, 'd', details)`)), {
    a: 'delete', r: 'supabase_admin', d: { old: { id: 7, item: 'pen', qty: 1, secret: null } },
  })
})

test('write: the export (the JWT user wins over the argument) and the function; input checks', b, async () => {
  asUser(alice, `select ${S}.write('order.refund', 'order:42', '{"amount": 1999}', '${bob.id}')`)
  assert.equal(last(`actor_id || '|' || action || '|' || source`), `${alice.id}|order.refund|sql`)
  q(`select ${S}.write('user.ban', 'user:${bob.id}', '{}', '${alice.id}')`)
  assert.equal(last(`actor_id || '|' || actor`), `${alice.id}|supabase_admin`)
  assert.throws(() => q(`select ${S}.write('', 'x', '{}')`), /action is required/)
  assert.throws(() => q(`select ${S}.write('a', 'x', '[1]')`), /details must be a JSON object/)
  const fn = (body, jwt) => ctx.fn(`${ID}-write`, { jwt: jwt ?? proj.serviceKey, body })
  assert.equal((await fn({ action: 'x' }, alice.jwt)).status, 403)
  for (const [body, msg] of [[{}, /action is required/], [{ action: 'x', actor_id: 'nope' }, /actor_id/], [{ action: 'x'.repeat(101) }, /action is required/],
    [{ action: 'x', details: 'text' }, /details must be/]]) {
    const r = await fn(body)
    assert.equal(r.status, 400, JSON.stringify(body))
    assert.match(r.json.error, msg)
  }
  const r = await fn({ action: 'invoice.sent', target: 'invoice:981', details: { to: 'ada@example.com' }, actor_id: bob.id, actor: 'billing' })
  assert.equal(r.status, 200, r.text)
  assert.equal(last(`id || '|' || actor_id || '|' || actor || '|' || source`), `${r.json.id}|${bob.id}|billing|api`)
})

test('append-only for every role; the chain verifies, and finds a changed and a removed row', b, async () => {
  for (const sql of [`update ${S}.entries set action = 'x'`, `delete from ${S}.entries`, `truncate ${S}.entries`]) {
    assert.throws(() => q(sql), /append-only/, `superuser: ${sql}`)
    assert.throws(() => sqlAs(proj.ref, sql, pluginLogin(proj.ref, ID)), /append-only/, `plugin login: ${sql}`)
  }
  assert.throws(() => asUser(alice, `select count(*) from ${S}.entries`), /permission denied/)
  let v = verify()
  assert.equal(v.ok, true, JSON.stringify(v))
  assert.equal(v.checked, Number(q(`select count(*) from ${S}.entries`)))
  // Someone with full rights turns the triggers off and changes a row: the hash shows it.
  const mid = Number(q(`select id from ${S}.entries order by id limit 1 offset 2`))
  const orig = q(`select details::text from ${S}.entries where id = ${mid}`)
  const replica = (sql) => q(`set session_replication_role = replica; ${sql}`)
  replica(`update ${S}.entries set details = '{"forged": true}' where id = ${mid}`)
  v = verify()
  assert.deepEqual([v.ok, v.broken_id, v.reason], [false, mid, 'the fields do not match the hash (the row was changed)'])
  let a = await ui({ action: 'verify' })
  assert.equal(findBlock(a.blocks, (x) => x.type === 'alert').level, 'danger')
  assert.equal(a.toast.text, `Chain broken at #${mid}`)
  replica(`update ${S}.entries set details = '${orig}' where id = ${mid}`)
  assert.equal(verify().ok, true)
  // A removed row breaks the link of the next one.
  const row = q(`select row_to_json(e)::text from ${S}.entries e where id = ${mid}`)
  replica(`delete from ${S}.entries where id = ${mid}`)
  v = verify()
  assert.equal(v.broken_id, Number(q(`select min(id) from ${S}.entries where id > ${mid}`)))
  assert.match(v.reason, /removed or inserted/)
  replica(`insert into ${S}.entries select * from json_populate_record(null::${S}.entries, '${row}')`)
  a = await ui({ action: 'verify' })
  const al = findBlock(a.blocks, (x) => x.type === 'alert')
  assert.equal(al.level, 'ok')
  assert.match(al.text, /Head hash: [0-9a-f]{64}/)
})

test('ui page Audit log: search, date checks, paging, details with the current row, chart, CSV', b, async () => {
  for (let i = 0; i < 30; i++) q(`select ${S}.write('bulk.item', 'n:${i}', '{}')`)
  let a = await ui({})
  const f = findBlock(a.blocks, (x) => x.type === 'form')
  assert.deepEqual(f.fields.map((x) => `${x.name}:${x.type}`), ['action:text', 'actor:text', 'target:text', 'from:date', 'to:date'])
  let t = findBlock(a.blocks, (x) => x.type === 'table')
  assert.equal(t.paging.total, Number(q(`select count(*) from ${S}.entries`)))
  assert.equal(t.rows.length, 25)
  assert.ok(findBlock(a.blocks, (x) => x.type === 'chart').series[0].points.at(-1).y >= 35)
  a = await ui({ action: 'page', state: a.state, values: { page: 2, page_size: 25 } })
  assert.equal(findBlock(a.blocks, (x) => x.type === 'table').paging.page, 2)
  // Search by action, by actor e-mail, by target; dates are checked.
  a = await ui({ action: 'search', state: a.state, values: { action: 'update' } })
  t = findBlock(a.blocks, (x) => x.type === 'table')
  assert.deepEqual(t.rows.map((r) => r.action), ['update'])
  assert.equal(t.rows[0].actor, bob.email)
  a = await ui({ action: 'search', state: a.state, values: { actor: alice.email } })
  assert.ok(findBlock(a.blocks, (x) => x.type === 'table').rows.every((r) => r.actor === alice.email))
  assert.match((await ui({ action: 'search', values: { from: '2026-13-01' } })).errors.from, /date/)
  assert.match((await ui({ action: 'search', values: { from: '2026-12-10', to: '2026-12-01' } })).errors.to, /before/)
  a = await ui({ action: 'search', values: { target: 'public.orders:42', from: '2000-01-01', to: '2999-01-01' } })
  t = findBlock(a.blocks, (x) => x.type === 'table')
  assert.deepEqual(t.rows.map((r) => r.action), ['update', 'insert'])
  // Details: the entry and the row as it is now (the plugin may read public.orders).
  a = await ui({ action: 'detail', state: a.state, values: { id: t.rows[0].id } })
  const m = findBlock(a.blocks, (x) => x.type === 'modal')
  assert.match(m.blocks[0].value.hash, /^[0-9a-f]{64}$/)
  assert.deepEqual(m.blocks[1].value, { id: 42, item: 'book', qty: 3, secret: 'other' })
  const del = Number(q(`select id from ${S}.entries where action = 'delete' and target = 'public.orders:7'`))
  a = await ui({ action: 'detail', values: { id: del } })
  assert.equal(findBlock(a.blocks, (x) => x.type === 'modal').blocks[1].value, 'the row is gone')
  // CSV of the search kept in the state.
  a = await ui({ action: 'search', values: { action: 'bulk.item' } })
  const d = await ui({ action: 'csv', state: a.state })
  const lines = d.download.text.trim().split('\n')
  assert.equal(lines[0], 'id,at,actor_id,actor_email,actor,action,target,source,details,hash')
  assert.equal(lines.length, 31)
  assert.ok(lines.slice(1).every((l) => l.includes(',bulk.item,') && /,[0-9a-f]{64}$/.test(l)))
  assert.equal((await ctx.fn(`${ID}-ui`, { jwt: proj.serviceKey, body: { ui: 1, page: 'log', action: null } })).status, 404)
})

test('retention: old entries go, the deletion is in the chain, the rest verifies; uninstall', b, async () => {
  const cut = Number(q(`select id from ${S}.entries order by id limit 1 offset 4`))
  const lastHash = q(`select hash from ${S}.entries where id = ${cut}`)
  q(`set session_replication_role = replica; update ${S}.entries set at = now() - interval '400 days' where id <= ${cut}`)
  assert.equal(sqlAs(proj.ref, `select ${S}.prune()`, pluginLogin(proj.ref, ID)), '5')
  assert.equal(q(`select min(id) > ${cut} from ${S}.entries`), 't')
  assert.equal(q(`select prev_hash from ${S}.entries order by id limit 1`), lastHash, 'the first entry links to the last deleted one')
  assert.deepEqual(JSON.parse(last(`details`)), { deleted: 5, up_to_id: cut, last_hash: lastHash, days: 365 })
  assert.equal(last(`action || '|' || source`), 'audit.retention|system')
  assert.equal(verify().ok, true)
  await ctx.uninstall(ID)
  assert.equal(q(`select count(*) from pg_trigger where tgname like 'plugin_audit_log__%'`), '0')
  q(`insert into public.orders (id, item) values (8, 'cup')`)
})
