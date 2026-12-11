// The notification-inbox catalog plugin (plugins/notification-inbox) in a real
// project: the app API with real user JWTs and the row policy on the JWT
// claims, the operator function, the exports, the panel page, retention, and
// the optional link to fcm-push (also_push), with and without fcm-push.
//
//   KILERSTACK_FUNCTIONS=builtin KILERSTACK_FUNCTIONS_IMAGE=<local image> node --test plugin-notification-inbox.test.mjs
import { test, before, after } from 'node:test'
import assert from 'node:assert/strict'
import crypto from 'node:crypto'
import { startServer, createProject, deleteProject } from './helpers/server.mjs'
import { BUILTIN, pluginContext, sqlAs, pluginLogin, findBlock } from './helpers/plugins.mjs'

const ID = 'notification-inbox'
const S = 'plugin_notification_inbox'
const stamp = Date.now()
const b = { skip: !BUILTIN && 'needs KILERSTACK_FUNCTIONS=builtin' }
let srv, proj, ctx, alice, bob, carol

const q = (sql) => sqlAs(proj.ref, sql)
const api = (u, body) => ctx.fn(`${ID}-api`, { jwt: u.jwt, body })
const admin = (body, jwt) => ctx.fn(`${ID}-admin`, { jwt: jwt ?? proj.serviceKey, body })
const ui = (body, opts) => ctx.ui(ID, 'inbox', body, opts)

before(async () => {
  srv = await startServer()
  proj = await createProject(srv, `e2e-inbox-${stamp}`)
  ctx = await pluginContext(srv, proj)
})

after(async () => {
  await ctx?.close()
  if (proj) await deleteProject(srv, proj.ref).catch(() => {})
  await srv?.stop()
})

test('installs without fcm-push (an optional requires); the review names the link', b, async () => {
  const dry = await ctx.api('POST', '/install-from-catalog?dry_run=true', { id: ID })
  assert.equal(dry.status, 200, dry.text)
  assert.deepEqual(dry.json.permissions, ['read:auth.users(email,id)', 'cron'])
  assert.deepEqual(dry.json.uses, ['uses:fcm-push(optional)'])
  assert.deepEqual(dry.json.exports, ['plugin_notification_inbox.notify(uuid, text, text, jsonb)', 'plugin_notification_inbox.unread_count()'])
  const r = await ctx.installCatalog(ID)
  assert.equal(r.status, 'installed')
  assert.equal((await ctx.health(ID)).healthy, true)
  alice = await ctx.signUp()
  bob = await ctx.signUp()
  carol = await ctx.signUp()
})

test('admin sends to one user; it needs the service_role key and checks its input', b, async () => {
  assert.equal((await admin({ action: 'send', segment: { kind: 'all' }, title: 't' }, alice.jwt)).status, 403)
  for (const [body, msg] of [[{ action: 'zap' }, /action/], [{ action: 'send', title: 't' }, /segment/],
    [{ action: 'send', segment: { kind: 'user', user_id: 'x' }, title: 't' }, /user_id must be/],
    [{ action: 'send', segment: { kind: 'user', user_id: crypto.randomUUID() }, title: 't' }, /no user has the id/],
    [{ action: 'send', segment: { kind: 'users', user_ids: 'x' }, title: 't' }, /user_ids must be/],
    [{ action: 'send', segment: { kind: 'email_domain', domain: 'Bad Domain' }, title: 't' }, /domain must be/],
    [{ action: 'send', segment: { kind: 'planets' }, title: 't' }, /segment kind/],
    [{ action: 'send', segment: { kind: 'all' }, title: '' }, /title is required/],
    [{ action: 'send', segment: { kind: 'all' }, title: 't', data: [1] }, /data must be/]]) {
    const r = await admin(body)
    assert.equal(r.status, 400, `${JSON.stringify(body)}: ${r.text}`)
    assert.match(r.json.error, msg)
  }
  for (let i = 1; i <= 3; i++) {
    const r = await admin({ action: 'send', segment: { kind: 'user', user_id: alice.id }, title: `Hello ${i}`, body: 'b', data: { n: i } })
    assert.equal(r.status, 200, r.text)
    assert.deepEqual([r.json.recipients, r.json.push], [1, ''])
  }
  const r = await admin({ action: 'send', segment: { kind: 'users', user_ids: [bob.id, crypto.randomUUID()] }, title: 'For bob' })
  assert.equal(r.json.recipients, 1, 'unknown ids are skipped')
})

test('the app API: list with paging, read, read_all, unread_count; only the caller\'s rows', b, async () => {
  assert.equal((await ctx.fn(`${ID}-api`, { body: { action: 'list' } })).status, 401, 'anon key')
  for (const [body, msg] of [[{ action: 'list', limit: 0 }, /limit/], [{ action: 'list', before: 'x' }, /before/],
    [{ action: 'read', ids: [] }, /ids must be/], [{ action: 'read', ids: ['1'] }, /ids must be/], [{ action: 'nope' }, /action must be/]]) {
    const r = await api(alice, body)
    assert.equal(r.status, 400, JSON.stringify(body))
    assert.match(r.json.error, msg)
  }
  let r = await api(alice, { action: 'list', limit: 2 })
  assert.equal(r.status, 200, r.text)
  assert.deepEqual(r.json.items.map((i) => i.title), ['Hello 3', 'Hello 2'])
  assert.equal(r.json.unread, 3)
  assert.deepEqual(r.json.items[0].data, { n: 3 })
  r = await api(alice, { action: 'list', limit: 2, before: r.json.next_before })
  assert.deepEqual([r.json.items.map((i) => i.title), r.json.next_before], [['Hello 1'], null])
  const first = r.json.items[0].id
  // Bob cannot see or mark alice's messages.
  r = await api(bob, { action: 'list' })
  assert.deepEqual(r.json.items.map((i) => i.title), ['For bob'])
  assert.equal((await api(bob, { action: 'read', ids: [first] })).json.updated, 0)
  assert.equal((await api(carol, { action: 'read_all' })).json.updated, 0)
  assert.equal(q(`select count(*) from ${S}.items where read_at is not null`), '0')
  // Alice marks one, then all.
  assert.equal((await api(alice, { action: 'read', ids: [first] })).json.updated, 1)
  assert.equal((await api(alice, { action: 'unread_count' })).json.unread, 2)
  r = await api(alice, { action: 'list', unread_only: true })
  assert.deepEqual(r.json.items.map((i) => i.title), ['Hello 3', 'Hello 2'])
  assert.equal((await api(alice, { action: 'read_all' })).json.updated, 2)
  assert.equal((await api(alice, { action: 'unread_count' })).json.unread, 0)
  assert.equal((await api(bob, { action: 'unread_count' })).json.unread, 1)
})

test('the row policy holds for the plugin login itself: claims decide, no where clause needed', b, async () => {
  const login = pluginLogin(proj.ref, ID)
  const as = (claims, sql) => sqlAs(proj.ref, `set request.jwt.claims = '${JSON.stringify(claims)}'; ${sql}`, login)
  assert.equal(as({ sub: bob.id }, `select count(*) from ${S}.items`), '1')
  assert.equal(as({ sub: alice.id }, `select count(*) from ${S}.items`), '3')
  assert.equal(as({}, `select count(*) from ${S}.items`), '0')
  assert.throws(() => as({ sub: bob.id }, `insert into ${S}.items (user_id, title) values ('${alice.id}', 'x')`), /row-level security/)
  assert.equal(as({ sub: bob.id }, `with u as (update ${S}.items set read_at = now() where user_id = '${alice.id}' returning 1) select count(*) from u`), '0')
  assert.equal(sqlAs(proj.ref, `select set_config('plugin_notification_inbox.admin', 'on', false); select count(*) from ${S}.items`, login).split('\n').at(-1), '4')
})

test('exports: notify from SQL of the app, unread_count with the caller\'s claims; segments all and e-mail domain', b, async () => {
  const id = sqlAs(proj.ref, `select ${S}.notify('${carol.id}', 'From SQL', 'b', '{"k": "v"}')`, 'authenticated')
  assert.match(id, /^\d+$/)
  assert.equal(q(`select source || '|' || segment from ${S}.sends where id = ${id}`), `sql|user:${carol.id}`)
  assert.throws(() => sqlAs(proj.ref, `select ${S}.notify(null, 't', 'b', null)`, 'authenticated'), /user is required/)
  const count = sqlAs(proj.ref, `set request.jwt.claims = '{"sub": "${carol.id}", "role": "authenticated"}'; select ${S}.unread_count()`, 'authenticated')
  assert.equal(count, '1')
  assert.throws(() => sqlAs(proj.ref, `select ${S}.send_to('{"kind": "all"}', 't', 'b', null, 'x', 'x')`, 'authenticated'), /permission denied/,
    'only the exports are open')
  const users = Number(q(`select count(*) from auth.users`))
  let r = await admin({ action: 'send', segment: { kind: 'all' }, title: 'Everyone' })
  assert.equal(r.json.recipients, users)
  r = await admin({ action: 'send', segment: { kind: 'email_domain', domain: 'example.com' }, title: 'Domain' })
  assert.equal(r.json.recipients, users, 'the test users are @example.com')
  r = await admin({ action: 'send', segment: { kind: 'email_domain', domain: 'nowhere.test' }, title: 'Nobody' })
  assert.equal(r.json.recipients, 0)
})

test('ui page Inbox: stats, the send form with a user picker, field errors, a send, the log with details', b, async () => {
  let a = await ui({})
  const f = findBlock(a.blocks, (x) => x.type === 'form')
  assert.deepEqual(f.fields.map((x) => `${x.name}:${x.type}`), ['segment:select', 'user:user', 'domain:text', 'title:text', 'body:textarea', 'data:json'])
  const st = Object.fromEntries(findBlock(a.blocks, (x) => x.type === 'stats').items.map((i) => [i.label, i.value]))
  assert.equal(st.Messages, Number(q(`select count(*) from ${S}.items`)) || st.Messages)
  assert.equal(st['Also push'], 'off')
  assert.ok(findBlock(a.blocks, (x) => x.type === 'chart').series[0].points.at(-1).y >= 5)
  assert.equal((await ui({ action: 'send', target: 'send', values: { segment: 'user', user: '', title: 't' } })).errors.user, 'Pick a user.')
  assert.equal((await ui({ action: 'send', values: { segment: 'user', user: crypto.randomUUID(), title: 't' } })).errors.user.startsWith('no user has the id'), true)
  assert.match((await ui({ action: 'send', values: { segment: 'email_domain', domain: 'x', title: 't' } })).errors.domain, /domain such as/)
  assert.match((await ui({ action: 'send', values: { segment: 'all', title: '' } })).errors.title, /title/)
  assert.match((await ui({ action: 'send', values: { segment: 'all', title: 't', data: [1] } })).errors.data, /JSON object/)
  assert.match((await ui({ action: 'send', values: { segment: 'mars', title: 't' } })).errors.segment, /Pick who/)
  // A field error keeps what was typed.
  a = await ui({ action: 'send', values: { segment: 'user', user: '', title: 'Kept', body: 'kept body' } })
  assert.equal(findBlock(a.blocks, (x) => x.type === 'form').fields.find((x) => x.name === 'title').default, 'Kept')
  a = await ui({ action: 'send', target: 'send', values: { segment: 'user', user: bob.id, title: 'From the panel', body: '<b>hi</b>', data: { screen: 'x' } } })
  assert.equal(a.toast.text, 'Sent to 1 user(s).')
  const t = findBlock(a.blocks, (x) => x.type === 'table')
  assert.equal(t.title, 'Inbox log')
  assert.equal(t.rows[0].title, 'From the panel')
  assert.equal(t.rows[0].source.text, 'panel')
  assert.equal((await api(bob, { action: 'list', limit: 1 })).json.items[0].body, '<b>hi</b>', 'stored as text')
  a = await ui({ action: 'detail', values: { id: t.rows[0].id } })
  const m = findBlock(a.blocks, (x) => x.type === 'modal')
  assert.equal(m.open, true)
  assert.deepEqual([m.blocks[0].value.recipients, m.blocks[0].value.still_in_inboxes, m.blocks[0].value.read], [1, 1, 0])
  assert.match(m.blocks[0].value.actor, /^e2e-plugin-/, 'the token name')
  // Paging of the log.
  for (let i = 0; i < 20; i++) q(`insert into ${S}.sends (source, segment, title, recipients) values ('admin', 'all', 'filler ${i}', 0)`)
  a = await ui({ action: 'page', values: { page: 2, page_size: 20 } })
  const t2 = findBlock(a.blocks, (x) => x.type === 'table')
  assert.equal(t2.paging.page, 2)
  assert.equal(t2.rows.length, Number(q(`select count(*) from ${S}.sends`)) - 20)
  assert.equal((await ctx.fn(`${ID}-ui`, { jwt: proj.serviceKey, body: { ui: 1, page: 'inbox', action: null } })).status, 404)
})

test('also_push: skipped without fcm-push, queued through its export when installed, skipped again when disabled', b, async () => {
  await ctx.settings(ID, { also_push: true })
  let r = await admin({ action: 'send', segment: { kind: 'user', user_id: alice.id }, title: 'Push 1' })
  assert.equal(r.status, 200, r.text)
  assert.equal(r.json.push, 'skipped: fcm-push is not installed or is disabled')
  assert.equal(r.json.recipients, 1, 'the inbox message stays')
  // Install fcm-push (no secret: delivery waits, the queue is what counts here).
  const f = await ctx.installCatalog('fcm-push')
  assert.equal(f.status, 'needs-setup')
  const login = pluginLogin(proj.ref, ID)
  assert.equal(q(`select has_function_privilege('${login}', 'plugin_fcm_push.queue_push(uuid[], text, text, jsonb)', 'execute')`), 't')
  assert.equal(q(`select has_table_privilege('${login}', 'plugin_fcm_push.outbox', 'select')`), 'f', 'only the export')
  assert.equal(q(`select has_function_privilege('${login}', 'plugin_fcm_push.prune()', 'execute')`), 'f')
  r = await admin({ action: 'send', segment: { kind: 'user', user_id: alice.id }, title: 'Push 2', body: 'b', data: { n: 1, screen: 'inbox', from: 'x' } })
  assert.equal(r.json.push, 'queued')
  assert.equal(q(`select array_to_string(user_ids, ',') || '|' || title || '|' || data::text from plugin_fcm_push.outbox order by id desc limit 1`),
    `${alice.id}|Push 2|{"n": "1", "screen": "inbox"}`)
  const a = await ui({})
  assert.equal(Object.fromEntries(findBlock(a.blocks, (x) => x.type === 'stats').items.map((i) => [i.label, i.value]))['Also push'], 'on')
  // Disabled: the grant goes, the send still works.
  assert.equal((await ctx.api('POST', '/fcm-push/disable')).status, 200)
  assert.equal(q(`select has_function_privilege('${login}', 'plugin_fcm_push.queue_push(uuid[], text, text, jsonb)', 'execute')`), 'f')
  r = await admin({ action: 'send', segment: { kind: 'user', user_id: alice.id }, title: 'Push 3' })
  assert.deepEqual([r.json.recipients, r.json.push], [1, 'skipped: fcm-push is not installed or is disabled'])
  assert.equal((await ctx.api('POST', '/fcm-push/enable')).status, 200)
  assert.equal(q(`select has_function_privilege('${login}', 'plugin_fcm_push.queue_push(uuid[], text, text, jsonb)', 'execute')`), 't')
  // An optional requires does not block the uninstall of fcm-push.
  await ctx.uninstall('fcm-push')
  r = await admin({ action: 'send', segment: { kind: 'user', user_id: alice.id }, title: 'Push 4' })
  assert.equal(r.json.push, 'skipped: fcm-push is not installed or is disabled')
  await ctx.settings(ID, { also_push: false })
})

test('retention deletes old read messages only; uninstall', b, async () => {
  q(`update ${S}.items set read_at = now() - interval '100 days' where title = 'Hello 1';
     update ${S}.items set created_at = now() - interval '200 days' where title = 'Hello 2'`)
  assert.equal(sqlAs(proj.ref, `select ${S}.prune()`, pluginLogin(proj.ref, ID)), '1')
  assert.equal(q(`select count(*) from ${S}.items where title in ('Hello 1', 'Hello 2')`), '1')
  await ctx.settings(ID, { retention_days: 1 })
  q(`update ${S}.items set read_at = now() - interval '2 days' where title = 'Hello 2'`)
  assert.equal(sqlAs(proj.ref, `select ${S}.prune()`, pluginLogin(proj.ref, ID)), '1')
  assert.equal(q(`select count(*) from cron.job where jobname = 'plugin:notification-inbox:retention'`), '1')
  await ctx.uninstall(ID)
  assert.equal(q(`select count(*) from pg_namespace where nspname = '${S}'`), '0')
})
