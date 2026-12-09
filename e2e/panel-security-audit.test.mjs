// Security audit of the panel (internet facing). Each test states a safe
// behavior. The weaknesses found by the audit are fixed; the tests stay as regression guards.
import { test, before, after } from 'node:test'
import assert from 'node:assert/strict'
import net from 'node:net'
import fs from 'node:fs'
import { startServer, createProject, deleteProject, psql } from './helpers/server.mjs'
import { DATA_DIR } from './helpers/env.mjs'

let srv, proj, cookie = '', csrf = ''
const X = (n) => `"><u id=xsec${n}>`
const RAW = /<u id=["']?xsec/
const qi = (s) => '"' + s.replaceAll('"', '""') + '"' // quoted SQL identifier
const ql = (s) => "'" + s.replaceAll("'", "''") + "'" // SQL string literal

const page = async (path, init = {}) => {
  const r = await fetch(srv.origin + path, { redirect: 'manual', ...init, headers: { cookie, ...(init.headers || {}) } })
  return { status: r.status, text: await r.text(), headers: r.headers }
}
const post = (path, form = {}, extra = {}) =>
  page(path, {
    method: 'POST',
    headers: { 'hx-request': 'true', 'x-csrf-token': csrf, origin: srv.origin, 'content-type': 'application/x-www-form-urlencoded', ...extra },
    body: new URLSearchParams(form).toString(),
  })
const api = (method, path, body, extra = {}) =>
  fetch(srv.origin + '/api/admin' + path, {
    method, redirect: 'manual',
    headers: { cookie, 'x-csrf-token': csrf, origin: srv.origin, 'content-type': 'application/json', ...extra },
    body: body === undefined ? undefined : JSON.stringify(body),
  })

before(async () => {
  srv = await startServer()
  proj = await createProject(srv, 'secaudit')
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
  csrf = (await (await page('/projects')).text).match(/name="csrf" content="([^"]+)"/)[1]
})

after(async () => {
  if (proj) { try { await psql(proj.ref, `drop role if exists ${qi(X(5) + 'r')}`) } catch { /* the role may not exist */ } }
  if (proj) await deleteProject(srv, proj.ref)
  if (srv) await srv.stop()
})

test('anonymous requests never reach a project screen or an action', async () => {
  const base = `/projects/${proj.ref}`
  for (const path of [base, `${base}/sql`, `${base}/tables`, `${base}/logs?service=db`, `${base}/storage`, `${base}/auth/smtp`, `${base}/settings/api-keys`, '/settings']) {
    const r = await fetch(srv.origin + path, { redirect: 'manual' })
    assert.equal(r.status, 303, path)
    assert.match(r.headers.get('location'), /^\/login/)
  }
  for (const path of [`${base}/sql/run`, `${base}/auth/smtp/test`, `${base}/delete`, `${base}/storage/buckets/x/upload`]) {
    const r = await fetch(srv.origin + path, { method: 'POST', redirect: 'manual', body: 'a=b', headers: { 'content-type': 'application/x-www-form-urlencoded' } })
    assert.ok([303, 401, 403].includes(r.status), `${path} -> ${r.status}`)
  }
  for (const path of [`/projects/${proj.ref}/sql/exec`, `/projects/${proj.ref}/functions/secrets`, '/tokens']) {
    const r = await fetch(srv.origin + '/api/admin' + path, { redirect: 'manual' })
    assert.equal(r.status, 401, path)
  }
})

test('a session without the CSRF token cannot write; a wrong origin cannot write', async () => {
  const base = `/projects/${proj.ref}`
  for (const path of [`${base}/sql/run`, `${base}/auth/smtp`, `${base}/auth/smtp/test`, `${base}/functions/secrets`, `${base}/storage/_bucket`, `${base}/settings/general`]) {
    const noTok = await page(path, { method: 'POST', headers: { 'content-type': 'application/x-www-form-urlencoded' }, body: 'a=b' })
    assert.equal(noTok.status, 403, `${path} without token`)
    const evil = await post(path, {}, { origin: 'http://evil.example' })
    assert.equal(evil.status, 403, `${path} from another origin`)
    const cross = await post(path, {}, { 'sec-fetch-site': 'cross-site' })
    assert.equal(cross.status, 403, `${path} cross-site`)
  }
})

test('user data is escaped in lists, grids, logs and dialogs', async () => {
  await psql(proj.ref, `drop role if exists ${qi(X(5) + 'r')};
    create table public.${qi(X(1) + 't')} (${qi(X(2) + 'c')} text); insert into public.${qi(X(1) + 't')} values (${ql(X(3))});
    comment on table public.${qi(X(1) + 't')} is ${ql(X(4))}; create role ${qi(X(5) + 'r')} nologin; create schema ${qi(X(6) + 's')};`)
  const base = `/projects/${proj.ref}`
  const q = encodeURIComponent(X(7))
  const urls = [`${base}/tables?schema=public&table=${encodeURIComponent(X(1) + 't')}`, `${base}/database/tables`, `${base}/database/roles`, `${base}/database/schemas`,
    `${base}/sql?q=${q}`, `${base}/logs?service=db&q=${q}&range=24h`, `${base}/storage/buckets/${q}`, `${base}/auth/users?q=${q}`, `${base}/functions/${q}`, `/projects/${q}`,
    `${base}/policies/_form?schema=public&table=${q}&name=${q}&using=${q}&close=${q}`]
  for (const u of urls) {
    for (const hxh of [false, true]) {
      const r = await page(u, { headers: hxh ? { 'hx-request': 'true' } : {} })
      assert.ok(!RAW.test(r.text), `raw markup in ${u} (htmx ${hxh})`)
    }
  }
  const run = await post(`${base}/sql/run`, { sql: `select '${X(8)}' as "${X(9)}"`, role: 'postgres', ack: '1' })
  assert.ok(!RAW.test(run.text), 'SQL result grid')
})

test('the login redirect keeps only plain same-site paths', async () => {
  for (const next of ['//evil.example', '/\\evil.example', 'https://evil.example', '/login']) {
    const g = await fetch(`${srv.origin}/login?next=${encodeURIComponent(next)}`, { redirect: 'manual', headers: { cookie } })
    assert.equal(g.status, 303)
    assert.equal(g.headers.get('location'), '/', next)
  }
})

// WEAKNESS: a TAB (or other URL-parser-stripped character) after the first slash passes safeNext.
// Browsers remove the tab, so "/\t/evil.example" becomes "//evil.example".
test('login redirect refuses control characters in next', async () => {
  const g = await fetch(`${srv.origin}/login?next=${encodeURIComponent('/\t/evil.example/x')}`, { redirect: 'manual', headers: { cookie } })
  assert.equal(g.status, 303)
  assert.equal(g.headers.get('location'), '/')
})

test('Run as anon is a boundary the script cannot leave (RLS test is honest)', async () => {
  await psql(proj.ref, `create table public.sec_rls(id int, s text); alter table public.sec_rls enable row level security;
    grant select on public.sec_rls to anon; insert into public.sec_rls values (1,'top-secret');`)
  const run = async (sql) => {
    const r = await api('POST', `/projects/${proj.ref}/sql/exec`, { sql, role: 'anon' })
    const j = await r.json()
    return JSON.stringify(j.statements)
  }
  assert.doesNotMatch(await run(`select set_config('role','postgres',true); select * from public.sec_rls`), /top-secret/)
  assert.doesNotMatch(await run(`set "role" to postgres; select * from public.sec_rls`), /top-secret/)
  assert.doesNotMatch(await run(`do $$ begin execute 'set local role postgres'; end $$; select * from public.sec_rls`), /top-secret/)
  assert.doesNotMatch(await run(`set session_authorization to default; select current_user`), /supabase_admin/)
})

test('Roll back leaves no side effect outside the transaction', async () => {
  const r = await api('POST', `/projects/${proj.ref}/sql/exec`, {
    sql: `create temp table o(t text); copy o from program 'touch /tmp/sec_dryrun_marker'`, role: 'postgres', rollback: true })
  const j = await r.json()
  // Safe behavior: refuse the statement in a dry run, or run it without OS access.
  assert.ok(j.statements.some((s) => s.error), 'a dry run must not run OS commands')
})

test('the Postgres log shown in Logs never holds a role password', async () => {
  const pw = fs.readFileSync(`${DATA_DIR}/.db_password`, 'utf8').trim()
  const r = await page(`/projects/${proj.ref}/logs?service=db&range=7d&q=password`)
  assert.ok(!r.text.includes(pw), 'panel page')
  // the admin API and the download hold the same line, so they must be clean too
  const a = await api('GET', `/logs?service=db&ref=${proj.ref}&tail=2000`)
  assert.ok(!JSON.stringify(await a.json()).includes(pw), 'GET /api/admin/logs')
  const e = await api('GET', `/logs/entries?service=db&ref=${proj.ref}&since=7d&limit=2000`)
  assert.ok(!JSON.stringify(await e.json()).includes(pw), 'GET /api/admin/logs/entries')
})

test('a project cannot read another project log or cancel its query', async () => {
  const other = await createProject(srv, 'secother')
  try {
    // A failing statement is logged with its text and values.
    const mark = 'no_such_table_a_' + Date.now()
    const run = await api('POST', `/projects/${proj.ref}/sql/exec`, { sql: `insert into public.${mark} values ('CARD-4111')`, role: 'postgres' })
    assert.equal(run.status, 200)
    const region = (t) => (t.match(/<div class="lg-list"[\s\S]*?<div class="lg-foot"/) || [''])[0]
    const own = await page(`/projects/${proj.ref}/logs?service=db&range=1h&q=${mark}`)
    assert.ok(region(own.text).includes(mark), 'project A sees its own failing statement (control)')
    const r = await page(`/projects/${other.ref}/logs?service=db&range=1h&q=${mark}`)
    assert.ok(!region(r.text).includes(mark), 'project B shows a statement of project A')
    assert.ok(!r.text.includes('CARD-4111'), 'project B shows a value of project A')
    // The run id registry is per project: B cannot cancel a run of A.
    const sleeper = api('POST', `/projects/${proj.ref}/sql/exec`, { sql: 'select pg_sleep(6)', role: 'postgres', run_id: 'secaudit-run-1' }).then((x) => x.json())
    await new Promise((res) => setTimeout(res, 1200))
    const cancelB = await (await api('POST', `/projects/${other.ref}/sql/cancel`, { run_id: 'secaudit-run-1' })).json()
    assert.equal(cancelB.cancelled, false, 'project B cancelled a query of project A')
    const cancelA = await (await api('POST', `/projects/${proj.ref}/sql/cancel`, { run_id: 'secaudit-run-1' })).json()
    assert.equal(cancelA.cancelled, true, 'project A can cancel its own run')
    await sleeper
  } finally {
    await deleteProject(srv, other.ref)
  }
})

test('CSV export neutralises spreadsheet formulas', async () => {
  const run = await post(`/projects/${proj.ref}/sql/run`, { sql: `select '=HYPERLINK("http://evil.example","x")' as f`, role: 'postgres', ack: '1' })
  const id = run.text.match(/export\?id=([a-f0-9]+)/)?.[1]
  assert.ok(id, 'export id')
  const csv = await page(`/projects/${proj.ref}/sql/export?id=${id}&stmt=0&fmt=csv&dl=1`)
  assert.ok(!/(^|\n)=HYPERLINK/.test(csv.text) && !/^"=HYPERLINK/m.test(csv.text), 'formula reaches the file as it is')
})

test('the admin env API never returns a function secret value', async () => {
  await api('PUT', `/projects/${proj.ref}/functions/secrets`, { set: { DATABASE_URL: 'postgres://u:Sup3rS3cret@h/db' } })
  const r = await api('GET', `/projects/${proj.ref}/env/functions`)
  const j = await r.json()
  assert.ok(!JSON.stringify(j).includes('Sup3rS3cret'))
})

test('SMTP test refuses link-local and CGNAT targets and never repeats what a service answered', async () => {
  const smtp = (host, port) => post(`/projects/${proj.ref}/auth/smtp`, { enabled: '1', host, port: String(port), user: '', sender_email: 'a@example.com' })
  for (const host of ['169.254.169.254', '100.64.0.1', '0.0.0.0']) {
    await smtp(host, 25)
    const r = await post(`/projects/${proj.ref}/auth/smtp/test`, { to: 'a@example.com' })
    assert.match(r.text, /refusing to connect/i, host)
  }
  // A local service that is not SMTP: its banner must not come back to the browser (port scan and banner read).
  const banner = 'HTTP/1.1 200 OK internal-admin-service v1.2.3 token=abc123'
  const fake = net.createServer((c) => { c.write(banner + '\r\n'); c.end() })
  await new Promise((res) => fake.listen(0, '127.0.0.1', res))
  try {
    await smtp('127.0.0.1', fake.address().port)
    const r = await post(`/projects/${proj.ref}/auth/smtp/test`, { to: 'a@example.com' })
    assert.ok(!r.text.includes('token=abc123'), 'the banner of the service reached the page')
    assert.ok(!r.text.includes('internal-admin-service'), 'the banner of the service reached the page')
  } finally {
    fake.close()
    await post(`/projects/${proj.ref}/auth/smtp`, { enabled: '0' })
  }
})
