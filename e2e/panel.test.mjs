// Panel acceptance: login, CSRF, every screen opens, and actions done in the
// panel are visible to a real supabase-js client.
import http from 'node:http'
import { test, before, after } from 'node:test'
import assert from 'node:assert/strict'
import { createClient } from '@supabase/supabase-js'
import { startServer, createProject, deleteProject } from './helpers/server.mjs'

let srv, proj, cookie = '', csrf = ''

const html = async (path, init = {}) => {
  const r = await fetch(srv.origin + path, { redirect: 'manual', ...init, headers: { cookie, ...(init.headers || {}) } })
  return { status: r.status, text: await r.text(), headers: r.headers }
}
const hx = (path, method = 'GET', body, extra = {}) =>
  html(path, {
    method,
    headers: { 'hx-request': 'true', 'x-csrf-token': csrf, origin: srv.origin, 'content-type': 'application/x-www-form-urlencoded', ...extra },
    body: body ? new URLSearchParams(body).toString() : undefined,
  })

before(async () => {
  srv = await startServer()
  proj = await createProject(srv, 'panelt')
  // login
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
  if (srv) await srv.stop()
})

test('anonymous visitors are sent to the login page', async () => {
  const r = await fetch(srv.origin + '/projects', { redirect: 'manual' })
  assert.equal(r.status, 303)
  assert.match(r.headers.get('location'), /^\/login\?next=/)
  const bad = await fetch(srv.origin + '/login')
  const tok = (await bad.text()).match(/name="_login" value="([^"]+)"/)[1]
  const w = await fetch(srv.origin + '/login', {
    method: 'POST', redirect: 'manual',
    headers: { cookie: bad.headers.getSetCookie().map((c) => c.split(';')[0]).join('; '), origin: srv.origin, 'content-type': 'application/x-www-form-urlencoded' },
    body: new URLSearchParams({ _login: tok, password: 'wrong-password' }).toString(),
  })
  assert.equal(w.status, 401)
  assert.match(await w.text(), /Wrong password\./)
})

test('writes need the CSRF token and a same-origin request', async () => {
  const noToken = await html(`/projects/${proj.ref}/restart`, { method: 'POST', headers: { origin: srv.origin } })
  assert.equal(noToken.status, 403)
  const foreign = await html(`/projects/${proj.ref}/restart`, { method: 'POST', headers: { origin: 'http://evil.test', 'x-csrf-token': csrf } })
  assert.equal(foreign.status, 403)
})

test('the session cookie is HttpOnly, SameSite=Lax and host-bound on TLS', async () => {
  const g = await fetch(srv.origin + '/login', { headers: { 'x-forwarded-proto': 'https' } })
  const tok = (await g.text()).match(/name="_login" value="([^"]+)"/)[1]
  const lc = g.headers.getSetCookie().map((c) => c.split(';')[0]).join('; ')
  const p = await fetch(srv.origin + '/login', {
    method: 'POST', redirect: 'manual',
    headers: { cookie: lc, origin: srv.origin, 'x-forwarded-proto': 'https', 'content-type': 'application/x-www-form-urlencoded' },
    body: new URLSearchParams({ _login: tok, password: srv.password }).toString(),
  })
  const sess = p.headers.getSetCookie().find((c) => c.includes('session'))
  assert.match(sess, /^__Host-/)
  assert.match(sess, /HttpOnly/)
  assert.match(sess, /Secure/)
  assert.match(sess, /SameSite=Lax/)
  assert.doesNotMatch(sess, /Domain=/i)
})

test('every screen opens', async () => {
  const pages = ['/projects', `/projects/${proj.ref}`, '/tables', '/sql', '/auth/users', '/auth/settings', '/auth/smtp', '/auth/providers',
    '/storage', '/functions', '/functions/secrets', '/functions/logs', '/database/migrations', '/database/backups', '/database/import',
    '/database/extensions', '/database/cron', '/database/cron/net', '/logs?service=rest']
  for (const p of pages) {
    const url = p.startsWith('/projects') ? p : `/projects/${proj.ref}${p}`
    const r = await html(url)
    assert.equal(r.status, 200, url)
    assert.match(r.text, /<main id="main"/, url)
  }
  assert.equal((await html('/settings')).status, 200)
  assert.equal((await html('/projects/nosuchproject')).status, 404)
})

test('project hosts never reach the panel', async () => {
  // fetch cannot set Host, so use node:http.
  const u = new URL(srv.origin)
  const status = await new Promise((resolve, reject) => {
    const req = http.request({ host: u.hostname, port: u.port, path: '/projects', headers: { host: `${proj.ref}.gb.test`, cookie } }, (res) => { res.resume(); resolve(res.statusCode) })
    req.on('error', reject)
    req.end()
  })
  assert.equal(status, 404)
})

test('SQL editor, table viewer and user list agree with supabase-js', async () => {
  const run = await hx(`/projects/${proj.ref}/sql/run`, 'POST', {
    role: 'postgres', run_id: 'e2e',
    sql: 'create table public.items(id int primary key, name text); insert into public.items values (1,\'one\'),(2,\'two\'); alter table public.items enable row level security; create policy p on public.items for select using (true);',
  })
  assert.equal(run.status, 200)
  assert.doesNotMatch(run.text, /class="banner error"/)
  const tab = await html(`/projects/${proj.ref}/tables?schema=public&table=items`)
  assert.match(tab.text, /class="te-count">1<\/span>RLS policy</)
  assert.match(tab.text, />two</)
  const create = await hx(`/projects/${proj.ref}/auth/users`, 'POST', { email: 'panel@example.com', password: 'Passw0rd!x' })
  assert.equal(create.status, 204)
  const sb = createClient(proj.url, proj.anonKey, { auth: { persistSession: false } })
  const rows = await sb.from('items').select('*').order('id')
  assert.deepEqual(rows.data.map((r) => r.name), ['one', 'two'])
  const login = await sb.auth.signInWithPassword({ email: 'panel@example.com', password: 'Passw0rd!x' })
  assert.ok(login.data.session, JSON.stringify(login.error))
  const list = await html(`/projects/${proj.ref}/auth/users`)
  assert.match(list.text, /panel@example\.com/)
})

test('a dangerous statement asks first, and a bad statement shows line and column', async () => {
  const ask = await hx(`/projects/${proj.ref}/sql/run`, 'POST', { role: 'postgres', sql: 'delete from public.items' })
  assert.equal(ask.headers.get('hx-retarget'), '#modal-root')
  assert.match(ask.text, /deletes every row of public\.items/)
  const bad = await hx(`/projects/${proj.ref}/sql/run`, 'POST', { role: 'postgres', sql: 'select 1;\nselect * from nope' })
  assert.match(bad.text, /relation &#34;nope&#34; does not exist/)
  assert.match(bad.text, /line 2, column 15/)
})

test('SMTP form hides the password and the test mail reports a missing setup', async () => {
  const save = await hx(`/projects/${proj.ref}/auth/smtp`, 'POST', { host: '127.0.0.1', port: '1', sender_email: 'no-reply@example.com', user: 'u', password: 'super-secret-pw' })
  assert.match(save.text, /Saved/)
  const page = await html(`/projects/${proj.ref}/auth/smtp`)
  assert.doesNotMatch(page.text, /super-secret-pw/)
  assert.match(page.text, /stored; leave blank to keep/)
  const t = await hx(`/projects/${proj.ref}/auth/smtp/test`, 'POST', { to: 'me@example.com' })
  assert.match(t.text, /Failed at connect/)
})

test('admin tokens: shown once, revocable', async () => {
  const c = await hx('/settings/tokens', 'POST', { name: 'e2e-token' })
  const token = c.text.match(/id="tok-val">([^<]+)</)[1]
  assert.match(token, /^gbt_/)
  const ok = await fetch(srv.origin + '/api/admin/info', { headers: { authorization: `Bearer ${token}` } })
  assert.equal(ok.status, 200)
  assert.doesNotMatch((await html('/settings')).text, new RegExp(token))
  const id = (await html('/settings')).text.match(/tokens\/(\d+)\/_revoke/)
  const all = [...(await html('/settings')).text.matchAll(/tokens\/(\d+)\/_revoke/g)].map((m) => m[1])
  for (const i of all) await hx(`/settings/tokens/${i}/revoke`, 'POST', { name: 'x' })
  assert.ok(id)
  const gone = await fetch(srv.origin + '/api/admin/info', { headers: { authorization: `Bearer ${token}` } })
  assert.equal(gone.status, 401)
})

test('the shell: top bar, icon rail with labels, context sidebar, Connect, theme menu', async () => {
  const r = await html(`/projects/${proj.ref}/auth/users`)
  assert.match(r.text, /<header id="topbar" class="topbar"/)
  assert.match(r.text, /class="env env-local"[^>]*>LOCAL</)
  assert.match(r.text, /data-sheet-open="connect"/)
  assert.match(r.text, /data-theme-set="dark"/)
  const rail = r.text.match(/<nav id="rail"[\s\S]*?<\/nav>/)[0]
  const labels = [...rail.matchAll(/aria-label="([^"]+)"/g)].map((m) => m[1]).filter((l) => l !== 'Modules')
  assert.deepEqual(labels, ['Home', 'Table Editor', 'SQL Editor', 'Database', 'Authentication', 'Storage', 'Edge Functions', 'Realtime', 'Plugins', 'Advisors', 'Logs', 'Settings'])
  assert.match(r.text, /<aside id="sidebar"[^>]*>[\s\S]*aria-current="page"><span>Users<\/span>/)
  // the project list has no rail
  const list = await html('/projects')
  assert.match(list.text, /<nav id="rail"[^>]* hidden/)
})

test('sheets: the shell sheet answers alone, closing answers empty, unknown sheets are ignored', async () => {
  const s = await hx(`/projects/${proj.ref}/auth/users?sheet=shortcuts`, 'GET', undefined, { 'hx-target': 'sheet-root' })
  assert.equal(s.status, 200)
  assert.match(s.text, /class="sheet"/)
  assert.match(s.text, /Keyboard shortcuts/)
  const c = await hx(`/projects/${proj.ref}/auth/users`, 'GET', undefined, { 'hx-target': 'sheet-root' })
  assert.equal(c.status, 200)
  assert.equal(c.text, '')
  const conn = await html(`/projects/${proj.ref}?sheet=connect`)
  assert.match(conn.text, /id="sheet-root"><div class="sheet-wrap">/)
  assert.doesNotMatch((await html(`/projects/${proj.ref}?sheet=nope`)).text, /class="sheet"/)
})

test('the component catalog exists on LOCAL instances and the command menu lists pages', async () => {
  const r = await html('/dev/components')
  assert.equal(r.status, 200)
  assert.match(r.text, /Component catalog/)
  const j = (await html(`/projects/${proj.ref}`)).text.match(/id="cmdk-data" hidden data-cmds="([^"]+)"/)[1]
  const cmds = JSON.parse(j.replaceAll('&#34;', '"').replaceAll('&amp;', '&').replaceAll('&lt;', '<').replaceAll('&gt;', '>').replaceAll('&#39;', "'"))
  assert.ok(cmds.some((c) => c.label === 'Authentication › Users'))
  assert.ok(cmds.some((c) => c.action === 'sheet:shortcuts'))
})
