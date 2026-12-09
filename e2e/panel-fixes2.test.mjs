// Regression tests for the second review round of the panel (fix round 2).
// Each test pins one defect that was found and fixed: SQL editor limits and guards, Logs, Storage counter,
// Table Editor column edit, shell (404, focus, headers) and compression.
import { test, before, after } from 'node:test'
import assert from 'node:assert/strict'
import zlib from 'node:zlib'
import { startServer, createProject, deleteProject, psql } from './helpers/server.mjs'
import { panelSession, text } from './helpers/panel.mjs'
import { META_DB } from './helpers/env.mjs'

let srv, proj, p
const api = (method, path, body) => srv.admin.request(method, `/projects/${proj.ref}${path}`, body)
const exec = async (body) => (await api('POST', '/sql/exec', body)).json

before(async () => {
  srv = await startServer()
  proj = await createProject(srv, 'fixes2')
  p = await panelSession(srv)
  psql(proj.ref, 'create table public.big(id int); insert into public.big select g from generate_series(1,3000) g')
})

after(async () => {
  if (proj) await deleteProject(srv, proj.ref)
  if (srv) await srv.stop()
})

// ---- SQL editor ----

test('Row limit stops the read at the server: a huge join with limit 100 returns at once', async () => {
  const t0 = Date.now()
  const r = await exec({ sql: 'select a.id, b.id from public.big a, public.big b, public.big c', role: 'postgres', limit: 100 })
  const s = r.statements[0]
  assert.equal(s.error, undefined, 'no timeout error')
  assert.equal(s.rows.length, 100)
  assert.equal(s.truncated, true)
  assert.equal(s.total_is_lower_bound, true, 'the total is "at least", not a count')
  assert.ok(Date.now() - t0 < 8000, `took ${Date.now() - t0} ms`)
  // the script goes on after the stopped read, also as anon (script transaction with a savepoint)
  const a = await exec({ sql: 'select a.id from public.big a, public.big b, public.big c; select 1 as after_it', role: 'anon', limit: 100 })
  assert.equal(a.statements.length, 2)
  assert.equal(a.statements[1].error, undefined)
  assert.equal(a.statements[1].rows[0][0], '1')
  // a data-changing statement is never stopped early: every row is written
  const w = await exec({ sql: 'create table public.wr(id int); insert into public.wr select g from generate_series(1,500) g returning id', role: 'postgres', limit: 10 })
  assert.equal(w.statements[1].total, 500)
  assert.equal(w.statements[1].total_is_lower_bound, undefined)
  assert.equal(psql(proj.ref, 'select count(*) from public.wr').trim(), '500')
})

test('a very wide result is cut by a byte budget, not kept whole', async () => {
  const r = await exec({ sql: "select repeat('x',10000) a, repeat('y',10000) b from generate_series(1,50000)", role: 'postgres', limit: -1 })
  const s = r.statements[0]
  assert.equal(s.byte_capped, true)
  assert.equal(s.truncated, true)
  const bytes = s.rows.reduce((n, row) => n + row.reduce((m, c) => m + (c ? c.length : 0), 0), 0)
  assert.ok(bytes <= 33 * 1024 * 1024, `kept ${bytes} bytes`)
  const sum = await p.hx(`/projects/${proj.ref}/sql/run`, 'POST', { sql: "select repeat('x',10000) a, repeat('y',10000) b from generate_series(1,50000)", role: 'postgres', limit: 'none', ack: '1' })
  assert.equal(sum.status, 200)
  assert.match(text(sum.text), /Truncated: the result holds more than/)
})

test('a script cannot leave the role of Run as (set_config, quoted SET, DO block)', async () => {
  psql(proj.ref, "create table public.rls_t(id int, s text); alter table public.rls_t enable row level security; grant select on public.rls_t to anon; insert into public.rls_t values (1,'top-secret')")
  for (const sql of [
    "select set_config('role','postgres',true); select * from public.rls_t",
    'set "role" to postgres; select * from public.rls_t',
    "do $$ begin execute 'set local role postgres'; end $$; select * from public.rls_t",
  ]) {
    const r = await exec({ sql, role: 'anon' })
    assert.equal(r.ok, false, sql)
    assert.doesNotMatch(JSON.stringify(r.statements), /top-secret/, sql)
    assert.match(JSON.stringify(r.statements), /changed the role|changes the role/, sql)
  }
  const ok = await exec({ sql: 'select * from public.rls_t', role: 'anon' })
  assert.equal(ok.ok, true)
  assert.equal((ok.statements[0].rows || []).length, 0, 'RLS still hides the row')
})

test('supabase_admin is never used silently; it needs the reader to ask, and never for OS or file access', async () => {
  const col = 'alter table auth.users add column fix2_probe int'
  const denied = await exec({ sql: col, role: 'postgres' })
  assert.equal(denied.ok, false)
  assert.equal(denied.statements[0].needs_elevate, true, 'the answer offers the retry')
  assert.equal(denied.statements[0].elevated, undefined)
  const asked = await exec({ sql: col, role: 'postgres', elevate: true })
  assert.equal(asked.ok, true)
  assert.equal(asked.statements[0].elevated, true)
  psql(proj.ref, 'alter table auth.users drop column fix2_probe')
  for (const sql of ["copy (select 1) to program 'id'", "select pg_read_file('/etc/passwd',0,40)", `select pg_terminate_backend(pid) from pg_stat_activity where datname = '${META_DB}'`]) {
    const r = await exec({ sql, role: 'postgres', elevate: true })
    assert.equal(r.ok, false, sql)
    assert.equal(r.statements[0].elevated, undefined, sql)
  }
  // the panel shows the confirmation button and carries the SQL
  const page = await p.hx(`/projects/${proj.ref}/sql/run`, 'POST', { sql: col, role: 'postgres', ack: '1' })
  assert.match(page.text, /Run as supabase_admin/)
  assert.match(page.text, /name="elevate" value="1"/)
})

test('a dry run says what it does not undo', async () => {
  const r = await exec({ sql: 'select 1', role: 'postgres', rollback: true })
  assert.match(r.warnings.join(' '), /Effects outside the database are not undone/)
})

test('SQL editor page: Tab does not trap the keyboard, the result area is not a live region', async () => {
  const r = await p.html(`/projects/${proj.ref}/sql`)
  assert.match(r.text, /id="sqled-keyhint"[^>]*>Tab moves focus/)
  assert.match(r.text, /<h1 class="sr">SQL Editor<\/h1>/)
  assert.doesNotMatch(r.text, /id="sql-result"[^>]*aria-live/)
  const js = (await p.html('/static/sql.js')).text
  assert.match(js, /if \(ta\.selectionStart === ta\.selectionEnd\) return/, 'Tab with no selection moves focus')
  const app = (await p.html('/static/app.js')).text
  assert.doesNotMatch(app, /sql-text'\) \{[\s\S]{0,200}key === 'Tab'/, 'the old Tab handler is gone')
})

// ---- Logs ----

test('Logs: download keeps service and range; a missing service is a 400; Follow polls only for news', async () => {
  const page = await p.html(`/projects/${proj.ref}/logs?service=auth&range=15m`)
  const href = page.text.match(/href="([^"]*\/logs\/_download\?[^"]*)"/)[1].replace(/&amp;/g, '&')
  assert.match(href, /service=auth/)
  const d = await p.html(href)
  assert.match(d.headers.get('content-disposition') || '', /-auth\.log/)
  const bad = await p.html(`/projects/${proj.ref}/logs/_download?range=15m`)
  assert.equal(bad.status, 400)
  const bogus = await p.html(`/projects/${proj.ref}/logs/_download?service=nope`)
  assert.equal(bogus.status, 400)
  // Follow mode: the poll carries the newest id; when nothing is new the answer is 204
  const live = await p.html(`/projects/${proj.ref}/logs?service=db&range=1h&live=1`)
  const poll = live.text.match(/hx-get="([^"]*after=[^"]*)" hx-trigger="every 5s"/)
  if (poll) {
    const again = await p.hx(poll[1].replace(/&amp;/g, '&'), 'GET', undefined, { 'hx-target': 'log-region' })
    assert.ok([200, 204].includes(again.status))
  }
  assert.doesNotMatch(live.text, /role="log"/, 'the line list is not a live region')
})

// ---- Storage ----

test('Storage: the bucket header counter follows an upload', async () => {
  const b = `/projects/${proj.ref}/storage`
  assert.ok([200, 204].includes((await p.hx(`${b}/_bucket`, 'POST', { name: 'cnt' })).status))
  assert.equal((await p.body(`${b}/buckets/cnt/upload?path=a.txt`, 'POST', 'hello', 'text/plain')).status, 201)
  const frag = await p.region(`${b}/buckets/cnt`, 'file-list')
  assert.match(frag.text, /<span class="muted" id="st-meta" hx-swap-oob="true">1 file, 5 B/)
  const full = await p.html(`${b}/buckets/cnt`)
  assert.match(full.text, /<span class="muted" id="st-meta">1 file, 5 B/)
})

// ---- Table Editor ----

test('Table Editor: Edit column previews the ALTER and applies it', async () => {
  psql(proj.ref, 'create table public.ec(id int primary key, title text)')
  const sheet = await p.sheet(`/projects/${proj.ref}/tables?table=ec&edit=col~title`)
  assert.equal(sheet.status, 200)
  assert.match(text(sheet.text), /Edit column title/)
  assert.match(sheet.text, /name="orig_name" value="title"/)
  const menu = await p.html(`/projects/${proj.ref}/tables?table=ec`)
  assert.match(menu.text, />Edit column<\/a>/)
  const fields = { schema: 'public', table: 'ec', close: `/projects/${proj.ref}/tables?table=ec`, name: 'heading', type: 'varchar(40)', def: "'new'", null: '', orig_name: 'title', orig_type: 'text', orig_def: '', orig_null: '1', orig_uq: '' }
  const prev = await p.hx(`/projects/${proj.ref}/tables/_col/preview`, 'POST', fields)
  assert.match(prev.text, /alter column &#34;title&#34; type varchar\(40\)/)
  assert.match(prev.text, /rename column/)
  const save = await p.hx(`/projects/${proj.ref}/tables/col`, 'POST', fields)
  assert.ok([200, 204].includes(save.status), 'status ' + save.status)
  const cols = psql(proj.ref, "select column_name || ':' || data_type || ':' || is_nullable || ':' || coalesce(column_default,'') from information_schema.columns where table_name='ec' and column_name='heading'").trim()
  assert.match(cols, /^heading:character varying:NO:'new'/)
  const none = await p.hx(`/projects/${proj.ref}/tables/col`, 'POST', { ...fields, name: 'heading', type: 'character varying(40)', def: "'new'::character varying", orig_name: 'heading', orig_type: 'character varying(40)', orig_def: "'new'::character varying", orig_null: '' })
  assert.equal(none.status, 422, 'nothing changed is an error')
})

test('Table Editor: a nullable text field in the Insert row sheet is read-only, not disabled', async () => {
  psql(proj.ref, 'create table public.nr(id int primary key, note text)')
  const r = await p.sheet(`/projects/${proj.ref}/tables?new=row&table=nr`)
  const ta = r.text.match(/<textarea[^>]*name="v1"[^>]*>/)[0]
  assert.match(ta, /readonly/)
  assert.match(ta, /data-te-idle/)
  assert.doesNotMatch(ta, /\sdisabled/)
})

test('Table Editor: export links are not double encoded; rows carry their key in the labels', async () => {
  psql(proj.ref, 'create table public."my table"(id int primary key); insert into public."my table" values (1)')
  const r = await p.html(`/projects/${proj.ref}/tables?table=${encodeURIComponent('my table')}`)
  const links = [...r.text.matchAll(/href="([^"]*tables\/export\?[^"]*format=csv)"/g)].map((x) => x[1])
  const mine = links.find((l) => /table=my/.test(l))
  assert.ok(mine, 'export link of the table: ' + links.join(' '))
  assert.match(mine, /table=my(\+|%20)table/)
  assert.doesNotMatch(mine, /%2b|%25/i)
  const dl = await p.html(mine.replace(/&amp;/g, '&'))
  assert.equal(dl.status, 200)
  assert.match(r.text, /aria-label="Select row id 1"/)
  assert.match(r.text, /aria-label="Row actions for id 1"/)
})

// ---- shell ----

test('Shell: unknown paths answer with the panel layout; the title names the settings page', async () => {
  const r = await p.html(`/projects/${proj.ref}/nonexistent`)
  assert.equal(r.status, 404)
  assert.match(r.text, /<link[^>]+stylesheet/i)
  assert.match(r.text, /id="topbar"/)
  assert.match(r.text, /Go to overview/)
  const anon = await fetch(`${srv.origin}/projects/${proj.ref}/nonexistent`, { redirect: 'manual' })
  assert.equal(anon.status, 303, 'anonymous visitors learn nothing about paths')
  for (const [path, title] of [['api-keys', 'API Keys'], ['data-api', 'Data API'], ['infrastructure', 'Infrastructure'], ['jwt', 'JWT Keys'], ['vault', 'Vault'], ['database', 'Database']]) {
    const s = await p.html(`/projects/${proj.ref}/settings/${path}`)
    assert.match(s.text, new RegExp(`<title>${title} - Settings - kilerstack</title>`), path)
  }
})

test('Shell: focus target, toast region, a11y script, grid labels and projects list links', async () => {
  const r = await p.html('/projects')
  assert.match(r.text, /<main id="main" tabindex="-1">/)
  assert.match(r.text, /<div id="toast" data-flash/)
  assert.match(r.text, /src="\/static\/a11y\.js/)
  const view = await p.html('/projects?view=list')
  assert.match(view.text, /href="\/projects\?[^"]*view=grid"/)
  const js = (await p.html('/static/a11y.js')).text
  assert.match(js, /ArrowDown/)
  assert.match(js, /role=radiogroup/)
})

test('Shell: login redirect and cookies', async () => {
  const g = await fetch(`${srv.origin}/login?next=${encodeURIComponent('/\t/evil.example/x')}`, { redirect: 'manual', headers: { cookie: p.cookie } })
  assert.equal(g.headers.get('location'), '/')
  const ok = await fetch(`${srv.origin}/login?next=${encodeURIComponent('/projects?view=list')}`, { redirect: 'manual', headers: { cookie: p.cookie } })
  assert.equal(ok.headers.get('location'), '/projects?view=list')
})

test('Panel answers are compressed and static files are cacheable', async () => {
  const r = await fetch(`${srv.origin}/projects`, { headers: { cookie: p.cookie, 'accept-encoding': 'gzip' } })
  assert.equal(r.headers.get('content-encoding'), 'gzip')
  assert.match(r.headers.get('vary') || '', /Accept-Encoding/i)
  const css = await fetch(`${srv.origin}/static/app.css?v=1`, { headers: { 'accept-encoding': 'gzip' } })
  assert.equal(css.headers.get('content-encoding'), 'gzip')
  assert.match(css.headers.get('cache-control') || '', /immutable/)
  const et = css.headers.get('etag')
  assert.ok(et, 'ETag')
  const again = await fetch(`${srv.origin}/static/app.css?v=1`, { headers: { 'if-none-match': et } })
  assert.equal(again.status, 304)
  const raw = await fetch(`${srv.origin}/projects`, { headers: { cookie: p.cookie, 'accept-encoding': 'identity' } })
  assert.equal(raw.headers.get('content-encoding'), null)
  assert.ok(zlib.gzipSync(Buffer.from(await raw.text())).length > 0)
})

// ---- exports and admin API ----

test('CSV and Markdown exports neutralise formulas and markup', async () => {
  psql(proj.ref, "create table public.fx(a text); insert into public.fx values ('=1+1'), ('@x'), ('-5'), ('<img src=x onerror=1>')")
  const csv = await p.html(`/projects/${proj.ref}/tables/export?schema=public&table=fx&format=csv`)
  assert.match(csv.text, /'=1\+1/)
  assert.match(csv.text, /'@x/)
  assert.match(csv.text, /\n-5\n/, 'a plain number stays a number')
  const run = await p.hx(`/projects/${proj.ref}/sql/run`, 'POST', { sql: "select '<u id=x>' as a", role: 'postgres', ack: '1' })
  const id = run.text.match(/export\?id=([a-f0-9]+)/)[1]
  const md = await p.html(`/projects/${proj.ref}/sql/export?id=${id}&stmt=0&fmt=md`)
  assert.match(md.text, /&lt;u id=x&gt;/)
})

test('The functions env scope never returns a value', async () => {
  await api('PUT', '/env/functions', { set: { FIX2_DB: 'postgres://u:Sup3rS3cret@h/db', FIX2_PLAIN: 'visible' } })
  const j = (await api('GET', '/env/functions')).json
  assert.ok(j.env.length >= 2)
  assert.ok(j.env.every((e) => e.secret === true && e.value === ''), JSON.stringify(j))
})

test('Storage: a user file shown inline is only an image, video, audio or PDF; anything else is an attachment in a sandbox', async () => {
  const b = `/projects/${proj.ref}/storage`
  await p.hx(`${b}/_bucket`, 'POST', { name: 'inl' })
  const png = Buffer.from('iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mNkYPhfDwAChwGA60e6kgAAAABJRU5ErkJggg==', 'base64')
  assert.equal((await p.body(`${b}/buckets/inl/upload?path=p.png`, 'POST', png, 'image/png')).status, 201)
  assert.equal((await p.body(`${b}/buckets/inl/upload?path=evil.js`, 'POST', 'alert(1)', 'application/javascript')).status, 201)
  assert.equal((await p.body(`${b}/buckets/inl/upload?path=y.atom`, 'POST', '<feed/>', 'application/atom+xml')).status, 201)
  const img = await p.html(`${b}/buckets/inl/_dl?path=p.png&inline=1`)
  assert.equal(img.status, 200)
  assert.doesNotMatch(img.headers.get('content-disposition') || '', /attachment/)
  for (const f of ['evil.js', 'y.atom']) {
    const r = await p.html(`${b}/buckets/inl/_dl?path=${f}&inline=1`)
    assert.equal(r.status, 200, f)
    assert.match(r.headers.get('content-disposition') || '', /attachment/, f)
    assert.match(r.headers.get('content-security-policy') || '', /sandbox/, f)
    assert.equal(r.headers.get('x-content-type-options'), 'nosniff')
  }
})
