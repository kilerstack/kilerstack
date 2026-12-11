// The fcm-push catalog plugin (plugins/fcm-push) in a real project, against a
// local mock of FCM HTTP v1 and Google OAuth. The test makes a throwaway RSA
// key, checks the RS256 assertion the plugin signs with it, and checks the
// message bodies. The shipped manifest names only the Google hosts; the test
// installs a copy whose net: list also names the mock. The panel pages Send
// test and Devices (a ui function) use the same sending code.
//
//   KILERSTACK_FUNCTIONS=builtin KILERSTACK_FUNCTIONS_IMAGE=<local image> node --test plugin-fcm-push.test.mjs
import { test, before, after } from 'node:test'
import assert from 'node:assert/strict'
import crypto from 'node:crypto'
import fs from 'node:fs'
import os from 'node:os'
import path from 'node:path'
import { startServer, createProject, deleteProject } from './helpers/server.mjs'
import { BUILTIN, pluginContext, sqlAs, copyPlugin, mockServer, pluginLogin, findBlock } from './helpers/plugins.mjs'
import { panelSession } from './helpers/panel.mjs'

const ID = 'fcm-push'
const S = 'plugin_fcm_push'
const PROJECT = 'demo-project'
const stamp = Date.now()
const b = { skip: !BUILTIN && 'needs KILERSTACK_FUNCTIONS=builtin' }
const { privateKey, publicKey } = crypto.generateKeyPairSync('rsa', {
  modulusLength: 2048, privateKeyEncoding: { type: 'pkcs8', format: 'pem' }, publicKeyEncoding: { type: 'spki', format: 'pem' },
})
const SA = { type: 'service_account', project_id: PROJECT, client_email: `push@${PROJECT}.iam.gserviceaccount.com`, private_key: privateKey }
const KEY_LINE = privateKey.split('\n')[1] // a line of the key: it must show up nowhere
let srv, proj, ctx, mock, work, alice, bob, carol
let tokenRequests = 0, assertions = []

const q = (sql) => sqlAs(proj.ref, sql)
const send = (body, jwt) => ctx.fn(`${ID}-send`, { jwt: jwt ?? proj.serviceKey, body })
const register = (u, body) => ctx.fn(`${ID}-register`, { jwt: u.jwt, body })
const fcmCalls = () => mock.requests.filter((r) => r.url.includes('messages:send'))
const b64urlJSON = (s) => JSON.parse(Buffer.from(s, 'base64url').toString('utf8'))

before(async () => {
  work = fs.mkdtempSync(path.join(os.tmpdir(), 'e2e-fcm-'))
  srv = await startServer()
  proj = await createProject(srv, `e2e-fcm-${stamp}`)
  ctx = await pluginContext(srv, proj)
  mock = await mockServer(({ method, url, headers, body }) => {
    if (url === '/token') {
      tokenRequests++
      const form = new URLSearchParams(body)
      const jwt = form.get('assertion') ?? ''
      const [h, c, s] = jwt.split('.')
      const ok = crypto.verify('RSA-SHA256', Buffer.from(`${h}.${c}`), publicKey, Buffer.from(s ?? '', 'base64url'))
      assertions.push({ grant: form.get('grant_type'), header: b64urlJSON(h), claims: b64urlJSON(c), ok })
      if (!ok) return { status: 400, json: { error: 'invalid_grant', error_description: 'Invalid JWT Signature.' } }
      return { json: { access_token: 'ya29.mock-access', expires_in: 3600, token_type: 'Bearer' } }
    }
    if (method === 'POST' && url === `/v1/projects/${PROJECT}/messages:send`) {
      if (headers.authorization !== 'Bearer ya29.mock-access') return { status: 401, json: { error: { code: 401, status: 'UNAUTHENTICATED' } } }
      const m = JSON.parse(body).message
      const t = m.token ?? ''
      const fcmErr = (code, status, message, errorCode) => ({ status: code, json: { error: { code, status, message,
        details: [{ '@type': 'type.googleapis.com/google.firebase.fcm.v1.FcmError', errorCode }] } } })
      if (t.startsWith('dead-')) return fcmErr(404, 'NOT_FOUND', 'Requested entity was not found.', 'UNREGISTERED')
      if (t.startsWith('bad-')) return fcmErr(400, 'INVALID_ARGUMENT', 'The registration token is not a valid FCM registration token', 'INVALID_ARGUMENT')
      if (t.startsWith('payload-')) return fcmErr(400, 'INVALID_ARGUMENT', 'Invalid value at message.data', 'INVALID_ARGUMENT')
      if (t.startsWith('flaky-')) return fcmErr(503, 'UNAVAILABLE', `Service unavailable for ${t}`, 'UNAVAILABLE')
      return { json: { name: `projects/${PROJECT}/messages/${crypto.randomUUID()}` } }
    }
    return { status: 404, json: { error: { code: 404, message: `no route ${url}` } } }
  })
})

after(async () => {
  await mock?.close()
  await ctx?.close()
  if (proj) await deleteProject(srv, proj.ref).catch(() => {})
  await srv?.stop()
  if (work) fs.rmSync(work, { recursive: true, force: true })
})

test('the catalog package installs (dry run); a copy that may reach the mock is installed', b, async () => {
  const dry = await ctx.api('POST', '/install-from-catalog?dry_run=true', { id: ID })
  assert.equal(dry.status, 200, dry.text)
  assert.deepEqual(dry.json.permissions, ['read:auth.users(email,id)', 'net:fcm.googleapis.com', 'net:oauth2.googleapis.com', 'cron'])
  assert.deepEqual(dry.json.triggers, ['plugin_fcm_push__1: after delete on auth.users -> plugin_fcm_push.on_user_delete'])
  assert.deepEqual(dry.json.cron, ['plugin:fcm-push:prune (30 4 * * *)', 'plugin:fcm-push:deliver (10 seconds) -> fcm-push-deliver'])
  assert.deepEqual(dry.json.exports, ['plugin_fcm_push.queue_push(uuid[], text, text, jsonb)'])
  assert.doesNotMatch(fs.readFileSync(path.join('..', 'plugins', ID, 'kilerstack-plugin.yaml'), 'utf8'), /host\.docker|127\.0\.0|localhost/)
  const dir = copyPlugin(work, ID, (m) => m.replace('  - cron\n', `  - cron\n  - net:${mock.host}\n`))
  const r = await ctx.installDir(dir)
  assert.equal(r.status, 'needs-setup')
  await ctx.settings(ID, { fcm_base_url: mock.url, oauth_token_url: `${mock.url}/token` })
  assert.equal((await ctx.health(ID)).healthy, true)
  alice = await ctx.signUp()
  bob = await ctx.signUp()
  carol = await ctx.signUp()
})

test('send needs a valid service account and says which field is wrong', b, async () => {
  let r = await send({ user_ids: [alice.id], title: 't', body: 'b' })
  assert.equal(r.status, 503)
  assert.match(r.json.error, /FIREBASE_SERVICE_ACCOUNT is not set/)
  await ctx.secrets(ID, { FIREBASE_SERVICE_ACCOUNT: JSON.stringify({ project_id: PROJECT, client_email: SA.client_email }) })
  r = await send({ user_ids: [alice.id], title: 't', body: 'b' })
  assert.equal(r.status, 503)
  assert.equal(r.json.error, 'FIREBASE_SERVICE_ACCOUNT has no private_key')
  await ctx.secrets(ID, { FIREBASE_SERVICE_ACCOUNT: JSON.stringify({ ...SA, private_key: '-----BEGIN PRIVATE KEY-----\nAAAA\n-----END PRIVATE KEY-----\n' }) })
  r = await send({ user_ids: [alice.id], title: 't', body: 'b' })
  assert.equal(r.status, 503)
  assert.match(r.json.error, /private_key cannot be read/)
  const st = await ctx.secrets(ID, { FIREBASE_SERVICE_ACCOUNT: JSON.stringify(SA) })
  assert.equal(st.status, 'installed')
})

test('register, move a token to the newest user, unregister', b, async () => {
  assert.equal((await ctx.fn(`${ID}-register`, { body: { token: 'tok-a', platform: 'ios' } })).status, 401, 'anon key')
  for (const [body, msg] of [[{ token: 'x y', platform: 'ios' }, /token/], [{ token: 'tok-a', platform: 'symbian' }, /platform/],
    [{ token: 'tok-a', platform: 'ios', locale: 'x'.repeat(36) }, /locale/], [{ token: 'tok-a', action: 'zap' }, /action/]]) {
    const r = await register(alice, body)
    assert.equal(r.status, 400, JSON.stringify(body))
    assert.match(r.json.error, msg)
  }
  let r = await register(alice, { token: 'tok-shared', platform: 'ios', app_version: '1.0.0', locale: 'en-US' })
  assert.equal(r.status, 200, r.text)
  assert.doesNotMatch(r.text, /tok-shared/, 'the answer has no token')
  const id = r.json.device.id
  r = await register(bob, { token: 'tok-shared', platform: 'ios', app_version: '1.1.0' })
  assert.equal(r.json.device.id, id, 'same device row')
  assert.equal(q(`select user_id || '|' || app_version from ${S}.devices where token = 'tok-shared'`), `${bob.id}|1.1.0`)
  await register(alice, { token: 'tok-alice-android', platform: 'android' })
  await register(alice, { token: 'tok-alice-web', platform: 'web' })
  r = await register(bob, { action: 'unregister', token: 'tok-alice-web' })
  assert.equal(r.json.deleted, 0, 'not your device')
  r = await register(alice, { action: 'unregister', token: 'tok-alice-web' })
  assert.equal(r.json.deleted, 1)
  assert.equal(q(`select string_agg(token, ',' order by token) from ${S}.devices`), 'tok-alice-android,tok-shared')
})

test('send to users: a correct RS256 assertion, the right message bodies, a cached access token', b, async () => {
  assert.equal((await send({ user_ids: [alice.id], title: 't', body: 'b' }, alice.jwt)).status, 403, 'a user JWT')
  assert.equal((await ctx.fn(`${ID}-send`, { body: { user_ids: [alice.id], title: 't', body: 'b' } })).status, 403, 'anon key')
  for (const [body, msg] of [[{ title: 't', body: 'b' }, /either user_ids or topic/], [{ user_ids: [alice.id], topic: 'x', title: 't', body: 'b' }, /either/],
    [{ user_ids: ['nope'], title: 't', body: 'b' }, /user_ids/], [{ user_ids: [alice.id], body: 'b' }, /title/],
    [{ user_ids: [alice.id], title: 't', body: 'b', data: { n: 1 } }, /strings/], [{ user_ids: [alice.id], title: 't', body: 'b', data: { from: 'x' } }, /reserved/],
    [{ user_ids: [alice.id], title: 't', body: 'b', ttl: -1 }, /ttl/], [{ topic: 'bad topic!', title: 't', body: 'b' }, /topic/]]) {
    const r = await send(body)
    assert.equal(r.status, 400, JSON.stringify(body))
    assert.match(r.json.error, msg)
  }
  const before = fcmCalls().length
  await ctx.settings(ID, { android_channel_id: 'general', default_ttl: 120 })
  let r = await send({ user_ids: [alice.id, bob.id, carol.id], title: 'Hello', body: 'World', data: { screen: 'inbox' } })
  assert.equal(r.status, 200, r.text)
  assert.equal(r.json.sent, 2)
  assert.deepEqual(r.json.results.map((x) => `${x.user_id}|${x.platform}|${x.status}`).sort(),
    [`${alice.id}|android|sent`, `${bob.id}|ios|sent`].sort())
  // The OAuth assertion.
  assert.equal(assertions.length, tokenRequests)
  const a = assertions.at(-1)
  assert.equal(a.ok, true, 'the RS256 signature verifies with the public key')
  assert.equal(a.grant, 'urn:ietf:params:oauth:grant-type:jwt-bearer')
  assert.deepEqual(a.header, { alg: 'RS256', typ: 'JWT' })
  assert.equal(a.claims.iss, SA.client_email)
  assert.equal(a.claims.scope, 'https://www.googleapis.com/auth/firebase.messaging')
  assert.equal(a.claims.aud, `${mock.url}/token`)
  assert.equal(a.claims.exp - a.claims.iat, 3600)
  assert.ok(Math.abs(a.claims.iat - Date.now() / 1000) < 120)
  // The messages.
  const calls = fcmCalls().slice(before)
  assert.equal(calls.length, 2)
  const byToken = Object.fromEntries(calls.map((c) => [JSON.parse(c.body).message.token, JSON.parse(c.body).message]))
  const m = byToken['tok-alice-android']
  assert.deepEqual(m.notification, { title: 'Hello', body: 'World' })
  assert.deepEqual(m.data, { screen: 'inbox' })
  assert.deepEqual(m.android, { ttl: '120s', notification: { channel_id: 'general' } })
  assert.deepEqual(m.webpush, { headers: { TTL: '120' } })
  assert.ok(Math.abs(Number(m.apns.headers['apns-expiration']) - (Date.now() / 1000 + 120)) < 60)
  assert.ok(byToken['tok-shared'], 'bob got the moved token')
  assert.ok(calls.every((c) => c.headers.authorization === 'Bearer ya29.mock-access'))
  // A second send reuses the cached access token; a per-send TTL and channel win.
  const tokensBefore = tokenRequests
  r = await send({ user_ids: [bob.id], title: 'Again', body: 'x', ttl: 0, android_channel_id: 'urgent' })
  assert.equal(r.json.sent, 1)
  assert.equal(tokenRequests, tokensBefore, 'no new OAuth request')
  const last = JSON.parse(fcmCalls().at(-1).body).message
  assert.deepEqual([last.android.ttl, last.android.notification.channel_id, last.apns.headers['apns-expiration']], ['0s', 'urgent', '0'])
  await ctx.settings(ID, { android_channel_id: null, default_ttl: null })
})

test('send to a topic', b, async () => {
  const r = await send({ topic: 'news', title: 'Breaking', body: 'Story' })
  assert.equal(r.status, 200, r.text)
  assert.equal(r.json.results[0].topic, 'news')
  assert.equal(r.json.results[0].status, 'sent')
  assert.match(r.json.results[0].message_id, /^projects\/demo-project\/messages\//)
  const m = JSON.parse(fcmCalls().at(-1).body).message
  assert.equal(m.topic, 'news')
  assert.equal(m.token, undefined)
  assert.equal(q(`select topic || '|' || status || '|' || coalesce(user_id::text, '-') from ${S}.log order by id desc limit 1`), 'news|sent|-')
})

test('unregistered and invalid tokens are removed; other failures keep the device; nothing shows a token', b, async () => {
  for (const [t, p] of [['dead-1', 'ios'], ['bad-1', 'android'], ['payload-1', 'android'], ['flaky-1', 'web']]) {
    assert.equal((await register(carol, { token: t, platform: p })).status, 200)
  }
  const r = await send({ user_ids: [carol.id], title: 'Check', body: 'x' })
  assert.equal(r.status, 200, r.text)
  const st = Object.fromEntries(r.json.results.map((x) => [x.platform + x.device_id, x.status]))
  assert.deepEqual(Object.values(st).sort(), ['failed', 'failed', 'unregistered', 'unregistered'])
  assert.equal(q(`select string_agg(token, ',' order by token) from ${S}.devices where user_id = '${carol.id}'`), 'flaky-1,payload-1')
  assert.equal(q(`select count(*) from ${S}.log where user_id = '${carol.id}' and status = 'unregistered'`), '2')
  // No token and no key in the answer or the log; FCM's own message that named the token is cut.
  for (const t of ['dead-1', 'bad-1', 'payload-1', 'flaky-1']) assert.doesNotMatch(r.text, new RegExp(t))
  assert.match(r.text, /Service unavailable for \[token\]/)
  assert.equal(q(`select count(*) from ${S}.log where error ~ '(dead|bad|payload|flaky|tok)-' or title ~ 'tok-'`), '0')
  assert.equal(q(`select count(*) from information_schema.columns where table_schema = '${S}' and table_name = 'log' and column_name like '%token' and column_name <> 'token_id'`), '0')
  // The shared runtime log (all functions of the instance).
  const logs = await srv.admin.request('GET', `/projects/${proj.ref}/functions/logs?tail=2000`)
  assert.equal(logs.status, 200, logs.text)
  assert.doesNotMatch(logs.json.logs, /tok-shared|tok-alice|dead-1|flaky-1|ya29\.mock/, 'the runtime log has no token')
  assert.ok(!logs.json.logs.includes(KEY_LINE), 'the runtime log has no private key')
})

test('at most 500 devices per call', b, async () => {
  const many = await ctx.signUp()
  q(`insert into ${S}.devices (user_id, token, platform) select '${many.id}', 'bulk-' || g, 'android' from generate_series(1, 501) g`)
  const r = await send({ user_ids: [many.id], title: 't', body: 'b' })
  assert.equal(r.status, 400)
  assert.match(r.json.error, /more than 500 devices/)
  q(`delete from ${S}.devices where user_id = '${many.id}'`)
})

test('queue_push (an export) and the cron job deliver, which calls a function that only kilerstack reaches', b, async () => {
  assert.equal(q(`select command from cron.job where jobname = 'plugin:fcm-push:deliver'`), 'plugin function fcm-push-deliver')
  assert.equal((await ctx.fn(`${ID}-deliver`, { jwt: proj.serviceKey, body: {} })).status, 404, 'not reachable from outside')
  for (const [args, msg] of [[`array[]::uuid[], 't', 'b', null`, /user_ids must be/], [`array['${bob.id}']::uuid[], '', 'b', null`, /title is required/],
    [`array['${bob.id}']::uuid[], 't', 'b', '{"n": 1}'`, /data\.n must be a string/], [`array['${bob.id}']::uuid[], 't', 'b', '{"from": "x"}'`, /reserved/]]) {
    assert.throws(() => sqlAs(proj.ref, `select ${S}.queue_push(${args})`, 'authenticated'), msg)
  }
  const before = fcmCalls().length
  const id = sqlAs(proj.ref, `select ${S}.queue_push(array['${bob.id}', '${bob.id}']::uuid[], 'Queued', 'from SQL', '{"screen": "inbox"}')`, 'authenticated')
  assert.equal(q(`select cardinality(user_ids) || '|' || status from ${S}.outbox where id = ${id}`), '1|queued')
  let st = ''
  for (let i = 0; i < 60 && st !== 'sent'; i++) {
    await new Promise((r) => setTimeout(r, 1000))
    st = q(`select status from ${S}.outbox where id = ${id}`)
  }
  assert.equal(st, 'sent', q(`select error from ${S}.outbox where id = ${id}`))
  const m = JSON.parse(fcmCalls().slice(before).at(-1).body).message
  assert.deepEqual([m.token, m.notification.title, m.data.screen], ['tok-shared', 'Queued', 'inbox'])
  const run = q(`select d.status || '|' || d.return_message from cron.job_run_details d join cron.job j on j.jobid = d.jobid
    where j.jobname = 'plugin:fcm-push:deliver' and d.return_message like '%"sent":1%' order by d.runid desc limit 1`)
  assert.match(run, /^succeeded\|fcm-push-deliver answered HTTP 200: \{"sent":1,"failed":0\}/)
})

test('deleting a user removes the devices (trigger on auth.users)', b, async () => {
  assert.ok(Number(q(`select count(*) from ${S}.devices where user_id = '${alice.id}'`)) > 0)
  const r = await fetch(`${proj.url}/auth/v1/admin/users/${alice.id}`, {
    method: 'DELETE', headers: { apikey: proj.serviceKey, authorization: `Bearer ${proj.serviceKey}` },
  })
  assert.equal(r.status, 200, await r.text())
  assert.equal(q(`select count(*) from ${S}.devices where user_id = '${alice.id}'`), '0')
  assert.equal(q(`select count(*) from pg_trigger where tgname = 'plugin_fcm_push__1'`), '1')
})

test('ui page Send test: user picker, field errors, the result per device, a chart per day', b, async () => {
  const dave = await ctx.signUp()
  assert.equal((await register(dave, { token: 'ui-ok-1', platform: 'ios' })).status, 200)
  assert.equal((await register(dave, { token: 'dead-ui-1', platform: 'android' })).status, 200)
  const ui = (body) => ctx.ui(ID, 'send', body)
  let a = await ui({})
  const f = findBlock(a.blocks, (x) => x.type === 'form')
  assert.deepEqual(f.fields.map((x) => `${x.name}:${x.type}`), ['user:user', 'title:text', 'body:textarea', 'data:json'])
  const c = findBlock(a.blocks, (x) => x.type === 'chart')
  assert.deepEqual(c.series.map((x) => x.name), ['sent', 'failed'])
  assert.ok(c.series[0].points.at(-1).y >= 4, 'today counts the sends of the earlier tests')
  // Field errors: the picker value, the title, the data JSON.
  assert.equal((await ui({ action: 'send', target: 'test', values: { user: 'nobody' } })).errors.user, 'Pick a user (a user id).')
  assert.equal((await ui({ action: 'send', values: { user: crypto.randomUUID(), title: 't' } })).errors.user, 'No user has this id.')
  assert.match((await ui({ action: 'send', values: { user: dave.id, title: '', body: 'b' } })).errors.title, /title is required/)
  assert.match((await ui({ action: 'send', values: { user: dave.id, title: 't', body: 'b', data: { n: 1 } } })).errors.data, /data\.n must be a string/)
  // A real send through the mock: one device gets it, the dead token goes.
  const before = fcmCalls().length
  a = await ui({ action: 'send', target: 'test', values: { user: dave.id, title: 'Hi', body: 'from the panel', data: { screen: 'inbox' } } })
  assert.equal(a.toast.text, 'Sent to 1 of 2 device(s)')
  assert.equal(a.toast.tone, 'warn')
  assert.equal(fcmCalls().length - before, 2)
  const msgs = fcmCalls().slice(before).map((r) => JSON.parse(r.body).message)
  assert.ok(msgs.every((m) => m.data?.screen === 'inbox' && m.notification.title === 'Hi'), JSON.stringify(msgs))
  const card = findBlock(a.blocks, (x) => x.type === 'card')
  assert.equal(card.title, 'Result: 1 sent, 1 failed')
  const rows = findBlock(card.blocks, (x) => x.type === 'table').rows
  assert.deepEqual(rows.map((r) => `${r.platform}:${r.status.text}`).sort(), ['android:unregistered', 'ios:sent'])
  assert.doesNotMatch(JSON.stringify(a), /ui-ok-1|dead-ui-1/, 'no token in the answer')
  assert.equal(q(`select count(*) from ${S}.devices where user_id = '${dave.id}'`), '1')
  // The plugin may read auth.users(id, email): the picker searches by e-mail, as the plugin login.
  const hits = await ctx.api('GET', `/${ID}/users?q=${encodeURIComponent(dave.email.slice(0, 18))}`)
  assert.equal(hits.status, 200, hits.text)
  assert.ok(hits.json.users.some((u) => u.id === dave.id && u.email === dave.email))
  const p = await panelSession(srv)
  const page = await p.html(`/projects/${proj.ref}/plugins/${ID}/pages/send`)
  assert.match(page.text, /hx-get="\/projects\/[^/]+\/plugins\/fcm-push\/_users"/)
  assert.match(page.text, /<svg class="ui-svg ui-chart-line"/)
  const opts = await p.hx(`/projects/${proj.ref}/plugins/${ID}/_users?s:user=${encodeURIComponent(dave.email)}`)
  assert.match(opts.text, new RegExp(`<option value="${dave.id}">`))
  assert.equal((await ctx.fn(`${ID}-ui`, { jwt: proj.serviceKey, body: { ui: 1, page: 'send', action: 'send', values: { user: dave.id, title: 't', body: 'b' } } })).status, 404)
})

test('ui page Devices: search, paging, delete; never a token', b, async () => {
  q(`insert into ${S}.devices (user_id, token, platform) select '${carol.id}', 'page-' || g, 'web' from generate_series(1, 25) g`)
  const ui = (body) => ctx.ui(ID, 'devices', body)
  let a = await ui({})
  let t = findBlock(a.blocks, (x) => x.type === 'table')
  const total = Number(q(`select count(*) from ${S}.devices`))
  assert.deepEqual(t.paging, { page: 1, page_size: 20, total, action: 'page' })
  assert.equal(t.rows.length, 20)
  assert.doesNotMatch(JSON.stringify(a), /page-1\b|"token"/)
  a = await ui({ action: 'page', state: a.state, values: { page: 2, page_size: 20 } })
  t = findBlock(a.blocks, (x) => x.type === 'table')
  assert.equal(t.rows.length, total - 20)
  // Search by e-mail keeps the paging state in the signed state; the platform works too.
  a = await ui({ action: 'search', state: a.state, values: { q: carol.email } })
  t = findBlock(a.blocks, (x) => x.type === 'table')
  assert.equal(t.paging.total, Number(q(`select count(*) from ${S}.devices where user_id = '${carol.id}'`)))
  assert.ok(t.rows.every((r) => r.email === carol.email))
  assert.equal(findBlock(a.blocks, (x) => x.type === 'form').fields[0].default, carol.email)
  t = findBlock((await ui({ action: 'search', values: { q: 'web' } })).blocks, (x) => x.type === 'table')
  assert.ok(t.paging.total >= 25 && t.rows.every((r) => r.platform === 'web'))
  // Delete one device (the row action asks first).
  assert.match(t.row_actions[0].confirm, /Delete this device/)
  const id = t.rows[0].id
  a = await ui({ action: 'delete', values: { id } })
  assert.equal(a.toast.text, `Deleted device ${id}`)
  assert.equal(q(`select count(*) from ${S}.devices where id = ${id}`), '0')
  q(`delete from ${S}.devices where token like 'page-%'`)
})

test('Overview page, daily prune, uninstall', b, async () => {
  const p = await ctx.page(ID, 'overview')
  const stats = Object.fromEntries(p.blocks[0].items.map((i) => [i.label, Number(i.value)]))
  assert.equal(stats.Devices, Number(q(`select count(*) from ${S}.devices`)))
  assert.ok(stats['Sent (24 h)'] >= 4 && stats['Failed (24 h)'] >= 4, JSON.stringify(stats))
  const table = p.blocks.find((x) => x.type === 'table')
  assert.ok(!table.error && table.rows.length > 0 && table.rows.length <= 20)
  q(`update ${S}.devices set last_seen_at = now() - interval '61 days' where token = 'flaky-1';
     update ${S}.log set sent_at = now() - interval '31 days' where topic = 'news'`)
  sqlAs(proj.ref, `select ${S}.prune()`, pluginLogin(proj.ref, ID))
  assert.equal(q(`select count(*) from ${S}.devices where token = 'flaky-1'`), '0')
  assert.equal(q(`select count(*) from ${S}.log where topic = 'news'`), '0')
  await ctx.uninstall(ID)
  assert.equal(q(`select count(*) from pg_trigger where tgname like 'plugin_fcm_push__%'`), '0')
  assert.equal(q(`select count(*) from pg_namespace where nspname = '${S}'`), '0')
})
