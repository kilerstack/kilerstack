// SQL Editor acceptance: run, errors, row limit, Run as (RLS), roll back, saved queries,
// history, running queries, export, templates, and the security edges (CSRF, XSS, no session).
import { test, before, after } from 'node:test'
import assert from 'node:assert/strict'
import { startServer, createProject, deleteProject, psql } from './helpers/server.mjs'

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
const P = () => `/projects/${proj.ref}/sql`
let n = 0
const run = (sql, extra = {}) => hx(`${P()}/run`, 'POST', { sql, role: 'postgres', run_id: `sq${++n}${Math.random().toString(36).slice(2, 6)}`, ack: '1', ...extra })
const resultId = (t) => (t.match(/sql\/export\?id=([a-f0-9]+)&/) || [])[1]
const trigger = (r) => JSON.parse(r.headers.get('hx-trigger') || '{}')

before(async () => {
  srv = await startServer()
  proj = await createProject(srv, 'sqled')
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

test('the editor page: query list, toolbar, templates and running queries are linked', async () => {
  const r = await html(P())
  assert.equal(r.status, 200)
  assert.match(r.text, /id="sqlbar"/)
  assert.match(r.text, /data-grp="saved"/)
  assert.match(r.text, /data-grp="history"/)
  assert.match(r.text, /View running queries/)
  assert.match(r.text, /data-sql-role="anon"/)
  assert.match(r.text, /data-sql-limit="none"/)
  assert.match(r.text, /id="sqled-input"/)
  assert.match(r.text, /\/static\/sql\.js/)
  const css = await html('/static/sql.css')
  assert.equal(css.status, 200)
  // the command menu knows the module's actions, and the rail icon opens the editor
  const j = (await html(`/projects/${proj.ref}`)).text.match(/id="cmdk-data" hidden data-cmds="([^"]+)"/)[1]
  const cmds = JSON.parse(j.replaceAll('&#34;', '"').replaceAll('&amp;', '&').replaceAll('&lt;', '<').replaceAll('&gt;', '>').replaceAll('&#39;', "'"))
  for (const l of ['New SQL query', 'View running queries', 'SQL Editor › Templates', 'SQL Editor › Examples']) assert.ok(cmds.some((c) => c.label === l), l)
})

test('run: columns with types, timing, row count', async () => {
  const r = await run("select 1 as one, 'a'::text as t, now() as ts")
  assert.equal(r.status, 200)
  assert.doesNotMatch(r.text, /class="banner error/)
  assert.match(r.text, /1 row/)
  assert.match(r.text, /<th scope="col"[^>]*>one<span class="ty">int4<\/span>/)
  assert.match(r.text, /<span class="ty">timestamptz<\/span>/)
  assert.match(r.text, /\d+ ms/)
  assert.match(r.text, /as postgres/)
})

test('several statements: one chip each, the last rows show, a chip switches the statement', async () => {
  const r = await run("create table public.sq_multi(id int); insert into public.sq_multi values (1),(2); select * from public.sq_multi order by id; select 'last' as marker")
  assert.match(r.text, /class="sql-chips"/)
  assert.equal((r.text.match(/class="sql-chip[ "]/g) || []).length, 4)
  assert.match(r.text, /<th scope="col"[^>]*>marker/)
  const first = r.text.match(/hx-get="([^"]*stmt=2)"/)
  assert.ok(first, 'the select chip has a link')
  const sw = await hx(first[1].replaceAll('&amp;', '&'))
  assert.match(sw.text, />id<span class="ty">int4/)
  assert.match(sw.text, /2 rows/)
  await run('drop table public.sq_multi')
})

test('an error shows message, code, line and column, and the position for the editor', async () => {
  const r = await run('select 1;\nselect * from nope_table')
  assert.match(r.text, /class="banner error sqlerr"/)
  assert.match(r.text, /relation &#34;nope_table&#34; does not exist/)
  assert.match(r.text, /Code 42P01 at line 2, column 15/)
  assert.match(r.text, /id="sql-errpos" data-line="2" data-col="15"/)
  assert.match(r.text, /data-sql-goto="2"/)
  // a selection counts lines from its first line
  const sel = await run('select 1;\nselect 2;\nselect * from nope_table', { sel: 'select * from nope_table', sel_line: '3' })
  assert.match(sel.text, /line 3, column 15/)
})

test('a failed statement rolls the whole script back', async () => {
  const r = await run('create table public.sq_half(id int); select * from nope_table')
  assert.match(r.text, /rolled back/i)
  assert.equal(psql(proj.ref, "select to_regclass('public.sq_half') is null").trim(), 't')
})

test('row limit keeps the first rows and says so; no limit keeps all', async () => {
  const q = 'select g as n from generate_series(1, 300) g'
  const lim = await run(q, { limit: '100' })
  assert.match(lim.text, /Showing the first 100 of 300 rows/)
  assert.match(lim.text, /Row limit is 100/)
  const id = resultId(lim.text)
  const js = await html(`${P()}/export?id=${id}&fmt=json`)
  assert.equal(JSON.parse(js.text).length, 100)
  const all = await run(q, { limit: 'none' })
  assert.doesNotMatch(all.text, /Showing the first/)
  assert.equal(JSON.parse((await html(`${P()}/export?id=${resultId(all.text)}&fmt=json`)).text).length, 300)
  const five = await run(q, { limit: '500' })
  assert.doesNotMatch(five.text, /Showing the first/)
})

test('Run as anon and authenticated applies RLS; postgres bypasses it', async () => {
  const setup = await run(`
    create table public.sq_rls(id int primary key, owner uuid, note text);
    insert into public.sq_rls values (1, '11111111-1111-1111-1111-111111111111', 'mine'), (2, '22222222-2222-2222-2222-222222222222', 'theirs'), (3, null, 'public');
    alter table public.sq_rls enable row level security;
    create policy own on public.sq_rls for select to authenticated using (owner = auth.uid());
    create policy pub on public.sq_rls for select to anon using (owner is null);
    grant select on public.sq_rls to anon, authenticated;`)
  assert.doesNotMatch(setup.text, /class="banner error/)
  const count = async (extra) => {
    const r = await run('select * from public.sq_rls order by id', extra)
    return JSON.parse((await html(`${P()}/export?id=${resultId(r.text)}&fmt=json`)).text).map((x) => x.id)
  }
  assert.deepEqual(await count({}), [1, 2, 3])
  assert.deepEqual(await count({ role: 'anon' }), [3])
  assert.deepEqual(await count({ role: 'authenticated', user_id: '11111111-1111-1111-1111-111111111111' }), [1])
  assert.deepEqual(await count({ role: 'authenticated', user_id: '22222222-2222-2222-2222-222222222222' }), [2])
  assert.deepEqual(await count({ role: 'authenticated' }), [])
  assert.deepEqual(await count({ role: 'service_role' }), [1, 2, 3])
  const who = await run('select current_user as u, auth.uid()::text as uid', { role: 'authenticated', user_id: '11111111-1111-1111-1111-111111111111' })
  const row = JSON.parse((await html(`${P()}/export?id=${resultId(who.text)}&fmt=json`)).text)[0]
  assert.equal(row.u, 'authenticated')
  assert.equal(row.uid, '11111111-1111-1111-1111-111111111111')
  // anon cannot write what the policies do not grant
  const w = await run('delete from public.sq_rls where id = 1', { role: 'anon' })
  assert.match(w.text, /DELETE 0/) // no delete policy: RLS hides every row from the statement
  const denied = await run('select * from auth.users', { role: 'anon' })
  assert.match(denied.text, /permission denied/)
  assert.equal(psql(proj.ref, 'select count(*) from public.sq_rls').trim(), '3')
  await run('drop table public.sq_rls')
})

test('Run as refuses scripts that switch the role, and bad ids', async () => {
  for (const s of ['set role postgres; select 1', 'reset role', 'SET LOCAL ROLE supabase_admin', 'set session authorization postgres']) {
    const r = await run(s, { role: 'anon' })
    assert.match(r.text, /changes the role/, s)
  }
  const bad = await run('select 1', { role: 'authenticated', user_id: 'not-a-uuid' })
  assert.match(bad.text, /user id must be a UUID/)
  const unknown = await run('select 1', { role: 'supabase_admin' })
  assert.match(unknown.text, /role must be one of/)
  // postgres too: the session user is supabase_admin, so RESET ROLE would run the rest as superuser.
  // The Run as selector is the way to test a role.
  assert.match((await run('set role anon; reset role; select 1')).text, /changes the role/)
})

test('roll back: a dry run changes nothing', async () => {
  await run('create table public.sq_dry(id int)')
  const r = await run('insert into public.sq_dry values (1),(2),(3); select count(*) as n from public.sq_dry', { rollback: '1' })
  assert.match(r.text, /Rolled back/)
  assert.match(r.text, />3</) // the select inside the transaction saw the rows
  assert.equal(psql(proj.ref, 'select count(*) from public.sq_dry').trim(), '0')
  const ddl = await run('create table public.sq_dry2(id int)', { rollback: '1' })
  assert.match(ddl.text, /Rolled back/)
  assert.equal(psql(proj.ref, "select to_regclass('public.sq_dry2') is null").trim(), 't')
  const real = await run('insert into public.sq_dry values (1)')
  assert.doesNotMatch(real.text, /Rolled back/)
  assert.equal(psql(proj.ref, 'select count(*) from public.sq_dry').trim(), '1')
  // a statement that cannot run in a transaction runs on its own; rollback is refused then
  assert.match((await run('vacuum public.sq_dry', { rollback: '1' })).text, /Roll back needs one transaction/)
  assert.doesNotMatch((await run('vacuum public.sq_dry')).text, /class="banner error/)
  await run('drop table public.sq_dry')
})

test('a dangerous statement still asks first, with every field carried to the dialog', async () => {
  await run('create table public.sq_danger(id int)')
  const ask = await hx(`${P()}/run`, 'POST', { role: 'anon', sql: 'delete from public.sq_danger', limit: '500', rollback: '1', run_id: 'dg1' })
  assert.equal(ask.headers.get('hx-retarget'), '#modal-root')
  assert.match(ask.text, /deletes every row of public\.sq_danger/)
  assert.match(ask.text, /name="limit" value="500"/)
  assert.match(ask.text, /name="rollback" value="1"/)
  assert.match(ask.text, /name="ack" value="1"/)
  assert.match(ask.text, /Roll back is on/)
  assert.doesNotMatch(ask.text, /Run and roll back/)
  // without roll back the dialog offers a safe way out
  const ask2 = await hx(`${P()}/run`, 'POST', { role: 'postgres', sql: 'drop table public.sq_danger', run_id: 'dg2' })
  assert.match(ask2.text, /name="rollback" value="1"[^>]*>Run and roll back/)
  assert.doesNotMatch(ask2.text, /<input type="hidden" name="rollback"/)
  // "Run and roll back" really rolls back
  const safe = await run('drop table public.sq_danger', { rollback: '1' })
  assert.match(safe.text, /Rolled back/)
  assert.equal(psql(proj.ref, "select to_regclass('public.sq_danger') is not null").trim(), 't')
  await run('drop table public.sq_danger')
})

test('saved queries: save, list, open, update, rename, favorite, duplicate, export, delete', async () => {
  const sv = await hx(`${P()}/save`, 'POST', { sql: '-- all users\nselect * from auth.users', tab: 'tab1' })
  assert.equal(sv.status, 200)
  const t = trigger(sv)
  assert.equal(t.sqlSaved.tab, 'tab1')
  assert.equal(t.sqlSaved.name, 'All users')
  const id = t.sqlSaved.id
  assert.ok(id > 0)
  assert.match(sv.text, /id="sqlbar-lists" hx-swap-oob="true"/)
  assert.match(sv.text, new RegExp(`data-snip="${id}"`))
  // the page lists it and opens it
  const page = await html(`${P()}?id=${id}`)
  assert.match(page.text, /select \* from auth\.users/)
  assert.match(page.text, /data-given="1"/)
  assert.match(page.text, new RegExp(`data-snip="${id}"[^>]*>\\s*<a[^>]*aria-current="page"`))
  // update the text, keep the name
  const up = await hx(`${P()}/save`, 'POST', { id: String(id), sql: 'select 42 as answer', tab: 's' + id })
  assert.equal(trigger(up).sqlSaved.name, 'All users')
  assert.match((await html(`${P()}?id=${id}`)).text, /select 42 as answer/)
  // rename (dialog, empty name refused, then ok)
  const dlg = await hx(`${P()}/_rename?id=${id}`)
  assert.match(dlg.text, /<dialog/)
  assert.match(dlg.text, /value="All users"/)
  const empty = await hx(`${P()}/rename`, 'POST', { id: String(id), name: '   ' })
  assert.match(empty.text, /Give the query a name/)
  const rn = await hx(`${P()}/rename`, 'POST', { id: String(id), name: 'The answer <b>' })
  assert.match(rn.headers.get('hx-trigger'), /sqlRenamed/)
  assert.match(rn.text, /The answer &lt;b&gt;/)
  assert.doesNotMatch(rn.text, /The answer <b>/)
  // favorite
  const fav = await hx(`${P()}/fav`, 'POST', { id: String(id), on: '1' })
  assert.match(fav.text, /data-grp="favorites" open/)
  assert.match(fav.text, new RegExp(`data-snip="${id}"[^>]*data-fav="1"`))
  // duplicate answers with a redirect to the copy
  const dup = await hx(`${P()}/dup`, 'POST', { id: String(id) })
  const to = dup.headers.get('hx-redirect')
  assert.match(to, /\/sql\?id=\d+$/)
  const copyId = to.match(/id=(\d+)/)[1]
  assert.match((await html(to)).text, /The answer &lt;b&gt; \(copy\)/)
  // export as a file
  const ex = await html(`${P()}/snippets/${id}/export`)
  assert.match(ex.headers.get('content-disposition'), /attachment; filename="the-answer-b.sql"/)
  assert.equal(ex.text, 'select 42 as answer')
  // delete: confirmation first, then gone
  assert.match((await hx(`${P()}/_delete?id=${id}`)).text, /Delete query/)
  const del = await hx(`${P()}/delete`, 'POST', { id: String(id) })
  assert.match(del.headers.get('hx-trigger'), /sqlDeleted/)
  assert.doesNotMatch(del.text, new RegExp(`data-snip="${id}"`))
  assert.match((await html(`${P()}?id=${id}`)).text, /That saved query does not exist/)
  await hx(`${P()}/delete`, 'POST', { id: copyId })
})

test('saved queries belong to their project', async () => {
  const other = await createProject(srv, 'sqother')
  try {
    const sv = await hx(`${P()}/save`, 'POST', { sql: 'select 1', name: 'private one', tab: 'x' })
    const id = trigger(sv).sqlSaved.id
    const r = await html(`/projects/${other.ref}/sql?id=${id}`)
    assert.match(r.text, /That saved query does not exist/)
    assert.doesNotMatch(r.text, /private one/)
    await hx(`/projects/${other.ref}/sql/rename`, 'POST', { id: String(id), name: 'stolen' })
    await hx(`/projects/${other.ref}/sql/delete`, 'POST', { id: String(id) })
    const still = await html(`${P()}?id=${id}`)
    assert.match(still.text, /private one/)
    assert.doesNotMatch(still.text, /stolen/)
    await hx(`${P()}/delete`, 'POST', { id: String(id) })
  } finally {
    await deleteProject(srv, other.ref)
  }
})

test('history lists every run and opens one as a new tab', async () => {
  await run('select 424242 as hist_marker')
  const page = await html(P())
  const m = page.text.match(/href="[^"]*sql\?history=(\d+)"[^>]*title="select 424242 as hist_marker/)
  assert.ok(m, 'history row')
  const open = await html(`${P()}?history=${m[1]}`)
  assert.match(open.text, /select 424242 as hist_marker/)
  assert.match(open.text, /data-src="history"/)
  const failed = await run('select * from missing_hist_table')
  assert.match(failed.text, /does not exist/)
  assert.match((await html(P())).text, /hmark bad">ERR/)
})

test('templates and examples: 10+ cards that open in the editor', async () => {
  const t = await html(`${P()}/templates`)
  assert.equal(t.status, 200)
  const cards = [...t.text.matchAll(/class="sql-card" href="[^"]*template=([a-z0-9-]+)"/g)].map((x) => x[1])
  assert.ok(cards.length >= 10, `templates: ${cards.length}`)
  for (const need of ['create-table', 'enable-rls', 'updated-at-trigger', 'create-index']) assert.ok(cards.includes(need), need)
  const open = await html(`${P()}?template=create-table`)
  assert.match(open.text, /create table public\.table_name/)
  assert.match(open.text, /data-src="template"/)
  const e = await html(`${P()}/examples`)
  assert.ok([...e.text.matchAll(/class="sql-card"/g)].length >= 4)
  assert.match((await html(`${P()}?example=todo-list`)).text, /create table public\.todos/)
  // the old link style of other modules still works
  assert.match((await html(`${P()}?sql=select%20%27linked%27`)).text, /select &#39;linked&#39;/)
})

test('export: CSV, JSON (typed), Markdown, as a download', async () => {
  const r = await run("select 1 as i, 1.5::numeric as f, true as b, null::text as nul, '{\"a\":1}'::jsonb as j, 'x|y' as pipe")
  const id = resultId(r.text)
  const csv = await html(`${P()}/export?id=${id}&fmt=csv&dl=1`)
  assert.match(csv.headers.get('content-type'), /text\/csv/)
  assert.match(csv.headers.get('content-disposition'), /attachment; filename="results\.csv"/)
  assert.match(csv.text, /^i,f,b,nul,j,pipe\n1,1\.5,t,,"{""a"": 1}",x\|y/)
  const js = JSON.parse((await html(`${P()}/export?id=${id}&fmt=json`)).text)[0]
  assert.deepEqual(js, { i: 1, f: 1.5, b: true, nul: null, j: { a: 1 }, pipe: 'x|y' })
  const md = (await html(`${P()}/export?id=${id}&fmt=md`)).text
  assert.match(md, /^\| i \| f \| b \| nul \| j \| pipe \|\n\| --- /)
  assert.match(md, /x\\\|y/)
  assert.match(md, /NULL/)
  assert.equal((await html(`${P()}/export?id=${id}&fmt=csv`)).headers.get('content-disposition'), null)
  assert.equal((await html(`${P()}/export?id=deadbeef&fmt=csv`)).status, 404)
})

test('result cells and column names are escaped (XSS)', async () => {
  const r = await run(`select '<img src=x onerror=alert(1)>' as "<script>alert(2)</script>"`)
  assert.doesNotMatch(r.text, /<img src=x/)
  assert.doesNotMatch(r.text, /<script>alert/)
  assert.match(r.text, /&lt;img src=x onerror=alert\(1\)&gt;/)
  assert.match(r.text, /&lt;script&gt;alert\(2\)&lt;\/script&gt;/)
  const err = await run(`select '<b>' from "<i>missing"`)
  assert.doesNotMatch(err.text, /<i>missing/)
})

test('running queries: counters, a long query is listed, cancel stops it, terminate needs a real session', async () => {
  const page = await html(`${P()}/activity`)
  assert.equal(page.status, 200)
  for (const l of ['Connections', 'Active queries', 'Idle in transaction', 'Blocked queries', 'Top blocker', 'Longest running']) assert.match(page.text, new RegExp(l))
  assert.match(page.text, /hx-trigger="every 3s"/)
  assert.match(page.text, /data-sql-pause/)
  // start a slow query without waiting for it
  const slow = run('select pg_sleep(20) as slept', { run_id: 'slowrun1' })
  let pid = 0
  for (let i = 0; i < 30 && !pid; i++) {
    await new Promise((r) => setTimeout(r, 300))
    const a = await srv.admin.request('GET', `/projects/${proj.ref}/sql/activity`)
    const s = (a.json?.sessions || []).find((x) => /pg_sleep\(20\)/.test(x.query) && x.state === 'active')
    if (s) pid = s.pid
  }
  assert.ok(pid, 'the slow query shows up')
  const frag = await hx(`${P()}/_activity`)
  assert.match(frag.text, /pg_sleep\(20\)/)
  assert.match(frag.text, /<span class="badge ok">ACTIVE<\/span>/)
  const filtered = await hx(`${P()}/_activity?state=idle&q=pg_sleep`)
  assert.doesNotMatch(filtered.text, /PID \d+ &middot;[^<]*<\/div>[\s\S]*pg_sleep\(20\)/)
  // the confirm dialog names the action
  assert.match((await hx(`${P()}/_session?pid=${pid}&act=cancel`)).text, /Cancel the query of session/)
  assert.match((await hx(`${P()}/_session?pid=${pid}&act=terminate`)).text, /Terminate session/)
  const c = await hx(`${P()}/activity/cancel`, 'POST', { pid: String(pid), terminate: '' })
  assert.match(c.headers.get('hx-trigger'), /closeModal/)
  const res = await slow
  assert.match(res.text, /canceling statement due to user request/)
  // a pid outside this database is refused
  const bad = await hx(`${P()}/activity/cancel`, 'POST', { pid: '1', terminate: '1' })
  assert.match(bad.headers.get('hx-trigger'), /"error":true/)
  const direct = await srv.admin.request('POST', `/projects/${proj.ref}/sql/activity/cancel`, { pid: 1, terminate: true })
  assert.equal(direct.status, 404)
})

test('the editor cancel button stops a run by its id', async () => {
  const slow = run('select pg_sleep(20)', { run_id: 'cancelme1' })
  await new Promise((r) => setTimeout(r, 1200))
  const c = await hx(`${P()}/cancel`, 'POST', { run_id: 'cancelme1' })
  assert.equal(c.status, 204)
  assert.match((await slow).text, /canceling statement due to user request/)
})

test('security: no session, no CSRF token, cross-site, and other projects', async () => {
  for (const [m, p] of [['GET', P()], ['GET', `${P()}/activity`], ['POST', `${P()}/run`], ['POST', `${P()}/save`], ['GET', `${P()}/export?id=x`]]) {
    const r = await fetch(srv.origin + p, { method: m, redirect: 'manual', headers: { origin: srv.origin, 'content-type': 'application/x-www-form-urlencoded' }, body: m === 'POST' ? 'sql=select+1' : undefined })
    assert.ok([303, 401, 403].includes(r.status), `${m} ${p}: ${r.status}`)
    assert.doesNotMatch(await r.text(), /select 1/)
  }
  for (const p of ['run', 'save', 'rename', 'fav', 'dup', 'delete', 'activity/cancel', 'cancel']) {
    const noTok = await html(`${P()}/${p}`, { method: 'POST', headers: { origin: srv.origin, 'content-type': 'application/x-www-form-urlencoded' }, body: 'sql=select+1&id=1&pid=1' })
    assert.equal(noTok.status, 403, `${p} without token`)
    const foreign = await html(`${P()}/${p}`, { method: 'POST', headers: { origin: 'http://evil.test', 'x-csrf-token': csrf, 'content-type': 'application/x-www-form-urlencoded' }, body: 'sql=select+1&id=1&pid=1' })
    assert.equal(foreign.status, 403, `${p} cross-origin`)
  }
  assert.equal((await html('/projects/nosuchproject/sql')).status, 404)
  // a result id of one project is not readable through another project
  const r = await run('select 7 as seven')
  const id = resultId(r.text)
  const other = await createProject(srv, 'sqother2')
  try {
    assert.equal((await html(`/projects/${other.ref}/sql/export?id=${id}&fmt=csv`)).status, 404)
  } finally {
    await deleteProject(srv, other.ref)
  }
  // the admin API needs auth, too
  const anon = await fetch(`${srv.origin}/api/admin/projects/${proj.ref}/sql/exec`, { method: 'POST', headers: { 'content-type': 'application/json' }, body: '{"sql":"select 1"}' })
  assert.equal(anon.status, 401)
  const anon2 = await fetch(`${srv.origin}/api/admin/projects/${proj.ref}/sql/snippets`)
  assert.equal(anon2.status, 401)
})
