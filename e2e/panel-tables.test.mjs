// Table Editor acceptance: list, paging, filter, sort, Role (RLS), insert, edit, delete, New table, Definition, export.
// Uses the panel HTML routes like a browser with htmx would. Data is checked through psql.
import { test, before, after } from 'node:test'
import realAssert from 'node:assert/strict'
// match and doesNotMatch with a short message: the pages are large.
const assert = Object.assign((...a) => realAssert(...a), realAssert, {
  match(t, re) { if (!re.test(t)) throw new Error(`no match for ${re}; page says: ${String(t).replace(/<svg.*?<\/svg>/gs, '').replace(/\s+/g, ' ').slice(0, 700)}`) },
  doesNotMatch(t, re) { if (re.test(t)) throw new Error(`unexpected match for ${re}`) },
})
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
const T = (q) => `/projects/${proj.ref}/tables${q || ''}`
const view = (q) => hx(T(q), 'GET', undefined, { 'hx-target': 'te-view' })
const sheet = (q) => hx(T(q), 'GET', undefined, { 'hx-target': 'sheet-root' })
const count = (sql) => Number(psql(proj.ref, sql).trim())
const key = (o) => JSON.stringify(o)

before(async () => {
  srv = await startServer()
  proj = await createProject(srv, 'tabt')
  const g = await fetch(srv.origin + '/login')
  const lc = g.headers.getSetCookie().map((c) => c.split(';')[0]).join('; ')
  const tok = (await g.text()).match(/name="_login" value="([^"]+)"/)[1]
  const p = await fetch(srv.origin + '/login', {
    method: 'POST', redirect: 'manual',
    headers: { cookie: lc, origin: srv.origin, 'content-type': 'application/x-www-form-urlencoded' },
    body: new URLSearchParams({ _login: tok, password: srv.password, next: '/' }).toString(),
  })
  cookie = p.headers.getSetCookie().map((c) => c.split(';')[0]).filter((c) => c.includes('session')).join('; ')
  csrf = (await (await html('/projects')).text).match(/name="csrf" content="([^"]+)"/)[1]
  psql(proj.ref, `
    create table public.items(n int primary key, name text not null, note text, qty int default 1);
    insert into public.items select g, 'item ' || g, case when g % 10 = 0 then null else 'note ' || g end, g % 7 from generate_series(1, 120) g;
    insert into public.items(n, name, note) values (1000, '<script>alert(1)</script>', 'x"y''z');
    alter table public.items enable row level security;
    create policy easy on public.items for select to anon using (n <= 5);
    create policy auth_all on public.items for select to authenticated using (true);
    create policy auth_ins on public.items for insert to authenticated with check (n >= 2000);
    grant select, insert, update, delete on public.items to anon, authenticated;
    create table public.nopk(a text, b int);
    insert into public.nopk values ('x', 1), ('y', 2), ('z', 3);
    create table public.locked(id int primary key);
    insert into public.locked values (1);
    revoke all on public.locked from anon;
    create view public.item_names as select name from public.items;
  `)
})

after(async () => {
  if (proj) await deleteProject(srv, proj.ref)
  if (srv) await srv.stop()
})

test('page lists tables with RLS state, open tabs and the grid', async () => {
  const r = await html(T('?table=items&open=items,nopk'))
  assert.equal(r.status, 200)
  assert.match(r.text, /id="te-list"/)
  assert.match(r.text, /data-name="items"/)
  assert.match(r.text, /data-name="item_names" data-kind="view"/)
  assert.match(r.text, /class="te-count">3<\/span>RLS policies/)
  assert.match(r.text, /class="te-tab on"/)
  assert.match(r.text, /<span>nopk<\/span>/)
  assert.match(r.text, /<td data-col="name">item 7<\/td>/)
  assert.match(r.text, /Page <input[^>]*value="1"/)
  assert.match(r.text, /of 2/)
  assert.match(r.text, /121 records/)
  assert.match(r.text, /<span class="te-ty">integer<\/span>/)
  const home = await html(T(''))
  assert.match(home.text, /Select a table/)
})

test('paging, rows per page, sort and filters run on the server', async () => {
  const p2 = await view('?table=items&page=2')
  assert.match(p2.text, /<td data-col="n">101<\/td>/)
  assert.doesNotMatch(p2.text, /<td data-col="n">100<\/td>/)
  assert.doesNotMatch(p2.text, /<html/)
  assert.match(p2.text, /id="te-view"/)
  const s25 = await view('?table=items&size=25&page=2')
  assert.match(s25.text, /of 5/)
  assert.match(s25.text, /<td data-col="n">26<\/td>/)
  const sorted = await view('?table=items&sort=n:desc&size=25')
  assert.ok(sorted.text.indexOf('>1000<') < sorted.text.indexOf('>120<'))
  assert.match(sorted.text, /Sorted by 1 rule/)
  const f = await view('?table=items&f=n.gt.115')
  assert.match(f.text, /6 records/)
  assert.match(f.text, /<td data-col="n">120<\/td>/)
  assert.doesNotMatch(f.text, /<td data-col="n">115<\/td>/)
  assert.match(f.text, /n &gt; 115/)
  const nul = await view('?table=items&f=note.is.null')
  assert.match(nul.text, /12 records/)
  const ilike = await view('?table=items&f=name.ilike.%25item 11%25')
  assert.match(ilike.text, /11 records|1 record/)
  // typed filter text becomes a filter in the URL
  const typed = await hx(T('?table=items&fq=n%20%3E%20118'), 'GET', undefined, { 'hx-target': 'te-view' })
  assert.match(typed.headers.get('hx-push-url') || '', /f=n\.gt\.118/)
  assert.match(typed.text, /3 records/)
  const search = await hx(T('?table=items&fq=note%2013'), 'GET', undefined, { 'hx-target': 'te-view' })
  assert.match(search.headers.get('hx-push-url') || '', /f=%2A\.search\.note/)
  const multi = await view('?table=items&sortc=qty&sortd=desc&sortc=n&sortd=asc')
  assert.match(multi.text, /Sorted by 2 rules/)
  // injection attempts do nothing
  const inj = await view(`?table=items&f=${encodeURIComponent("name.eq.x' or '1'='1")}`)
  assert.match(inj.text, /0 records|No rows match/)
  const inj2 = await view(`?table=items&sort=${encodeURIComponent('n;drop table items:asc')}`)
  assert.equal(inj2.status, 200)
  assert.equal(count('select count(*) from public.items'), 121)
  const bad = await view('?table=items&f=n.eq.abc')
  assert.match(bad.text, /class="banner error"/)
  assert.match(bad.text, /invalid input syntax/)
  const past = await view('?table=items&page=999')
  assert.doesNotMatch(past.text, /This table has no rows\./)
})

test('values are escaped in the grid', async () => {
  const r = await view('?table=items&page=2')
  assert.doesNotMatch(r.text, /<script>alert/)
  assert.match(r.text, /&lt;script&gt;alert\(1\)&lt;\/script&gt;/)
})

test('Role anon and authenticated see what row level security allows', async () => {
  const pg = await view('?table=items&role=postgres')
  assert.match(pg.text, /121 records/)
  const anon = await view('?table=items&role=anon')
  assert.match(anon.text, /5 records/)
  assert.match(anon.text, /Viewing as <b>anon<\/b>/)
  assert.doesNotMatch(anon.text, /<td data-col="n">6<\/td>/)
  const auth = await view('?table=items&role=authenticated')
  assert.match(auth.text, /121 records/)
  // no table privilege: a real permission error, not an empty grid
  const locked = await view('?table=locked&role=anon')
  assert.match(locked.text, /permission denied/)
  const lockedPg = await view('?table=locked')
  assert.match(lockedPg.text, /<td data-col="id">1<\/td>/)
  const popover = await html(T('?table=items&role=authenticated'))
  assert.match(popover.text, /name="uq"/)
  const users = await hx(T('/_users?uq=zzz-nobody'), 'GET')
  assert.match(users.text, /No user matches/)
})

test('Role: writes as anon or authenticated are tested by RLS and rolled back', async () => {
  const meta = (extra) => ({ schema: 'public', table: 'items', n: '4', c0: 'n', c1: 'name', c2: 'note', c3: 'qty', m0: 'value', m1: 'value', m2: 'null', m3: 'default', ...extra })
  // authenticated: policy needs n >= 2000
  const denied = await hx(T('/row'), 'POST', { ...meta({ role: 'authenticated', op: 'insert', v0: '5000000'.slice(0, 1) + '5', v1: 'nope' }) })
  assert.equal(denied.status, 422)
  assert.match(denied.text, /row-level security/)
  const okRb = await hx(T('/row'), 'POST', { ...meta({ role: 'authenticated', op: 'insert', v0: '2500', v1: 'tested' }) })
  assert.equal(okRb.status, 200)
  assert.match(okRb.text, /Tested as authenticated/)
  assert.match(okRb.text, /Nothing was saved/)
  assert.equal(count("select count(*) from public.items where n = 2500"), 0)
  // anon has no insert policy
  const anon = await hx(T('/row'), 'POST', { ...meta({ role: 'anon', op: 'insert', v0: '2600', v1: 'x' }) })
  assert.equal(anon.status, 422)
  assert.match(anon.text, /row-level security|permission denied/)
  // delete as anon: no delete policy, so no row is visible to delete
  const del = await hx(T('/delete-rows'), 'POST', { schema: 'public', table: 'items', role: 'anon', uid: '', key: key({ n: '1' }) })
  assert.equal(del.status, 422)
  assert.equal(count('select count(*) from public.items where n = 1'), 1)
})

test('insert, edit and delete rows as postgres, with confirmation', async () => {
  const f = { schema: 'public', table: 'items', role: 'postgres', uid: '', n: '4', c0: 'n', c1: 'name', c2: 'note', c3: 'qty' }
  const ins = await hx(T('/row'), 'POST', { ...f, op: 'insert', m0: 'value', v0: '5000', m1: 'value', v1: 'fresh row', m2: 'null', v2: '', m3: 'default', v3: '' })
  assert.equal(ins.status, 204)
  assert.match(ins.headers.get('hx-trigger') || '', /teRefresh/)
  assert.equal(psql(proj.ref, "select name || '|' || coalesce(note,'NULL') || '|' || qty from public.items where n = 5000").trim(), 'fresh row|NULL|1')
  // required field missing
  const bad = await hx(T('/row'), 'POST', { ...f, op: 'insert', m0: 'value', v0: '', m1: 'value', v1: 'x', m2: 'null', m3: 'default' })
  assert.equal(bad.status, 422)
  assert.match(bad.text, /needs a value/)
  // duplicate key
  const dup = await hx(T('/row'), 'POST', { ...f, op: 'insert', m0: 'value', v0: '5000', m1: 'value', v1: 'again', m2: 'null', m3: 'default' })
  assert.equal(dup.status, 422)
  assert.match(dup.text, /duplicate key/)
  // edit sheet shows the row
  const sh = await sheet('?table=items&edit=' + encodeURIComponent(key({ n: '5000' })))
  assert.match(sh.text, /Update row from items/)
  assert.match(sh.text, /value="fresh row"/)
  // update: only the changed field travels
  const upd = await hx(T('/row'), 'POST', { ...f, op: 'update', key: key({ n: '5000' }),
    m0: 'value', v0: '5000', o0: '5000', m1: 'value', v1: 'renamed', o1: 'fresh row', m2: 'value', v2: 'hello', o2: '', on2: '1', m3: 'value', v3: '1', o3: '1' })
  assert.equal(upd.status, 204)
  assert.equal(psql(proj.ref, "select name || '|' || note from public.items where n = 5000").trim(), 'renamed|hello')
  const none = await hx(T('/row'), 'POST', { ...f, op: 'update', key: key({ n: '5000' }), m0: 'value', v0: '5000', o0: '5000', m1: 'value', v1: 'renamed', o1: 'renamed', m2: 'value', v2: 'hello', o2: 'hello', m3: 'value', v3: '1', o3: '1' })
  assert.equal(none.status, 422)
  assert.match(none.text, /Nothing changed/)
  // duplicate prefills and clears the primary key
  const dsheet = await sheet('?table=items&new=row&from=' + encodeURIComponent(key({ n: '5000' })))
  assert.match(dsheet.text, /Add new row to items/)
  assert.match(dsheet.text, /value="renamed"/)
  // delete asks first, then deletes
  const dlg = await hx(T('/_delete-rows'), 'POST', { schema: 'public', table: 'items', role: 'postgres', uid: '', key: key({ n: '5000' }) })
  assert.match(dlg.text, /<dialog/)
  assert.match(dlg.text, /Delete 1 row\?/)
  const gone = await hx(T('/delete-rows'), 'POST', { schema: 'public', table: 'items', role: 'postgres', uid: '', key: key({ n: '5000' }) })
  assert.equal(gone.status, 204)
  assert.equal(count('select count(*) from public.items where n = 5000'), 0)
  // a table without a primary key is edited through ctid
  const g = await html(T('?table=nopk'))
  const ctid = g.text.match(/data-key="([^"]*ctid[^"]*)"/)
  assert.ok(ctid, 'ctid key expected for a table without a primary key')
  const raw = ctid[1].replace(/&#34;/g, '"')
  const del2 = await hx(T('/delete-rows'), 'POST', { schema: 'public', table: 'nopk', role: 'postgres', uid: '', key: raw })
  assert.equal(del2.status, 204)
  assert.equal(count('select count(*) from public.nopk'), 2)
  // a bad key is refused
  const badKey = await hx(T('/delete-rows'), 'POST', { schema: 'public', table: 'items', role: 'postgres', uid: '', key: key({ name: 'item 1' }) })
  assert.equal(badKey.status, 422)
  // views are read-only
  const v = await html(T('?table=item_names'))
  assert.doesNotMatch(v.text, /id="te-insert-row"/)
})

test('New table sheet: columns, foreign key, preview, create', async () => {
  const sh = await sheet('?new=table')
  assert.match(sh.text, /Create a new table under public/)
  assert.match(sh.text, /Enable Row Level Security/)
  assert.match(sh.text, /Enable Realtime/)
  assert.match(sh.text, /Add foreign key relation/)
  assert.match(sh.text, /<option value="int8" label="signed eight-byte integer">/)
  const form = { schema: 'public', name: 'orders', comment: 'Customer orders', rls: '1', rt: '1', api: '1', close: T(''), ncols: '2', nfk: '0',
    c0_name: 'id', c0_type: 'uuid', c0_def: 'gen_random_uuid()', c0_pk: '1', c1_name: 'item_n', c1_type: 'int4', c1_def: '', c1_null: '1' }
  const add = await hx(T('/_new/op'), 'POST', { ...form, op: 'addcol' })
  assert.match(add.text, /name="c2_name"/)
  // foreign key panel and save
  const fkp = await hx(T('/_new/fk'), 'POST', { ...form, fkop: 'open' })
  assert.match(fkp.text, /Add foreign key relationship to new table/)
  assert.match(fkp.text, /<option\s*>items<\/option>/)
  const fkSel = await hx(T('/_new/fk'), 'POST', { ...form, fkn_schema: 'public', fkn_table: 'items', fkn_n: '1', fkn_l0: 'item_n', fkn_r0: '', fkn_prevs: 'public', fkn_prevt: '' })
  assert.match(fkSel.text, /<option selected>n<\/option>/)
  const saveBad = await hx(T('/_new/op'), 'POST', { ...form, op: 'fk-save', fkn_schema: 'public', fkn_table: 'items', fkn_n: '1', fkn_l0: '', fkn_r0: 'n' })
  assert.equal(saveBad.status, 422)
  const saved = await hx(T('/_new/op'), 'POST', { ...form, op: 'fk-save', fkn_schema: 'public', fkn_table: 'items', fkn_n: '1', fkn_l0: 'item_n', fkn_r0: 'n', fkn_upd: 'no action', fkn_del: 'cascade' })
  assert.equal(saved.status, 200)
  assert.match(saved.text, /name="fk0_cols" value="item_n"/)
  const pv = await hx(T('/_new/preview'), 'POST', { ...form, nfk: '1', fk0_cols: 'item_n', fk0_rs: 'public', fk0_rt: 'items', fk0_rc: 'n', fk0_upd: 'no action', fk0_del: 'cascade' })
  assert.match(pv.text, /foreign key \(&#34;item_n&#34;\) references &#34;public&#34;\.&#34;items&#34; \(&#34;n&#34;\) on delete cascade/)
  assert.match(pv.text, /enable row level security/)
  assert.match(pv.text, /supabase_realtime add table/)
  // bad names are refused with a field error
  const badName = await hx(T('/new'), 'POST', { ...form, name: 'bad name; drop table items' })
  assert.equal(badName.status, 422)
  assert.match(badName.text, /Use letters, digits and _/)
  const ok = await hx(T('/new'), 'POST', { ...form, nfk: '1', fk0_cols: 'item_n', fk0_rs: 'public', fk0_rt: 'items', fk0_rc: 'n', fk0_upd: 'no action', fk0_del: 'cascade' })
  assert.equal(ok.status, 204)
  assert.match(ok.headers.get('hx-redirect') || '', /table=orders/)
  assert.equal(psql(proj.ref, "select relrowsecurity from pg_class where relname = 'orders'").trim(), 't')
  assert.equal(count("select count(*) from pg_publication_tables where pubname = 'supabase_realtime' and tablename = 'orders'"), 1)
  assert.equal(psql(proj.ref, "select obj_description('public.orders'::regclass)").trim(), 'Customer orders')
  assert.equal(count("select count(*) from pg_constraint where conrelid = 'public.orders'::regclass and contype = 'f' and confdeltype = 'c'"), 1)
  // Data API off revokes anon and authenticated
  const off = { ...form, name: 'private_t', rt: '', fk0_cols: undefined }
  delete off.api
  delete off.fk0_cols
  const made = await hx(T('/new'), 'POST', off)
  assert.equal(made.status, 204)
  assert.equal(psql(proj.ref, "select has_table_privilege('anon', 'public.private_t', 'select')").trim(), 'f')
})

test('Definition view shows CREATE TABLE, constraints, indexes and policies', async () => {
  const r = await view('?table=items&view=definition')
  assert.match(r.text, /SQL Definition of <code>items<\/code>/)
  assert.match(r.text, /sx-k">create<\/span> <span class="sx-k">table/)
  assert.match(r.text, /PRIMARY KEY/)
  assert.match(r.text, /create policy/)
  assert.match(r.text, /auth_all/)
  const txt = await hx(T('/definition?schema=public&table=items'))
  assert.match(txt.text, /^create table "public"\."items" \(/)
  assert.match(txt.text, /enable row level security/)
  const v = await view('?table=item_names&view=definition')
  assert.match(v.text, /create<\/span> <span class="sx-k">view/)
  const pol = await view('?table=items&view=policies')
  assert.match(pol.text, /Policies of <code>items<\/code>/)
  assert.match(pol.text, /auth_ins/)
})

test('export as CSV, JSON and SQL (whole table or chosen rows)', async () => {
  const csv = await html(T('/export?schema=public&table=nopk&format=csv'))
  assert.equal(csv.status, 200)
  assert.match(csv.headers.get('content-disposition') || '', /attachment; filename="nopk\.csv"/)
  assert.match(csv.text, /^a,b\n/)
  const json = await html(T('/export?schema=public&table=items&format=json&key=' + encodeURIComponent(key({ n: '2' }))))
  const parsed = JSON.parse(json.text)
  assert.equal(parsed.length, 1)
  assert.deepEqual(parsed[0], { n: 2, name: 'item 2', note: 'note 2', qty: 2 })
  const sql = await html(T('/export?schema=public&table=items&format=sql&key=' + encodeURIComponent(key({ n: '1000' }))))
  assert.match(sql.text, /insert into "public"\."items" \("n", "name", "note", "qty"\) values \(1000, '<script>alert\(1\)<\/script>', 'x"y''z', 1\);/)
  const badFmt = await html(T('/export?schema=public&table=items&format=exe'))
  assert.equal(badFmt.status, 400)
})

test('table menu: duplicate, edit, add and delete column, realtime, drop', async () => {
  const dup = await hx(T('/dup'), 'POST', { schema: 'public', table: 'nopk', name: 'nopk_copy', data: '1' })
  assert.equal(dup.status, 204)
  assert.equal(count('select count(*) from public.nopk_copy'), 2)
  const dupBad = await hx(T('/dup'), 'POST', { schema: 'public', table: 'nopk', name: 'nopk' })
  assert.equal(dupBad.status, 422)
  // add column
  const pre = await hx(T('/_col/preview'), 'POST', { schema: 'public', table: 'nopk_copy', name: 'c', type: 'text', null: '1', arr: '1' })
  assert.match(pre.text, /add column &#34;c&#34; text\[\]/)
  const addc = await hx(T('/col'), 'POST', { schema: 'public', table: 'nopk_copy', name: 'extra', type: 'int4', def: '7', null: '1', close: T('') })
  assert.equal(addc.status, 204)
  assert.equal(count("select count(*) from information_schema.columns where table_name = 'nopk_copy' and column_name = 'extra'"), 1)
  // delete column needs the typed name
  const dc = await hx(T('/col-delete'), 'POST', { schema: 'public', table: 'nopk_copy', col: 'extra', confirm: 'wrong' })
  assert.equal(dc.status, 422)
  const dc2 = await hx(T('/col-delete'), 'POST', { schema: 'public', table: 'nopk_copy', col: 'extra', confirm: 'extra' })
  assert.equal(dc2.status, 204)
  // edit table: rename, comment, RLS, realtime
  const ed = await hx(T('/edit'), 'POST', { schema: 'public', table: 'nopk_copy', name: 'nopk_two', comment: 'copy', rls: '1', rt: '1', close: T('') })
  assert.equal(ed.status, 204)
  assert.equal(psql(proj.ref, "select relrowsecurity from pg_class where relname = 'nopk_two'").trim(), 't')
  assert.equal(count("select count(*) from pg_publication_tables where pubname = 'supabase_realtime' and tablename = 'nopk_two'"), 1)
  const rt = await hx(T('/realtime'), 'POST', { schema: 'public', table: 'nopk_two', on: '0' })
  assert.equal(rt.status, 204)
  assert.equal(count("select count(*) from pg_publication_tables where pubname = 'supabase_realtime' and tablename = 'nopk_two'"), 0)
  // drop needs the typed name
  const d1 = await hx(T('/drop'), 'POST', { schema: 'public', table: 'nopk_two', kind: 'table', confirm: 'x' })
  assert.equal(d1.status, 422)
  const dlg = await hx(T('/_drop?schema=public&table=nopk_two&kind=table'))
  assert.match(dlg.text, /<dialog/)
  const d2 = await hx(T('/drop'), 'POST', { schema: 'public', table: 'nopk_two', kind: 'table', confirm: 'nopk_two' })
  assert.equal(d2.status, 204)
  assert.equal(count("select count(*) from pg_class where relname = 'nopk_two'"), 0)
})

test('a column edit with several statements is one transaction', async () => {
  psql(proj.ref, `create table public.atom(id int primary key, b text); insert into public.atom values (1, '5'), (2, null);`)
  // Type change and rename work, but set not null fails on row 2: nothing of it may stay.
  const form = { schema: 'public', table: 'atom', name: 'bb', type: 'int4', def: '', uq: '',
    orig_name: 'b', orig_type: 'text', orig_def: '', orig_null: '1', orig_uq: '0', close: T('') }
  const bad = await hx(T('/col'), 'POST', form)
  assert.equal(bad.status, 422)
  assert.match(bad.text, /contains null values/)
  const col = () => psql(proj.ref, "select column_name || ':' || data_type from information_schema.columns where table_name = 'atom' and column_name <> 'id'").trim()
  assert.equal(col(), 'b:text', 'the type change and rename were rolled back')
  // The same form works again once the data allows it.
  psql(proj.ref, `update public.atom set b = '7' where id = 2`)
  const ok = await hx(T('/col'), 'POST', form)
  assert.equal(ok.status, 204, ok.text.slice(0, 300))
  assert.equal(col(), 'bb:integer')
})

test('writes need a session and the CSRF token', async () => {
  const anonymous = await fetch(srv.origin + T('/row'), { method: 'POST', redirect: 'manual', headers: { origin: srv.origin, 'content-type': 'application/x-www-form-urlencoded' }, body: 'schema=public&table=items' })
  assert.equal(anonymous.status, 303)
  const noCsrf = await html(T('/drop'), { method: 'POST', headers: { origin: srv.origin, 'content-type': 'application/x-www-form-urlencoded', 'hx-request': 'true' }, body: 'schema=public&table=items&kind=table&confirm=items' })
  assert.equal(noCsrf.status, 403)
  assert.equal(count("select count(*) from pg_class where relname = 'items'"), 1)
  const exp = await fetch(srv.origin + T('/export?schema=public&table=items&format=csv'), { redirect: 'manual' })
  assert.equal(exp.status, 303)
})

test('Role authenticated runs as the chosen user (auth.uid() in policies)', async () => {
  const made = await hx(`/projects/${proj.ref}/auth/users`, 'POST', { email: 'ada@example.test', password: 'Passw0rd!x' })
  assert.equal(made.status, 204)
  const uid = psql(proj.ref, "select id from auth.users where email = 'ada@example.test'").trim()
  assert.match(uid, /^[0-9a-f-]{36}$/)
  psql(proj.ref, `
    create table public.owned(id int primary key, owner uuid, title text);
    insert into public.owned values (1, '${uid}', 'mine'), (2, gen_random_uuid(), 'theirs'), (3, null, 'nobody');
    alter table public.owned enable row level security;
    create policy mine on public.owned for select to authenticated using (owner = auth.uid());
    grant select, update on public.owned to authenticated;
    create policy mine_upd on public.owned for update to authenticated using (owner = auth.uid());
  `)
  const own = await view(`?table=owned&role=authenticated&uid=${uid}`)
  assert.match(own.text, /1 record/)
  assert.match(own.text, />mine</)
  assert.doesNotMatch(own.text, />theirs</)
  assert.match(own.text, /ada@example\.test/)
  const nobody = await view('?table=owned&role=authenticated')
  assert.match(nobody.text, /No rows|0 records/)
  const found = await hx(T('/_users?uq=ada'), 'GET')
  assert.match(found.text, /ada@example\.test/)
  assert.match(found.text, /role=authenticated/)
  // an update on a row the user cannot see fails; on the own row it is allowed and rolled back
  const f = { schema: 'public', table: 'owned', role: 'authenticated', uid, op: 'update', n: '3', c0: 'id', c1: 'owner', c2: 'title', m0: 'value', m1: 'value', m2: 'value', v0: '2', v1: '', v2: 'hacked', o0: '2', o1: '', o2: 'theirs' }
  const bad = await hx(T('/row'), 'POST', { ...f, key: key({ id: '2' }) })
  assert.equal(bad.status, 422)
  assert.match(bad.text, /No row was updated/)
  const good = await hx(T('/row'), 'POST', { ...f, key: key({ id: '1' }), v0: '1', o0: '1', v2: 'renamed', o2: 'mine' })
  assert.equal(good.status, 200)
  assert.match(good.text, /Nothing was saved/)
  assert.equal(psql(proj.ref, 'select title from public.owned where id = 1').trim(), 'mine')
  // a malformed user id is refused
  const badUid = await view('?table=owned&role=authenticated&uid=1%27%3Bdrop%20table')
  assert.match(badUid.text, /user id must be a UUID|class="banner error"/)
})

test('a big table shows the planner estimate and counts exactly on request', async () => {
  psql(proj.ref, 'create table public.big as select g as id, md5(g::text) as h from generate_series(1, 30000) g; alter table public.big add primary key (id); analyze public.big;')
  const est = await view('?table=big')
  assert.match(est.text, /~30,000 records/)
  assert.match(est.text, /count exactly/)
  const exact = await view('?table=big&exact=1')
  assert.match(exact.text, /30,000 records/)
  assert.doesNotMatch(exact.text, /~30,000/)
  const last = await view('?table=big&page=300')
  assert.match(last.text, /<td data-col="id">29901<\/td>/)
  const filtered = await view('?table=big&f=id.lt.250')
  assert.match(filtered.text, /249 records/)
})
