// The revenuecat-sync catalog plugin (plugins/revenuecat-sync) in a real
// project: RevenueCat webhook events, is_premium() in an RLS policy of the
// app, status with a user JWT, and refresh against a local mock of the
// RevenueCat REST API (the shipped manifest names only api.revenuecat.com;
// the test updates a copy that also names the mock host). The panel page
// Subscribers (a ui function) searches, shows and refreshes a subscriber.
//
//   KILERSTACK_FUNCTIONS=builtin KILERSTACK_FUNCTIONS_IMAGE=<local image> node --test plugin-revenuecat-sync.test.mjs
import { test, before, after } from 'node:test'
import assert from 'node:assert/strict'
import fs from 'node:fs'
import os from 'node:os'
import path from 'node:path'
import { startServer, createProject, deleteProject, psqlReload } from './helpers/server.mjs'
import { BUILTIN, pluginContext, sqlAs, copyPlugin, mockServer, tarOf, findBlock } from './helpers/plugins.mjs'
import { panelSession } from './helpers/panel.mjs'

const ID = 'revenuecat-sync'
const S = 'plugin_revenuecat_sync'
const SECRET = 'whsec-' + 'a1b2c3'.repeat(6)
const stamp = Date.now()
const b = { skip: !BUILTIN && 'needs KILERSTACK_FUNCTIONS=builtin' }
const DAY = 86400e3
let srv, proj, ctx, mock, work, alice, bob
let n = 0

const q = (sql) => sqlAs(proj.ref, sql)
const hook = (body, auth = SECRET, extra = {}) =>
  ctx.fn(`${ID}-webhook`, { body, apikey: '', headers: auth === null ? extra : { authorization: auth, ...extra } })
// ev builds a RevenueCat webhook body. at: event time in ms.
function ev(type, appUserId, extra = {}, at = Date.now()) {
  return {
    api_version: '1.0',
    event: {
      id: `evt-${stamp}-${n++}`, type, app_user_id: appUserId, original_app_user_id: appUserId, aliases: [appUserId],
      product_id: 'monthly', entitlement_ids: ['premium'], period_type: 'NORMAL', purchased_at_ms: at - 1000,
      expiration_at_ms: at + 30 * DAY, event_timestamp_ms: at, store: 'APP_STORE', environment: 'PRODUCTION', ...extra,
    },
  }
}
const row = (appUser, ent = 'premium') =>
  q(`select status || '|' || will_renew || '|' || product_id from ${S}.subscriptions where app_user_id = '${appUser}' and entitlement_id = '${ent}'`)
const premium = (uid, ent) => q(`select ${S}.is_premium('${uid}'${ent ? `, '${ent}'` : ''})`)

before(async () => {
  work = fs.mkdtempSync(path.join(os.tmpdir(), 'e2e-rc-'))
  srv = await startServer()
  proj = await createProject(srv, `e2e-revenuecat-${stamp}`)
  ctx = await pluginContext(srv, proj)
  mock = await mockServer(({ url, headers }) => {
    if (headers.authorization !== 'Bearer sk_test_key') return { status: 401, json: { message: 'bad key' } }
    const uid = decodeURIComponent(url.replace('/v1/subscribers/', ''))
    if (uid === 'fail') return { status: 500, json: {} }
    const later = new Date(Date.now() + 10 * DAY).toISOString()
    return {
      json: {
        subscriber: {
          original_app_user_id: uid,
          entitlements: {
            pro: { expires_date: later, product_identifier: 'yearly', purchase_date: new Date().toISOString() },
            lifetime: { expires_date: null, product_identifier: 'forever', purchase_date: new Date().toISOString() },
          },
          subscriptions: {
            yearly: { store: 'play_store', period_type: 'trial', expires_date: later, is_sandbox: true, unsubscribe_detected_at: null,
              billing_issues_detected_at: null },
          },
          non_subscriptions: { forever: [{ store: 'app_store' }] },
        },
      },
    }
  })
})

after(async () => {
  await mock?.close()
  await ctx?.close()
  if (proj) await deleteProject(srv, proj.ref).catch(() => {})
  await srv?.stop()
  if (work) fs.rmSync(work, { recursive: true, force: true })
})

test('installs from the embedded catalog; needs the webhook secret; offers is_premium', b, async () => {
  const dry = await ctx.api('POST', '/install-from-catalog?dry_run=true', { id: ID })
  assert.equal(dry.status, 200, dry.text)
  assert.deepEqual(dry.json.permissions, ['net:api.revenuecat.com', 'cron'])
  assert.deepEqual(dry.json.exports, [`${S}.is_premium(uuid, text)`])
  const r = await ctx.installCatalog(ID)
  assert.equal(r.status, 'needs-setup')
  assert.deepEqual(r.missing_secrets, ['REVENUECAT_WEBHOOK_AUTH'])
  const w = await hook(ev('TEST', 'x'))
  assert.equal(w.status, 503, 'no secret yet')
  assert.match(w.json.error, /REVENUECAT_WEBHOOK_AUTH/)
  assert.equal((await ctx.secrets(ID, { REVENUECAT_WEBHOOK_AUTH: SECRET })).status, 'installed')
  assert.equal((await ctx.health(ID)).healthy, true)
  assert.equal(q(`select count(*) from information_schema.role_table_grants where grantee = 'p_${proj.ref}_pl_revenuecat_sync' and table_schema <> '${S}'`), '0',
    'no rights outside its schema; it does not read auth.users')
  alice = await ctx.signUp()
  bob = await ctx.signUp()
})

test('a wrong or missing secret answers 401 and writes nothing', b, async () => {
  for (const auth of [null, 'Bearer nope', SECRET + 'x', SECRET.slice(0, -1), '', `Basic ${SECRET}`]) {
    const r = await hook(ev('INITIAL_PURCHASE', alice.id), auth)
    assert.equal(r.status, 401, `auth ${auth}: ${r.text}`)
  }
  assert.equal(q(`select count(*) from ${S}.events`), '0')
  assert.equal(q(`select count(*) from ${S}.subscriptions`), '0')
  // The value with and without "Bearer " passes; no apikey is needed.
  assert.equal((await hook(ev('TEST', 'test-user'), SECRET)).status, 200)
  assert.equal((await hook(ev('TEST', 'test-user'), `Bearer ${SECRET}`)).status, 200)
  assert.equal(q(`select count(*) from ${S}.subscriptions`), '0', 'TEST is stored, not applied')
  assert.equal(q(`select count(*) from ${S}.events where event_type = 'TEST'`), '2')
  for (const [body, status] of [['{nope', 400], [{ api_version: '1.0' }, 400], [{ event: { type: 'RENEWAL', app_user_id: 'x' } }, 400],
    [{ event: { id: 'e1', type: 'RENEWAL' } }, 400], [{ event: { id: 'e2', type: 'renewal; drop', app_user_id: 'x' } }, 400]]) {
    assert.equal((await hook(body)).status, status, JSON.stringify(body))
  }
  assert.equal((await ctx.fn(`${ID}-webhook`, { body: 'x'.repeat(300 << 10), headers: { authorization: SECRET } })).status, 413)
})

test('each event type gives the right status, and is_premium follows', b, async () => {
  const t0 = Date.now()
  const steps = [
    ['INITIAL_PURCHASE', {}, 'active|true|monthly', 't'],
    ['RENEWAL', {}, 'active|true|monthly', 't'],
    ['PRODUCT_CHANGE', { new_product_id: 'yearly' }, 'active|true|yearly', 't'],
    ['CANCELLATION', { product_id: 'yearly' }, 'cancelled_active|false|yearly', 't'],
    ['UNCANCELLATION', { product_id: 'yearly' }, 'active|true|yearly', 't'],
    ['BILLING_ISSUE', { product_id: 'yearly', grace_period_expiration_at_ms: t0 + 3 * DAY }, 'grace|true|yearly', 't'],
    ['BILLING_ISSUE', { product_id: 'yearly', grace_period_expiration_at_ms: null }, 'billing_issue|true|yearly', 'f'],
    ['RENEWAL', { product_id: 'yearly' }, 'active|true|yearly', 't'],
    ['SUBSCRIPTION_PAUSED', { product_id: 'yearly' }, 'paused|false|yearly', 't'],
    ['EXPIRATION', { product_id: 'yearly', expiration_at_ms: t0 - 1000 }, 'expired|false|yearly', 'f'],
    ['NON_RENEWING_PURCHASE', { product_id: 'credits', expiration_at_ms: null }, 'active|false|credits', 't'],
  ]
  for (const [i, [type, extra, want, prem]] of steps.entries()) {
    const r = await hook(ev(type, alice.id, extra, t0 + i * 1000))
    assert.equal(r.status, 200, `${type}: ${r.text}`)
    assert.equal(row(alice.id), want, `${i} ${type}`)
    assert.equal(premium(alice.id), prem, `${i} ${type} is_premium`)
  }
  assert.equal(q(`select coalesce(expires_at::text, 'never') from ${S}.subscriptions where app_user_id = '${alice.id}'`), 'never',
    'a non-renewing purchase without expiry is lifetime')
  // A refund: CANCELLATION with the expiry in the past ends access at once.
  const refundUser = await ctx.signUp()
  await hook(ev('INITIAL_PURCHASE', refundUser.id, {}, t0))
  assert.equal(premium(refundUser.id), 't')
  await hook(ev('CANCELLATION', refundUser.id, { cancel_reason: 'CUSTOMER_SUPPORT', expiration_at_ms: Date.now() - 1 }, t0 + 1000))
  assert.equal(row(refundUser.id), 'expired|false|monthly')
  assert.equal(premium(refundUser.id), 'f')
  // An entitlement by name; an event without entitlements uses default_entitlement.
  await hook(ev('INITIAL_PURCHASE', bob.id, { entitlement_ids: ['pro', 'ads_free'] }, t0))
  assert.deepEqual([premium(bob.id, 'pro'), premium(bob.id, 'ads_free'), premium(bob.id, 'premium')], ['t', 't', 'f'])
  await hook(ev('INITIAL_PURCHASE', bob.id, { entitlement_ids: null }, t0))
  assert.equal(premium(bob.id, 'premium'), 't')
  assert.equal(q(`select environment || '|' || store || '|' || period_type from ${S}.subscriptions where app_user_id = '${bob.id}' and entitlement_id = 'pro'`),
    'production|app_store|normal')
})

test('a replayed event is a no-op; an older event is ignored', b, async () => {
  const u = await ctx.signUp()
  const t0 = Date.now()
  const buy = ev('INITIAL_PURCHASE', u.id, {}, t0)
  assert.equal((await hook(buy)).json.changed, 1)
  const exp = ev('EXPIRATION', u.id, { expiration_at_ms: t0 - 1 }, t0 + 5000)
  assert.equal((await hook(exp)).status, 200)
  assert.equal(row(u.id), 'expired|false|monthly')
  // The same purchase event again: stored once, nothing changes.
  const replay = await hook(buy)
  assert.equal(replay.status, 200)
  assert.equal(replay.json.duplicate, true)
  assert.equal(row(u.id), 'expired|false|monthly')
  assert.equal(q(`select count(*) from ${S}.events where id = '${buy.event.id}'`), '1')
  // A renewal from before the expiration (late delivery): stored, ignored.
  const late = await hook(ev('RENEWAL', u.id, {}, t0 + 2000))
  assert.equal(late.status, 200)
  assert.equal(late.json.ignored, 1)
  assert.equal(row(u.id), 'expired|false|monthly')
  assert.equal(premium(u.id), 'f')
})

test('aliases link an anonymous RevenueCat id; TRANSFER moves the entitlements', b, async () => {
  const u = await ctx.signUp()
  const anonID = `$RCAnonymousID:${stamp}`
  await hook(ev('INITIAL_PURCHASE', anonID, { original_app_user_id: anonID, aliases: [anonID, u.id] }))
  assert.equal(q(`select user_id from ${S}.subscriptions where app_user_id = '${anonID}'`), u.id)
  assert.equal(premium(u.id), 't')
  const other = `$RCAnonymousID:other-${stamp}`
  await hook(ev('INITIAL_PURCHASE', other, { aliases: [other], entitlement_ids: ['pro'] }))
  assert.equal(q(`select coalesce(user_id::text, 'null') from ${S}.subscriptions where app_user_id = '${other}'`), 'null')
  const t = ev('TRANSFER', undefined, { transferred_from: [other], transferred_to: [u.id], app_user_id: undefined })
  assert.equal((await hook(t)).status, 200)
  assert.equal(q(`select count(*) from ${S}.subscriptions where app_user_id = '${other}'`), '0')
  assert.equal(row(u.id, 'pro'), 'active|true|monthly')
  assert.equal(premium(u.id, 'pro'), 't')
})

test('is_premium: callable by the app roles through SQL and in an RLS policy; status with a user JWT', b, async () => {
  // As the role PostgREST uses for a signed-in user.
  assert.equal(sqlAs(proj.ref, `select ${S}.is_premium('${bob.id}', 'pro')`, 'authenticated'), 't')
  assert.equal(sqlAs(proj.ref, `select ${S}.is_premium('${alice.id}')`, 'anon'), 't')
  assert.throws(() => sqlAs(proj.ref, `select count(*) from ${S}.subscriptions`, 'authenticated'), /permission denied for table subscriptions/)
  assert.throws(() => sqlAs(proj.ref, `select ${S}.prune_events()`, 'authenticated'), /permission denied for function prune_events/)
  await psqlReload(proj.ref, `create table public.rc_lessons (id int primary key, title text);
    insert into public.rc_lessons values (1, 'premium lesson');
    alter table public.rc_lessons enable row level security;
    grant select on public.rc_lessons to authenticated;
    create policy premium_only on public.rc_lessons for select to authenticated using (${S}.is_premium((select auth.uid()), 'pro'));`)
  const lessons = async (u) => {
    const r = await fetch(`${proj.url}/rest/v1/rc_lessons?select=title`, { headers: { apikey: proj.anonKey, authorization: `Bearer ${u.jwt}` } })
    const j = await r.json()
    assert.equal(r.status, 200, JSON.stringify(j))
    return j.map((x) => x.title)
  }
  assert.deepEqual(await lessons(bob), ['premium lesson'])
  assert.deepEqual(await lessons(alice), [], 'alice has premium, not pro')
  // status
  const s = await ctx.fn(`${ID}-status`, { jwt: bob.jwt })
  assert.equal(s.status, 200, s.text)
  assert.equal(s.json.premium, true)
  assert.deepEqual(s.json.subscriptions.map((x) => x.entitlement_id), ['ads_free', 'premium', 'pro'])
  assert.equal((await ctx.fn(`${ID}-status`)).status, 401, 'anon key')
})

test('refresh reads the subscriber from the RevenueCat API (mock) and stores it', b, async () => {
  const u = await ctx.signUp()
  assert.equal((await ctx.fn(`${ID}-refresh`, { jwt: u.jwt, method: 'POST' })).status, 503, 'no API key yet')
  // The shipped manifest cannot reach the mock: update to a copy that also names the mock host (a new permission).
  const dir = copyPlugin(work, ID, (m) => m.replace('  - net:api.revenuecat.com\n', `  - net:api.revenuecat.com\n  - net:${mock.host}\n`))
  let r = await ctx.api('POST', `/${ID}/update`, undefined, { gzip: tarOf(dir) })
  assert.equal(r.status, 409, r.text)
  assert.deepEqual(r.json.new_permissions, [`net:${mock.host}`])
  r = await ctx.api('POST', `/${ID}/update?approve_permissions=true`, undefined, { gzip: tarOf(dir) })
  assert.equal(r.status, 200, r.text)
  await ctx.settings(ID, { api_base: mock.url })
  await ctx.secrets(ID, { REVENUECAT_API_KEY: 'sk_test_key' })
  // An old entitlement that RevenueCat no longer lists becomes expired.
  await hook(ev('INITIAL_PURCHASE', u.id, { entitlement_ids: ['old'] }))
  r = await ctx.fn(`${ID}-refresh`, { jwt: u.jwt, method: 'POST' })
  assert.equal(r.status, 200, r.text)
  assert.equal(r.json.premium, true)
  const got = Object.fromEntries(r.json.subscriptions.map((x) => [x.entitlement_id, `${x.status}|${x.product_id}|${x.will_renew}`]))
  assert.deepEqual(got, { lifetime: 'active|forever|false', old: 'expired|monthly|false', pro: 'active|yearly|true' })
  assert.equal(q(`select store || '|' || period_type || '|' || environment from ${S}.subscriptions where app_user_id = '${u.id}' and entitlement_id = 'pro'`),
    'play_store|trial|sandbox')
  const call = mock.requests.at(-1)
  assert.equal(call.method, 'GET')
  assert.equal(call.url, `/v1/subscribers/${u.id}`)
  assert.equal(call.headers.authorization, 'Bearer sk_test_key')
  // A failing API answers 502 and changes nothing.
  await ctx.secrets(ID, { REVENUECAT_API_KEY: 'sk_wrong' })
  r = await ctx.fn(`${ID}-refresh`, { jwt: u.jwt, method: 'POST' })
  assert.equal(r.status, 502)
  assert.doesNotMatch(r.text, /sk_wrong/)
  assert.equal(row(u.id, 'pro'), 'active|true|yearly')
})

test('ui page Subscribers: search with field errors, entitlements, refresh, events chart', b, async () => {
  const u = await ctx.signUp()
  const ui = (body) => ctx.ui(ID, 'subscribers', body)
  let a = await ui({})
  const c = findBlock(a.blocks, (x) => x.type === 'chart')
  assert.equal(c.series[0].points.length, 14)
  assert.ok(c.series[0].points.at(-1).y >= 20, 'the events of today')
  assert.equal(findBlock(a.blocks, (x) => x.type === 'card'), null, 'no subscriber yet')
  a = await ui({ action: 'search', target: 'search', values: { user: 'not-a-uuid' } })
  assert.equal(a.errors.user, 'Enter a user id (a UUID).')
  assert.match((await ui({ action: 'search', values: {} })).errors.user, /Enter a user id or/)
  // A webhook made one entitlement; the search shows it.
  await hook(ev('INITIAL_PURCHASE', u.id))
  a = await ui({ action: 'search', target: 'search', values: { user: u.id } })
  let card = findBlock(a.blocks, (x) => x.type === 'card')
  assert.equal(card.title, `Subscriber ${u.id}`)
  assert.deepEqual(findBlock(card.blocks, (x) => x.type === 'badge'), { type: 'badge', text: 'premium', tone: 'ok' })
  assert.deepEqual(findBlock(card.blocks, (x) => x.type === 'table').rows.map((r) => r.entitlement_id), ['premium'])
  assert.deepEqual(card.actions[0].values, { user: u.id })
  // Refresh uses the same code as the refresh function (the mock RevenueCat API).
  await ctx.secrets(ID, { REVENUECAT_API_KEY: 'sk_test_key' })
  a = await ui({ action: 'refresh', state: a.state, values: { user: u.id } })
  assert.equal(a.toast.text, 'Refreshed: 3 entitlement(s), premium')
  assert.equal(mock.requests.at(-1).url, `/v1/subscribers/${u.id}`)
  card = findBlock(a.blocks, (x) => x.type === 'card')
  assert.deepEqual(findBlock(card.blocks, (x) => x.type === 'table').rows.map((r) => r.entitlement_id), ['lifetime', 'premium', 'pro'])
  await ctx.secrets(ID, { REVENUECAT_API_KEY: 'sk_wrong' })
  a = await ui({ action: 'refresh', values: { user: u.id } })
  assert.deepEqual(a.toast, { tone: 'danger', text: 'Refresh failed: RevenueCat answered 401' })
  // An anonymous RevenueCat id.
  await hook(ev('INITIAL_PURCHASE', '$RCAnonymousID:ui1'))
  a = await ui({ action: 'search', values: { app_user_id: '$RCAnonymousID:ui1' } })
  assert.equal(findBlock(a.blocks, (x) => x.type === 'card').title, 'Subscriber $RCAnonymousID:ui1')
  // The plugin cannot read auth.users: the panel draws the user field as a plain uuid input.
  const p = await panelSession(srv)
  const html = (await p.html(`/projects/${proj.ref}/plugins/${ID}/pages/subscribers`)).text
  assert.match(html, /name="s:user"[^>]*pattern="\[0-9a-fA-F\]\{8\}/)
  assert.doesNotMatch(html, /\/_users"/)
  assert.equal((await ctx.fn(`${ID}-ui`, { jwt: u.jwt, body: { ui: 1, page: 'subscribers', action: 'refresh', values: { user: u.id } } })).status, 404)
})

test('Overview page and event pruning', b, async () => {
  const p = await ctx.page(ID, 'overview')
  const stats = Object.fromEntries(p.blocks[0].items.map((i) => [i.label, Number(i.value)]))
  assert.ok(stats['Active subscribers'] >= 3, JSON.stringify(stats))
  assert.ok(stats['Events (24 h)'] >= 20, JSON.stringify(stats))
  const table = p.blocks.find((x) => x.type === 'table')
  assert.ok(!table.error && table.rows.length > 0)
  q(`update ${S}.events set received_at = now() - interval '91 days' where event_type = 'TEST'`)
  assert.equal(sqlAs(proj.ref, `select ${S}.prune_events()`, `p_${proj.ref}_pl_revenuecat_sync`), '2')
  assert.equal(q(`select count(*) from cron.job where jobname = 'plugin:${ID}:prune-events'`), '1')
})

test('a restore into a new project grants the export again and the app policy works', b, async () => {
  const bk = await srv.admin.request('POST', `/projects/${proj.ref}/backups`)
  assert.ok(bk.status === 200 || bk.status === 201, bk.text)
  const rs = await srv.admin.request('POST', `/backups/${bk.json.id}/restore`, { name: `e2e-revenuecat-restored-${stamp}` })
  assert.ok(rs.status === 200 || rs.status === 201, rs.text)
  const ref = rs.json.ref
  try {
    assert.equal(sqlAs(ref, `select has_function_privilege('authenticated', '${S}.is_premium(uuid, text)', 'execute')`), 't')
    assert.equal(sqlAs(ref, `select ${S}.is_premium('${bob.id}', 'pro')`, 'authenticated'), 't')
    assert.equal(sqlAs(ref, `select has_function_privilege('authenticated', '${S}.prune_events()', 'execute')`), 'f')
    assert.equal(sqlAs(ref, "select count(*) from pg_policy where polname = 'premium_only'"), '1')
  } finally {
    await deleteProject(srv, ref)
    await srv.admin.request('DELETE', `/backups/${bk.json.id}`)
  }
})

test('uninstall is blocked while an app policy uses is_premium; then it revokes everything', b, async () => {
  let r = await ctx.api('DELETE', `/${ID}`)
  assert.equal(r.status, 409, r.text)
  assert.match(r.json.message, /premium_only on table rc_lessons depends on function plugin_revenuecat_sync\.is_premium/)
  q('drop table public.rc_lessons')
  await ctx.uninstall(ID)
  assert.equal(q(`select count(*) from pg_namespace where nspname = '${S}'`), '0')
})
