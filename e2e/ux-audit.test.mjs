// UX audit regressions (panel). Each test pins one defect found by comparing
// the panel design notes with the running panel. They fail until the defect is fixed.
import { test, before, after } from 'node:test'
import assert from 'node:assert/strict'
import fs from 'node:fs'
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
  proj = await createProject(srv, 'uxaudit')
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

// UX-1: handlers that call c.Trigger(...) and then c.W.WriteHeader(204) lose HX-Trigger
// (headers are flushed after the handler returns). The dialog stays open, the list does
// not refresh and no toast shows.
test('UX-1 create user answers with HX-Trigger (close dialog, refresh list)', async () => {
  const r = await hx(`/projects/${proj.ref}/auth/users`, 'POST', { email: 'ux1@example.com', password: 'Passw0rd!x' })
  assert.equal(r.status, 204)
  const trig = r.headers.get('hx-trigger') || ''
  assert.match(trig, /closeModal/)
  assert.match(trig, /refreshUsers/)
})

test('UX-1 add secret answers with HX-Trigger (close dialog, refresh list)', async () => {
  const r = await hx(`/projects/${proj.ref}/functions/secrets`, 'POST', { name: 'UX_ONE', value: 'v' })
  assert.equal(r.status, 204)
  assert.match(r.headers.get('hx-trigger') || '', /closeModal/)
})

// UX-2: destructive SQL that the dialog should ask about.
test('UX-2 ALTER TABLE ... DROP COLUMN asks for confirmation in the SQL editor', async () => {
  const run = (sql, extra = {}) => hx(`/projects/${proj.ref}/sql/run`, 'POST', { sql, role: 'postgres', run_id: 'ux2' + Math.random(), ...extra })
  await run('create table public.ux2(id int, keepme text)', { ack: '1' })
  const r = await run('alter table public.ux2 drop column keepme')
  assert.match(r.text, /<dialog/, 'expected a confirmation dialog before the column is dropped')
  await run('drop table public.ux2', { ack: '1' })
})

// UX-3: a page beyond the last one must not claim that the table is empty.
test('UX-3 table page beyond the end does not say "This table has no rows."', async () => {
  const run = (sql) => hx(`/projects/${proj.ref}/sql/run`, 'POST', { sql, role: 'postgres', run_id: 'ux3' + Math.random(), ack: '1' })
  await run('create table public.ux3 as select g as id from generate_series(1,5) g')
  const r = await html(`/projects/${proj.ref}/tables?schema=public&table=ux3&page=999`)
  assert.doesNotMatch(r.text, /This table has no rows\./)
  await run('drop table public.ux3')
})

// UX-4: row menus ("...") live in <td>. A global "td { overflow: hidden }" clips the popup.
test('UX-4 action cell does not clip its menu popup', async () => {
  const css = fs.readFileSync(new URL('../internal/panel/static/app.css', import.meta.url), 'utf8')
  const rule = css.match(/td\.act\s*\{[^}]*\}/g) || []
  assert.ok(rule.some((r) => /overflow\s*:\s*visible/.test(r)), 'td.act needs overflow: visible (the global td rule sets overflow: hidden)')
})

// UX-5: the Functions screen (and Import "Next steps") tell the user to run a CLI command.
test('UX-5 CLI command shown in the panel exists', async () => {
  const r = await html(`/projects/${proj.ref}/functions`)
  const cmd = (r.text.match(/id="deploy-cmd">([^<]+)</) || [])[1] || ''
  assert.match(cmd, /^kilerstack functions deploy /)
  const { execFileSync } = await import('node:child_process')
  const { BIN } = await import('./helpers/env.mjs')
  let out = ''
  try { execFileSync(BIN, ['functions'], { encoding: 'utf8', stdio: 'pipe' }) } catch (e) { out = String(e.stderr || '') + String(e.stdout || '') }
  assert.doesNotMatch(out, /unknown command/, 'the panel advertises `kilerstack functions deploy` but the CLI has no `functions` command')
})
