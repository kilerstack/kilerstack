// Panel: Home, Connect, Settings, Projects, command menu (module W3).
// Needs the same KILERSTACK_INSTANCE / KILERSTACK_PORT_RANGE env as the server.
import fs from 'node:fs'
import path from 'node:path'
import { test, before, after } from 'node:test'
import assert from 'node:assert/strict'
import { createClient } from '@supabase/supabase-js'
import { startServer, createProject, deleteProject, psql, psqlReload } from './helpers/server.mjs'
import { DATA_DIR, PREFIX } from './helpers/env.mjs'

let srv, proj, proj2, cookie = '', csrf = ''
const sleep = (ms) => new Promise((r) => setTimeout(r, ms))

const html = async (p, init = {}) => {
  const r = await fetch(srv.origin + p, { redirect: 'manual', ...init, headers: { cookie, ...(init.headers || {}) } })
  return { status: r.status, text: await r.text(), headers: r.headers }
}
const hx = (p, method = 'GET', body, extra = {}) =>
  html(p, {
    method,
    headers: { 'hx-request': 'true', 'x-csrf-token': csrf, origin: srv.origin, 'content-type': 'application/x-www-form-urlencoded', ...extra },
    body: body ? (body instanceof URLSearchParams ? body : new URLSearchParams(body)).toString() : undefined,
  })
const unescapeHtml = (s) => s.replaceAll('&#34;', '"').replaceAll('&amp;', '&').replaceAll('&lt;', '<').replaceAll('&gt;', '>').replaceAll('&#39;', "'")
const cmdsOf = (page) => JSON.parse(unescapeHtml(page.match(/id="cmdk-data" hidden data-cmds="([^"]+)"/)[1]))

before(async () => {
  srv = await startServer()
  proj = await createProject(srv, 'homet')
  proj2 = await createProject(srv, 'homeu')
  const g = await fetch(srv.origin + '/login')
  const lc = g.headers.getSetCookie().map((c) => c.split(';')[0]).join('; ')
  const tok = (await g.text()).match(/name="_login" value="([^"]+)"/)[1]
  const p = await fetch(srv.origin + '/login', {
    method: 'POST', redirect: 'manual',
    headers: { cookie: lc, origin: srv.origin, 'content-type': 'application/x-www-form-urlencoded' },
    body: new URLSearchParams({ _login: tok, password: srv.password, next: '/' }).toString(),
  })
  assert.equal(p.status, 303)
  cookie = p.headers.getSetCookie().map((c) => c.split(';')[0]).filter((c) => c.includes('session')).join('; ')
  csrf = (await (await html('/projects')).text).match(/name="csrf" content="([^"]+)"/)[1]
})

after(async () => {
  if (proj) await deleteProject(srv, proj.ref)
  if (proj2) await deleteProject(srv, proj2.ref)
  if (srv) await srv.stop()
})

test('Home: name, URL, Copy menu and the status, infrastructure and request cards', async () => {
  const page = await html(`/projects/${proj.ref}`)
  assert.equal(page.status, 200)
  assert.match(page.text, /<h1 class="home-title">homet<\/h1>/)
  assert.match(page.text, /class="menu copy-menu"/)
  assert.match(page.text, /Project URL/)
  assert.match(page.text, /Direct connection string/)
  assert.match(page.text, /data-gbcopy-url="\/projects\/[a-z]+\/_key\/anon\?raw=1"/)
  assert.ok(page.text.includes(`${proj.ref}.gb.test`), 'the API URL')
  const cards = await hx(`/projects/${proj.ref}/_home/cards`)
  for (const label of ['Status', 'Database', 'Last migration', 'Last backup', 'Realtime', 'Edge functions']) assert.match(cards.text, new RegExp(`>${label}<`))
  assert.match(cards.text, /Healthy/)
  assert.match(cards.text, /No migrations/)
  assert.match(cards.text, /No backups/)
  const infra = await hx(`/projects/${proj.ref}/_home/infra`)
  assert.match(infra.text, /Primary database/)
  assert.match(infra.text, /CPU <b>\d+%<\/b>/)
  assert.match(infra.text, /RAM <b>\d+%<\/b>/)
  assert.match(infra.text, /Disk <b>\d+%<\/b>/)
  assert.match(infra.text, /<b>\d+\/\d+<\/b> conns/)
  assert.match(infra.text, />auth</)
  assert.match(infra.text, />rest</)
})

test('Home: the gateway counts requests, warnings and errors per service', async () => {
  const sb = createClient(proj.url, proj.anonKey, { auth: { persistSession: false } })
  await psqlReload(proj.ref, `create table public.counted(id int primary key); grant select on public.counted to anon;`)
  for (let i = 0; i < 3; i++) assert.equal((await sb.from('counted').select('*')).error, null)
  assert.ok((await sb.from('missing_table').select('*')).error) // 404 from PostgREST
  await fetch(`${proj.url}/auth/v1/health`, { headers: { apikey: proj.anonKey } })
  const api = await srv.admin.request('GET', `/projects/${proj.ref}/gateway-stats?minutes=15`)
  assert.equal(api.status, 200)
  const rest = api.json.services.find((s) => s.service === 'rest')
  assert.ok(rest.total >= 4, JSON.stringify(rest))
  assert.ok(rest.warnings >= 1, 'the 404 counts as a warning')
  assert.equal(rest.requests.length, 15)
  assert.ok(api.json.services.find((s) => s.service === 'auth').total >= 1)
  const frag = await hx(`/projects/${proj.ref}/_home/services?minutes=15`)
  assert.match(frag.text, /Total requests/)
  assert.match(frag.text, /Success rate/)
  assert.match(frag.text, /data-service="rest"/)
  assert.match(frag.text, /<rect class="bar"/)
  assert.match(frag.text, /<option value="15" selected>/)
  // another project does not see these numbers
  const other = await srv.admin.request('GET', `/projects/${proj2.ref}/gateway-stats`)
  assert.equal(other.json.services.find((s) => s.service === 'rest').total, 0)
  assert.equal((await srv.admin.request('GET', `/projects/nosuchproj/gateway-stats`)).status, 404)
})

test('Connect: URL, masked anon key, .env, supabase-js, direct string without a password', async () => {
  const page = await html(`/projects/${proj.ref}?sheet=connect`)
  assert.match(page.text, /id="sheet-root"><div class="sheet-wrap">/)
  assert.match(page.text, /Connect to your project/)
  const url = `http://${proj.ref}.gb.test`
  assert.ok(page.text.includes(url), 'project URL')
  assert.match(page.text, /id="cn-key-anon"/)
  assert.match(page.text, /&bull;&bull;&bull;/) // masked
  assert.match(page.text, /Reveal/)
  assert.ok(page.text.includes(`NEXT_PUBLIC_SUPABASE_URL=${url}`))
  assert.ok(page.text.includes(`NEXT_PUBLIC_SUPABASE_ANON_KEY=${proj.anonKey}`), 'the .env snippet carries the real anon key')
  assert.match(page.text, /createClient\(/)
  assert.match(page.text, /npm install @supabase\/supabase-js/)
  assert.ok(!page.text.includes(proj.serviceKey), 'no service_role key in the sheet')
  assert.ok(!page.text.includes(proj.jwtSecret), 'no JWT secret in the sheet')
  const vite = await html(`/projects/${proj.ref}?sheet=connect&fw=vite`)
  assert.match(vite.text, /VITE_SUPABASE_ANON_KEY=/)
  assert.match(vite.text, /import\.meta\.env\.VITE_SUPABASE_URL/)
  const expo = await hx(`/projects/${proj.ref}?sheet=connect&fw=expo`, 'GET', undefined, { 'hx-target': 'sheet-root' })
  assert.match(expo.text, /EXPO_PUBLIC_SUPABASE_URL=/)
  assert.match(expo.text, /AsyncStorage/)
  const direct = await hx(`/projects/${proj.ref}?sheet=connect&ctab=direct`, 'GET', undefined, { 'hx-target': 'sheet-root' })
  assert.match(direct.text, /postgresql:\/\/supabase_admin:\[YOUR-DB-PASSWORD\]@127\.0\.0\.1:\d+\/p_/)
  assert.match(direct.text, /not open to the internet/)
  const dbPassword = fs.existsSync(path.join(DATA_DIR, '.db_password')) ? fs.readFileSync(path.join(DATA_DIR, '.db_password'), 'utf8').trim() : ''
  if (dbPassword) assert.ok(!direct.text.includes(dbPassword), 'no database password')
  const curl = await hx(`/projects/${proj.ref}?sheet=connect&ctab=curl`, 'GET', undefined, { 'hx-target': 'sheet-root' })
  assert.match(unescapeHtml(curl.text), /curl 'http:\/\/[^']+\/rest\/v1\/'/)
  // the values in the sheet work
  const sb = createClient(proj.url, proj.anonKey, { auth: { persistSession: false } })
  assert.equal((await sb.from('counted').select('*')).error, null)
  const v = await hx(`/projects/${proj.ref}/_verify`, 'POST')
  assert.match(v.text, /REST 200/)
})

test('API Keys: masked by default, reveal answers with the key, copy gives the key, both are logged', async () => {
  const page = await html(`/projects/${proj.ref}/settings/api-keys`)
  assert.equal(page.status, 200)
  assert.ok(!page.text.includes(proj.serviceKey), 'service_role key is not in the page')
  assert.ok(!page.text.includes(proj.anonKey), 'anon key is masked too')
  const masked = await hx(`/projects/${proj.ref}/_key/service?mask=1`)
  assert.ok(!masked.text.includes(proj.serviceKey))
  assert.match(masked.text, />Reveal</)
  const shown = await hx(`/projects/${proj.ref}/_key/service`)
  assert.ok(shown.text.includes(proj.serviceKey))
  assert.match(shown.text, /hx-trigger="load delay:30s"/, 'the row hides itself after 30 seconds')
  assert.match(shown.text, />Hide</)
  assert.equal((await html(`/projects/${proj.ref}/_key/anon?raw=1`)).text, proj.anonKey)
  assert.equal((await html(`/projects/${proj.ref}/_key/service?raw=1`)).text, proj.serviceKey)
  assert.equal((await html(`/projects/${proj.ref}/_key/other`)).status, 404)
  // anonymous visitors get nothing
  const anon = await fetch(`${srv.origin}/projects/${proj.ref}/_key/service?raw=1`, { redirect: 'manual', headers: { 'hx-request': 'true' } })
  assert.equal(anon.status, 401)
  assert.ok(!(await anon.text()).includes(proj.serviceKey))
  const anon2 = await fetch(`${srv.origin}/projects/${proj.ref}/_key/service?raw=1`, { redirect: 'manual' })
  assert.equal(anon2.status, 303)
  if (srv.started) assert.ok(srv.log().includes('panel: api key revealed'), 'reveal is written to the log')
})

test('JWT, Database and Vault settings show facts and never a secret', async () => {
  const jwt = await html(`/projects/${proj.ref}/settings/jwt`)
  assert.equal(jwt.status, 200)
  assert.match(jwt.text, /HS256/)
  assert.match(jwt.text, /\/auth\/v1/)
  assert.ok(!jwt.text.includes(proj.jwtSecret), 'no JWT secret')
  assert.ok(!jwt.text.includes(proj.anonKey) && !jwt.text.includes(proj.serviceKey))
  const db = await html(`/projects/${proj.ref}/settings/database`)
  assert.equal(db.status, 200)
  assert.match(db.text, /REST pool size/)
  assert.match(db.text, /Max connections/)
  assert.match(db.text, /Not shown/)
  const dbPassword = fs.existsSync(path.join(DATA_DIR, '.db_password')) ? fs.readFileSync(path.join(DATA_DIR, '.db_password'), 'utf8').trim() : ''
  if (dbPassword) assert.ok(!db.text.includes(dbPassword))
  assert.ok(!db.text.includes(proj.jwtSecret))
  await srv.admin.request('PUT', `/projects/${proj.ref}/functions/secrets`, { set: { E2E_SECRET: 'top-secret-value-123' } })
  const vault = await html(`/projects/${proj.ref}/settings/vault`)
  assert.equal(vault.status, 200)
  assert.match(vault.text, /E2E_SECRET/)
  assert.ok(!vault.text.includes('top-secret-value-123'), 'secret values are never shown')
  const infra = await hx(`/projects/${proj.ref}/settings/infrastructure/_body`)
  assert.match(infra.text, new RegExp(`${PREFIX}-[a-z0-9]+-db`))
  assert.match(infra.text, />rest</)
  assert.equal((await html(`/projects/${proj.ref}/settings/infrastructure`)).status, 200)
})

test('General: rename saves, project name shows in the list, bad names are refused', async () => {
  const bad = await hx(`/projects/${proj2.ref}/settings/general`, 'POST', { name: '   ' })
  assert.equal(bad.status, 422)
  const ok = await hx(`/projects/${proj2.ref}/settings/general`, 'POST', { name: 'homeu renamed' })
  assert.equal(ok.status, 200)
  assert.match(ok.text, /value="homeu renamed"/)
  assert.match((await html('/projects')).text, /homeu renamed/)
  assert.match((await html(`/projects/${proj2.ref}/settings`)).text, /value="homeu renamed"/)
  const noCsrf = await html(`/projects/${proj2.ref}/settings/general`, { method: 'POST', headers: { origin: srv.origin, 'content-type': 'application/x-www-form-urlencoded' }, body: 'name=x' })
  assert.equal(noCsrf.status, 403)
  const page = await html(`/projects/${proj.ref}/settings`)
  assert.match(page.text, /id="btn-delete"/)
  assert.match(page.text, /Rotate API keys/)
  const del = await hx(`/projects/${proj.ref}/_delete`)
  assert.match(del.text, /Type the project name to confirm/)
  const wrong = await hx(`/projects/${proj.ref}/delete`, 'POST', { confirm: 'not the name' })
  assert.equal(wrong.status, 422)
  assert.equal((await srv.admin.request('GET', `/projects/${proj.ref}`)).status, 200, 'a wrong name deletes nothing')
})

test('General: stop and start from the panel', async () => {
  const stop = await hx(`/projects/${proj2.ref}/stop`, 'POST', undefined, { 'hx-current-url': `${srv.origin}/projects/${proj2.ref}/settings` })
  assert.equal(stop.status, 204)
  assert.equal(stop.headers.get('hx-redirect'), `/projects/${proj2.ref}/settings`)
  const stopped = await html(`/projects/${proj2.ref}/settings`)
  assert.match(stopped.text, /id="btn-start"/)
  const rows = await hx('/projects?status=stopped', 'GET', undefined, { 'hx-target': 'project-list' })
  assert.match(rows.text, /homeu renamed/)
  assert.doesNotMatch(rows.text, />homet</)
  const start = await hx(`/projects/${proj2.ref}/start`, 'POST')
  assert.equal(start.status, 204)
  assert.match((await html(`/projects/${proj2.ref}/settings`)).text, /id="btn-stop"/)
})

test('Projects: grid and list views, search, status filter, sort, usage card, menu', async () => {
  const grid = await html('/projects?view=grid')
  assert.match(grid.text, /class="pgrid"/)
  assert.match(grid.text, /aria-label="Grid view"[^>]*aria-current="true"/)
  assert.match(grid.text, /Instance usage/)
  const list = await html('/projects?view=list')
  assert.match(list.text, /class="pj-table"/)
  assert.doesNotMatch(list.text, /class="pgrid"/)
  assert.match(list.headers.get('set-cookie') || '', /gb_pview=list/)
  const remembered = await html('/projects', { headers: { cookie: `${cookie}; gb_pview=list` } })
  assert.match(remembered.text, /class="pj-table"/, 'the chosen view is remembered')
  // search by name and by ref, as a fragment (what typing in the box requests)
  const frag = (qs) => hx(`/projects?${qs}`, 'GET', undefined, { 'hx-target': 'project-list' })
  const s1 = await frag('q=homet&view=list')
  assert.match(s1.text, />homet</)
  assert.doesNotMatch(s1.text, /homeu renamed/)
  assert.doesNotMatch(s1.text, /<nav id="rail"/, 'a fragment answer has no page shell')
  assert.match((await frag(`q=${proj2.ref.slice(0, 6)}&view=list`)).text, /homeu renamed/)
  const none = await frag('q=zzzznothing')
  assert.match(none.text, /No projects match/)
  const running = await frag('status=running&view=list')
  assert.match(running.text, />homet</)
  // sort: newest first puts the second project first
  const byNew = (await frag('sort=created&view=list')).text
  assert.ok(byNew.indexOf('homeu renamed') < byNew.indexOf('>homet<'), 'newest first')
  const byOld = (await frag('sort=oldest&view=list')).text
  assert.ok(byOld.indexOf('>homet<') < byOld.indexOf('homeu renamed'), 'oldest first')
  // junk values fall back to defaults
  assert.equal((await frag('sort=drop&status=x&view=y')).status, 200)
  // card menu: restart, logs, delete
  assert.match(grid.text, new RegExp(`/projects/${proj.ref}/restart`))
  assert.match(grid.text, new RegExp(`/projects/${proj.ref}/logs`))
  assert.match(grid.text, new RegExp(`/projects/${proj.ref}/_delete`))
  const usage = await hx('/projects/_usage')
  assert.match(usage.text, />Disk</)
  assert.match(usage.text, />Memory</)
  assert.match(usage.text, />DB connections</)
  assert.match(usage.text, /<meter /)
  // HTML in a search term is escaped
  const xss = await frag('q=%3Cscript%3Ealert(1)%3C%2Fscript%3E')
  assert.doesNotMatch(xss.text, /<script>alert/)
  assert.match((await html('/projects?q=%3Cscript%3Ealert(1)%3C%2Fscript%3E')).text, /value="&lt;script&gt;alert\(1\)&lt;\/script&gt;"/)
})

test('Data API: save restarts PostgREST and the new schema and max rows work', async () => {
  await psqlReload(proj.ref, `
    create schema if not exists apitwo;
    create table apitwo.things(id int primary key, name text);
    insert into apitwo.things select g, 'n' || g from generate_series(1, 120) g;
    grant usage on schema apitwo to anon, authenticated, service_role;
    grant select on apitwo.things to anon;`)
  const sb = createClient(proj.url, proj.anonKey, { auth: { persistSession: false } })
  const before = await sb.schema('apitwo').from('things').select('*')
  assert.ok(before.error, 'apitwo is not exposed yet')
  const page = await html(`/projects/${proj.ref}/settings/data-api`)
  assert.match(page.text, /value="apitwo"/)
  assert.match(page.text, /name="max_rows" value="1000"/)
  assert.match(page.text, /name="extra_path" value="public,extensions"/)
  // validation
  const form = (o) => { const f = new URLSearchParams(); for (const [k, v] of Object.entries(o)) for (const x of [].concat(v)) f.append(k, x); return f }
  const none = await hx(`/projects/${proj.ref}/settings/data-api`, 'POST', form({ max_rows: '10', extra_path: 'public' }))
  assert.equal(none.status, 422)
  assert.match(none.text, /Expose at least one schema/)
  const badRows = await hx(`/projects/${proj.ref}/settings/data-api`, 'POST', form({ schemas: 'public', max_rows: 'abc', extra_path: 'public' }))
  assert.equal(badRows.status, 422)
  const badPath = await hx(`/projects/${proj.ref}/settings/data-api`, 'POST', form({ schemas: 'public', max_rows: '10', extra_path: 'public; drop table x' }))
  assert.equal(badPath.status, 422)
  const unknown = await hx(`/projects/${proj.ref}/settings/data-api`, 'POST', form({ schemas: ['nosuchschema'], max_rows: '10', extra_path: 'public' }))
  assert.equal(unknown.status, 422, 'a schema that does not exist is dropped, so nothing is left')
  const save = await hx(`/projects/${proj.ref}/settings/data-api`, 'POST', form({ schemas: ['public', 'apitwo'], max_rows: '77', extra_path: 'public, extensions' }))
  assert.equal(save.status, 200, save.text.slice(0, 400))
  assert.match(save.text, /Saved\. PostgREST restarted\./)
  const env = await srv.admin.request('GET', `/projects/${proj.ref}/env/rest`)
  const get = (k) => env.json.env.find((e) => e.key === k)?.value
  assert.equal(get('PGRST_DB_SCHEMAS'), 'public,apitwo')
  assert.equal(get('PGRST_DB_MAX_ROWS'), '77')
  assert.equal(get('PGRST_DB_EXTRA_SEARCH_PATH'), 'public,extensions')
  let after = null
  for (let i = 0; i < 20; i++) {
    after = await sb.schema('apitwo').from('things').select('*')
    if (!after.error) break
    await sleep(500)
  }
  assert.equal(after.error, null, JSON.stringify(after.error))
  assert.equal(after.data.length, 77, 'max rows applies')
  // the page shows the saved values
  const again = await html(`/projects/${proj.ref}/settings/data-api`)
  assert.match(again.text, /name="max_rows" value="77"/)
  assert.match(again.text, /value="apitwo" checked/)
  // restore (also proves a second save works)
  const back = await hx(`/projects/${proj.ref}/settings/data-api`, 'POST', form({ schemas: ['public'], max_rows: '1000', extra_path: 'public,extensions' }))
  assert.equal(back.status, 200)
})

test('Command menu: pages, actions, projects, tables; shortcuts on the settings page', async () => {
  await psqlReload(proj.ref, `create table public.cmdk_demo(id int primary key);`)
  const page = await html(`/projects/${proj.ref}`)
  const cmds = cmdsOf(page.text)
  const labels = cmds.map((c) => c.label)
  for (const l of ['Home › Overview', 'Settings › Data API', 'Settings › API Keys', 'Settings › General', 'New table', 'New SQL query', 'Copy API URL', 'Copy anon key', 'Get API keys...', 'New project', 'All projects', 'Keyboard shortcuts', 'Connect to this project'])
    assert.ok(labels.includes(l), `missing ${l}`)
  assert.ok(cmds.some((c) => c.group === 'Projects' && c.label.includes('homeu')), 'switch to another project')
  assert.equal(cmds.filter((c) => c.id === 'tables:new').length, 1, 'no duplicate action')
  assert.ok(cmds.find((c) => c.label === 'New table').href.includes('?new='))
  const data = JSON.parse((await hx(`/projects/${proj.ref}/_cmdk`)).text)
  assert.ok(data.tables.some((t) => t.schema === 'public' && t.name === 'cmdk_demo'), JSON.stringify(data.tables))
  assert.ok(!data.tables.some((t) => t.schema === 'auth'), 'system schemas are left out')
  assert.ok(Array.isArray(data.functions))
  assert.equal((await fetch(`${srv.origin}/projects/${proj.ref}/_cmdk`, { redirect: 'manual', headers: { 'hx-request': 'true' } })).status, 401)
  assert.equal((await html(`/projects/${proj.ref}/_home/url`)).text, `http://${proj.ref}.gb.test`)
  const js = await (await fetch(srv.origin + '/static/cmdk.js')).text()
  assert.match(js, /gb:cmdk-open/)
  const app = await (await fetch(srv.origin + '/static/app.js')).text()
  assert.match(app, /cmdkAdd/)
  assert.match(page.text, /<link rel="stylesheet" href="\/static\/home\.css/)
  assert.match(page.text, /<script src="\/static\/home\.js/)
  const inst = await html('/settings')
  assert.match(inst.text, /Keyboard shortcuts/)
  assert.match(inst.text, /<kbd>G<\/kbd> <span class="muted">then<\/span> <kbd>H<\/kbd><\/dt><dd>Home/)
  assert.match(inst.text, /<kbd>\?<\/kbd>/)
  const sheet = await hx(`/projects/${proj.ref}?sheet=shortcuts`, 'GET', undefined, { 'hx-target': 'sheet-root' })
  assert.match(sheet.text, /Go to/)
})

test('every new screen opens and carries the shell', async () => {
  for (const p of ['', '/settings', '/settings/infrastructure', '/settings/data-api', '/settings/api-keys', '/settings/jwt', '/settings/database', '/settings/vault']) {
    const r = await html(`/projects/${proj.ref}${p}`)
    assert.equal(r.status, 200, p)
    assert.match(r.text, /<main id="main"/, p)
    assert.doesNotMatch(r.text, /<nav id="rail"[^>]* hidden/, p)
  }
  const sidebar = (await html(`/projects/${proj.ref}/settings/jwt`)).text.match(/<aside id="sidebar"[\s\S]*?<\/aside>/)[0]
  assert.match(sidebar, /aria-current="page"><span>JWT<\/span>/)
  for (const l of ['General', 'Infrastructure', 'Data API', 'API Keys', 'JWT', 'Database', 'Vault', 'Instance']) assert.ok(sidebar.includes(`<span>${l}</span>`), l)
  assert.equal((await html('/settings')).status, 200)
})

test('Rotate keys: wrong confirmation is refused, the right one makes new keys and the old ones stop', async () => {
  const dlg = await hx(`/projects/${proj.ref}/_rotate`)
  assert.match(dlg.text, /Type "rotate" to confirm/)
  const wrong = await hx(`/projects/${proj.ref}/rotate`, 'POST', { confirm: 'nope' })
  assert.equal(wrong.status, 422)
  const r = await hx(`/projects/${proj.ref}/rotate`, 'POST', { confirm: 'rotate' })
  assert.equal(r.status, 204, r.text.slice(0, 300))
  const to = r.headers.get('hx-redirect')
  assert.match(to, new RegExp(`^/projects/${proj.ref}/rotated\\?t=`))
  const shown = await html(to)
  assert.equal(shown.status, 200)
  const newAnon = shown.text.match(/eyJ[\w-]+\.[\w-]+\.[\w-]+/g)
  assert.ok(newAnon && newAnon.length >= 2)
  assert.ok(!newAnon.includes(proj.anonKey), 'a new anon key')
  assert.notEqual((await html(to)).status, 200, 'the keys show once')
  await sleep(1500)
  const oldClient = createClient(proj.url, proj.anonKey, { auth: { persistSession: false } })
  const oldRes = await oldClient.from('counted').select('*')
  assert.ok(oldRes.error, 'the old anon key stopped working')
  const fresh = createClient(proj.url, newAnon[0], { auth: { persistSession: false } })
  assert.equal((await fresh.from('counted').select('*')).error, null, 'the new anon key works')
})
