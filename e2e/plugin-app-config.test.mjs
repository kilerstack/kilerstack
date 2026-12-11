// The app-config catalog plugin (plugins/app-config) in a real project:
// install from the embedded catalog, the public get function with real user
// JWTs, the service_role admin function, the Overview page and uninstall.
//
//   KILERSTACK_FUNCTIONS=builtin KILERSTACK_FUNCTIONS_IMAGE=<local image> node --test plugin-app-config.test.mjs
import { test, before, after } from 'node:test'
import assert from 'node:assert/strict'
import { spawnSync } from 'node:child_process'
import { startServer, createProject, deleteProject } from './helpers/server.mjs'
import { BIN, ORIGIN } from './helpers/env.mjs'
import { BUILTIN, pluginContext, sqlAs, pluginLogin } from './helpers/plugins.mjs'

const ID = 'app-config'
const stamp = Date.now()
const b = { skip: !BUILTIN && 'needs KILERSTACK_FUNCTIONS=builtin' }
let srv, proj, ctx, user, user2

const get = (query, opts = {}) => ctx.fn(`${ID}-get`, { query, ...opts })
const admin = (body, opts = {}) => ctx.fn(`${ID}-admin`, { jwt: proj.serviceKey, body, ...opts })

before(async () => {
  srv = await startServer()
  proj = await createProject(srv, `e2e-app-config-${stamp}`)
  ctx = await pluginContext(srv, proj)
})

after(async () => {
  await ctx?.close()
  if (proj) await deleteProject(srv, proj.ref).catch(() => {})
  await srv?.stop()
})

test('installs from the embedded catalog with no permissions and is ready', b, async () => {
  const dry = await ctx.api('POST', '/install-from-catalog?dry_run=true', { id: ID })
  assert.equal(dry.status, 200, dry.text)
  assert.deepEqual(dry.json.permissions, [])
  assert.deepEqual(dry.json.functions.sort(), [`${ID}-admin`, `${ID}-get`])
  // The CLI installs by catalog id when the argument is neither a directory nor a file.
  const cli = spawnSync(BIN, ['plugin', 'install', ID, '--project', proj.ref, '--dry-run'],
    { env: { ...process.env, KILERSTACK_URL: ORIGIN, KILERSTACK_TOKEN: ctx.token }, encoding: 'utf8' })
  assert.equal(cli.status, 0, cli.stdout + cli.stderr)
  assert.match(cli.stdout, /dry run: app-config 1\.0\.0 can be installed/)
  const r = await ctx.installCatalog(ID)
  assert.equal(r.status, 'installed')
  assert.equal((await ctx.health(ID)).healthy, true)
  // No rights outside its own schema.
  assert.equal(sqlAs(proj.ref, `select count(*) from information_schema.role_table_grants
    where grantee = '${pluginLogin(proj.ref, ID)}' and table_schema <> 'plugin_app_config'`), '0')
  user = await ctx.signUp()
  user2 = await ctx.signUp()
})

test('get: defaults, input checks, cache header, no JWT needed', b, async () => {
  const r = await get('?platform=ios&app_version=1.0.0')
  assert.equal(r.status, 200, r.text)
  assert.deepEqual(r.json, {
    update: { required: false, recommended: false, store_url: null, message: 'A new version is available.' },
    maintenance: { enabled: false, message: null, until: null },
    flags: {},
    config: {},
  })
  assert.equal(r.headers.get('cache-control'), 'public, max-age=60')
  assert.equal(r.headers.get('access-control-allow-origin'), '*', 'the gateway adds CORS')
  for (const [q, msg] of [['', /platform must be/], ['?platform=windows', /platform must be/],
    ['?platform=ios&app_version=one', /app_version is not a version/], [`?platform=ios&device_id=${'x'.repeat(201)}`, /device_id/]]) {
    const bad = await get(q)
    assert.equal(bad.status, 400, q)
    assert.match(bad.json.error, msg, q)
  }
  const post = await ctx.fn(`${ID}-get`, { body: { platform: 'android' } })
  assert.equal(post.status, 200, post.text)
  assert.equal((await ctx.fn(`${ID}-get`, { body: '{nope' })).status, 400)
  assert.equal((await ctx.fn(`${ID}-get`, { body: '[1]' })).json.error, 'the body must be a JSON object')
  assert.equal((await ctx.fn(`${ID}-get`, { method: 'DELETE' })).status, 405)
})

test('update rules: semantic version compare per platform, store URL and message', b, async () => {
  await ctx.settings(ID, {
    ios_min_version: '1.9.2', ios_recommended_version: '1.10.0', android_min_version: '2.0', android_recommended_version: '2.1.0-beta.2',
    ios_store_url: 'https://apps.apple.com/app/id1', android_store_url: 'https://play.google.com/store/apps/details?id=x',
    update_message: 'Please update',
  })
  const cases = [
    ['ios', '1.9.1', true, true], ['ios', '1.9.2', false, true], ['ios', '1.9.10', false, true], ['ios', '1.10.0', false, false],
    ['ios', '1.10', false, false], ['ios', 'v2', false, false], ['ios', '1.9.2-rc.1', true, true], ['ios', '1.10.0+77', false, false],
    ['android', '1.99.99', true, true], ['android', '2', false, true], ['android', '2.1.0-beta.1', false, true],
    ['android', '2.1.0-beta.2', false, false], ['android', '2.1.0-beta.10', false, false], ['android', '2.1.0-alpha', false, true],
    ['android', '2.1.0', false, false],
  ]
  for (const [platform, v, required, recommended] of cases) {
    const r = await get(`?platform=${platform}&app_version=${encodeURIComponent(v)}`)
    assert.equal(r.status, 200, r.text)
    assert.equal(r.json.update.required, required, `${platform} ${v} required`)
    assert.equal(r.json.update.recommended, recommended, `${platform} ${v} recommended`)
  }
  const ios = await get('?platform=ios&app_version=1.0.0')
  assert.equal(ios.json.update.store_url, 'https://apps.apple.com/app/id1')
  assert.equal(ios.json.update.message, 'Please update')
  assert.equal((await get('?platform=android&app_version=1.0.0')).json.update.store_url, 'https://play.google.com/store/apps/details?id=x')
  const noVersion = await get('?platform=ios')
  assert.equal(noVersion.json.update.required, false, 'no app_version, no prompt')
  const web = await get('?platform=web&app_version=0.0.1')
  assert.deepEqual([web.json.update.required, web.json.update.store_url], [false, null])
})

test('maintenance: on, message, until in the future and in the past', b, async () => {
  await ctx.settings(ID, { maintenance_enabled: true, maintenance_message: 'Back at 10' })
  let r = await get('?platform=ios')
  assert.deepEqual(r.json.maintenance, { enabled: true, message: 'Back at 10', until: null })
  const later = new Date(Date.now() + 3600e3).toISOString()
  await ctx.settings(ID, { maintenance_until: later })
  r = await get('?platform=ios')
  assert.deepEqual(r.json.maintenance, { enabled: true, message: 'Back at 10', until: later })
  await ctx.settings(ID, { maintenance_until: '2020-01-01T00:00:00Z' })
  r = await get('?platform=ios')
  assert.equal(r.json.maintenance.enabled, false, 'maintenance ends at until')
  await ctx.settings(ID, { maintenance_enabled: false, maintenance_until: null })
})

test('admin: only the service_role key; set, list and delete flags and config values', b, async () => {
  assert.equal((await ctx.fn(`${ID}-admin`, { body: { action: 'list' } })).status, 403, 'anon key')
  assert.equal((await ctx.fn(`${ID}-admin`, { jwt: user.jwt, body: { action: 'list' } })).status, 403, 'user JWT')
  assert.equal((await ctx.fn(`${ID}-admin`, { jwt: 'not.a.jwt', body: { action: 'list' } })).status, 401, 'gateway checks the JWT')
  for (const [body, msg] of [[{ action: 'nope' }, /action must be/], [{ action: 'set_flag', name: 'bad name' }, /name must match/],
    [{ action: 'set_flag', name: 'x', rollout_percent: 101 }, /rollout_percent/], [{ action: 'set_flag', name: 'x', enabled: 'yes' }, /enabled/],
    [{ action: 'set_config', key: 'k' }, /value is required/], [{ action: 'set_config', key: 'k', value: 'x'.repeat(17000) }, /16 KB/]]) {
    const r = await admin(body)
    assert.equal(r.status, 400, JSON.stringify(body))
    assert.match(r.json.error, msg)
  }
  let r = await admin({ action: 'set_flag', name: 'new_paywall', enabled: true, rollout_percent: 100, description: 'v2' })
  assert.equal(r.status, 200, r.text)
  assert.deepEqual([r.json.flag.name, r.json.flag.enabled, r.json.flag.rollout_percent], ['new_paywall', true, 100])
  r = await admin({ action: 'set_flag', name: 'new_paywall', rollout_percent: 50 })
  assert.deepEqual([r.json.flag.enabled, r.json.flag.rollout_percent, r.json.flag.description], [true, 50, 'v2'], 'a partial update keeps the rest')
  await admin({ action: 'set_flag', name: 'off_flag', enabled: false })
  await admin({ action: 'set_flag', name: 'all', enabled: true })
  await admin({ action: 'set_flag', name: 'none', enabled: true, rollout_percent: 0 })
  r = await admin({ action: 'set_config', key: 'max_upload_mb', value: 25, description: 'MB' })
  assert.deepEqual(r.json.config.value, 25)
  await admin({ action: 'set_config', key: 'theme', value: { primary: '#123456', dark: true } })
  r = await admin({ action: 'list' })
  assert.deepEqual(r.json.flags.map((f) => f.name), ['all', 'new_paywall', 'none', 'off_flag'])
  assert.deepEqual(r.json.config.map((c) => c.key), ['max_upload_mb', 'theme'])
  const g = await get('?platform=ios&device_id=device-1')
  assert.deepEqual(g.json.config, { max_upload_mb: 25, theme: { primary: '#123456', dark: true } })
  assert.equal(g.json.flags.all, true)
  assert.equal(g.json.flags.none, false)
  assert.equal(g.json.flags.off_flag, false)
})

test('flags: rollout buckets are stable per user, spread across users, and fall back to device_id', b, async () => {
  // The same user sees the same value every time, with or without a device id.
  const a1 = await get('?platform=ios', { jwt: user.jwt })
  const a2 = await get('?platform=ios&device_id=other', { jwt: user.jwt })
  assert.equal(a1.json.flags.new_paywall, a2.json.flags.new_paywall)
  // Without a subject a partial rollout is off.
  assert.equal((await get('?platform=ios')).json.flags.new_paywall, false)
  // Across many device ids about half get the 50% flag.
  let on = 0
  for (let i = 0; i < 200; i++) {
    const r = await get(`?platform=ios&device_id=dev-${i}`)
    if (r.json.flags.new_paywall) on++
    if (i < 3) assert.equal(r.json.flags.new_paywall, (await get(`?platform=ios&device_id=dev-${i}`)).json.flags.new_paywall, 'stable')
  }
  assert.ok(on > 60 && on < 140, `50% rollout gave ${on}/200`)
  // 100% and 0% do not depend on the subject.
  const u2 = await get('?platform=android', { jwt: user2.jwt })
  assert.equal(u2.json.flags.all, true)
  assert.equal(u2.json.flags.none, false)
  // Deletes.
  assert.equal((await admin({ action: 'delete_flag', name: 'none' })).json.deleted, 1)
  assert.equal((await admin({ action: 'delete_config', key: 'theme' })).json.deleted, 1)
  const after = await get('?platform=ios&device_id=d')
  assert.equal('none' in after.json.flags, false)
  assert.equal('theme' in after.json.config, false)
})

test('Overview page shows maintenance, flag count, minimum versions and both tables', b, async () => {
  const p = await ctx.page(ID, 'overview')
  const stats = Object.fromEntries(p.blocks[0].items.map((i) => [i.label, String(i.value)]))
  assert.deepEqual(stats, { Maintenance: 'off', Flags: '3', 'iOS minimum': '1.9.2', 'Android minimum': '2.0' })
  const tables = p.blocks.filter((x) => x.type === 'table')
  assert.equal(tables.length, 2)
  assert.equal(tables[0].rows.length, 3)
  assert.ok(tables.every((t) => !t.error), JSON.stringify(tables.map((t) => t.error)))
})

test('the client tables are not reachable through the REST API', b, async () => {
  const r = await fetch(`${proj.url}/rest/v1/flags`, { headers: { apikey: proj.anonKey, 'accept-profile': 'plugin_app_config' } })
  assert.ok(r.status >= 400, `status ${r.status}`)
  await r.body?.cancel()
  assert.throws(() => sqlAs(proj.ref, 'select count(*) from plugin_app_config.flags', 'authenticated'), /permission denied/)
})

test('uninstall removes the plugin and its data', b, async () => {
  await ctx.uninstall(ID)
  assert.equal(sqlAs(proj.ref, "select count(*) from pg_namespace where nspname = 'plugin_app_config'"), '0')
  assert.equal((await get('?platform=ios')).status, 404)
})
