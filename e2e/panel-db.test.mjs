// Database screens of the panel: lists, schema visualizer, functions, triggers, types, indexes,
// publications, roles, settings, backups, extensions. Every write goes through the panel
// (CSRF token, same origin) and is checked with psql afterwards.
import { test, before, after } from 'node:test'
import assert from 'node:assert/strict'
import { startServer, createProject, deleteProject, psql } from './helpers/server.mjs'
import { panelSession, until } from './helpers/panel.mjs'
import path from 'node:path'
import { DATA_DIR } from './helpers/env.mjs'

let srv, proj, s, base

before(async () => {
  srv = await startServer()
  proj = await createProject(srv, 'dbscreens')
  s = await panelSession(srv)
  base = `/projects/${proj.ref}/database`
  psql(proj.ref, `
    create table public.authors(id bigint generated always as identity primary key, name text not null);
    create table public.posts(id bigint generated always as identity primary key, author_id bigint references public.authors(id), title text, body text);
    create table public.loose(id int, note text);
    comment on table public.posts is 'Blog posts';
    create function public.touch() returns trigger language plpgsql as $$ begin new.title = lower(new.title); return new; end $$;
    create function public.hello(n int) returns text language sql as $$ select 'hello ' || n $$;
    insert into public.authors(name) select 'a' || g from generate_series(1, 5) g;`)
})

after(async () => {
  if (proj) await deleteProject(srv, proj.ref)
  if (srv) await srv.stop()
})

const hxRedirect = (r) => r.headers.get('hx-redirect')

test('every Database screen opens inside the shell', async () => {
  const pages = ['schemas', 'tables', 'functions', 'triggers', 'triggers?tab=event', 'types', 'indexes', 'publications', 'roles', 'settings',
    'backups', 'backups?tab=restore', 'migrations', 'import', 'extensions', 'cron']
  for (const p of pages) {
    const r = await s.html(`${base}/${p}`)
    assert.equal(r.status, 200, p)
    assert.match(r.text, /<main id="main"/, p)
    assert.match(r.text, /Schema Visualizer/, p) // the Database sidebar is there
  }
})

test('the Database screens need a session and a CSRF token', async () => {
  const anon = await fetch(srv.origin + `${base}/tables`, { redirect: 'manual' })
  assert.equal(anon.status, 303)
  const noToken = await s.html(`${base}/types`, { method: 'POST', headers: { origin: srv.origin, cookie: s.cookie }, body: 'name=x' })
  assert.equal(noToken.status, 403)
})

test('tables: columns, estimated rows, size, RLS and realtime; column view', async () => {
  psql(proj.ref, 'analyze public.authors;')
  const r = await s.html(`${base}/tables?schema=public`)
  assert.match(r.text, /authors/)
  assert.match(r.text, /Blog posts/)
  assert.match(r.text, /RLS off/)
  assert.match(r.text, /Rows \(estimated\)/)
  const filtered = await s.region(`${base}/tables?schema=public&q=loose`, 'db-list')
  assert.match(filtered.text, /loose/)
  assert.doesNotMatch(filtered.text, />authors</)
  const cols = await s.html(`${base}/tables?schema=public&table=posts`)
  assert.match(cols.text, /author_id/)
  assert.match(cols.text, /FK public\.authors\(id\)/)
  assert.match(cols.text, /primary/)
  const missing = await s.html(`${base}/tables?schema=public&table=nope`)
  assert.equal(missing.status, 404)
})

test('realtime switch on the tables list changes the publication', async () => {
  const on = await s.hx(`${base}/tables/realtime`, 'POST', { schema: 'public', table: 'loose', on: '1' })
  assert.equal(on.status, 200)
  assert.match(on.text, /Enabled/)
  assert.equal(psql(proj.ref, `select count(*) from pg_publication_tables where pubname='supabase_realtime' and tablename='loose'`).trim(), '1')
  const off = await s.hx(`${base}/tables/realtime`, 'POST', { schema: 'public', table: 'loose', on: '0' })
  assert.match(off.text, /Disabled/)
  assert.equal(psql(proj.ref, `select count(*) from pg_publication_tables where pubname='supabase_realtime' and tablename='loose'`).trim(), '0')
})

test('schema visualizer draws every table and the foreign key arrow as SVG', async () => {
  const r = await s.html(`${base}/schemas?schema=public`)
  assert.match(r.text, /<svg class="gv-svg"/)
  for (const t of ['authors', 'posts', 'loose']) assert.match(r.text, new RegExp(`<text class="gv-title"[^>]*>${t}`))
  assert.match(r.text, /<path class="gv-edge"/)
  assert.match(r.text, /posts_author_id_fkey: author_id references public\.authors \(id\)/)
  assert.match(r.text, /erDiagram/) // Mermaid copy
  assert.match(r.text, /Auto layout/)
  const other = await s.html(`${base}/schemas?schema=auth`)
  assert.equal(other.status, 200)
})

test('functions: list, edit definition as SQL, duplicate, delete with typed name', async () => {
  const list = await s.html(`${base}/functions`)
  assert.match(list.text, />hello</)
  assert.match(list.text, /touch/)
  const oid = psql(proj.ref, `select oid from pg_proc where proname='hello'`).trim()
  const sheet = await s.sheet(`${base}/functions?schema=public&edit=${oid}`)
  assert.match(sheet.text, /CREATE OR REPLACE FUNCTION public\.hello/)
  assert.match(sheet.text, /Save function/)
  const dup = await s.sheet(`${base}/functions?schema=public&new=1&from=${oid}`)
  assert.match(dup.text, /Create a function/)
  // save: change the body
  const sql = `create or replace function public.hello(n int) returns text language sql as $$ select 'hi ' || n $$;`
  const bad = await s.hx(`${base}/functions`, 'POST', { sql: 'drop table public.loose', schema: 'public' })
  assert.equal(bad.status, 422)
  assert.match(bad.text, /must start with CREATE OR REPLACE FUNCTION/)
  const ok = await s.hx(`${base}/functions`, 'POST', { sql, oid, schema: 'public' })
  assert.equal(ok.status, 204)
  assert.match(hxRedirect(ok), /database\/functions/)
  assert.equal(psql(proj.ref, `select public.hello(1)`).trim(), 'hi 1')
  // delete: wrong confirmation, then right
  const dlg = await s.hx(`${base}/functions/_delete?oid=${oid}`)
  assert.match(dlg.text, /Type <code>hello<\/code> to confirm/)
  const wrong = await s.hx(`${base}/functions/delete`, 'POST', { oid, schema: 'public', confirm: 'nope' })
  assert.equal(wrong.status, 422)
  assert.equal(psql(proj.ref, `select count(*) from pg_proc where proname='hello'`).trim(), '1')
  const del = await s.hx(`${base}/functions/delete`, 'POST', { oid, schema: 'public', confirm: 'hello' })
  assert.equal(del.status, 204)
  assert.equal(psql(proj.ref, `select count(*) from pg_proc where proname='hello'`).trim(), '0')
})

test('triggers: create from the panel, switch off, edit, delete; event triggers listed', async () => {
  const sheet = await s.sheet(`${base}/triggers?schema=public&new=1`)
  assert.match(sheet.text, /Create a trigger/)
  assert.match(sheet.text, /public\.touch/) // only trigger functions are offered
  const none = await s.hxPairs(`${base}/triggers`, [['schema', 'public'], ['name', 't1'], ['table', 'posts'], ['timing', 'BEFORE'], ['orientation', 'ROW'], ['function', 'public.touch']])
  assert.equal(none.status, 422)
  assert.match(none.text, /Pick at least one event/)
  const mk = await s.hxPairs(`${base}/triggers`, [['schema', 'public'], ['name', 'posts_touch'], ['table', 'posts'], ['timing', 'BEFORE'], ['orientation', 'ROW'],
    ['function', 'public.touch'], ['events', 'INSERT'], ['events', 'UPDATE']])
  assert.equal(mk.status, 204, mk.text)
  assert.equal(psql(proj.ref, `select tgenabled from pg_trigger where tgname='posts_touch'`).trim(), 'O')
  psql(proj.ref, `insert into public.posts(title) values ('SHOUT')`)
  assert.equal(psql(proj.ref, `select title from public.posts where title ilike 'shout'`).trim(), 'shout')
  const list = await s.html(`${base}/triggers?schema=public`)
  assert.match(list.text, /posts_touch/)
  assert.match(list.text, /BEFORE INSERT/)
  assert.match(list.text, /BEFORE UPDATE/)
  const off = await s.hx(`${base}/triggers/enable`, 'POST', { schema: 'public', table: 'posts', name: 'posts_touch', on: '0' })
  assert.equal(off.status, 200)
  assert.equal(psql(proj.ref, `select tgenabled from pg_trigger where tgname='posts_touch'`).trim(), 'D')
  const edit = await s.sheet(`${base}/triggers?schema=public&edit=${encodeURIComponent('posts_touch@posts')}`)
  assert.match(edit.text, /Edit trigger/)
  // edit: make it AFTER INSERT only
  const sv = await s.hxPairs(`${base}/triggers`, [['schema', 'public'], ['old', 'posts_touch'], ['name', 'posts_touch'], ['table', 'posts'], ['timing', 'AFTER'], ['orientation', 'ROW'],
    ['function', 'public.touch'], ['events', 'INSERT']])
  assert.equal(sv.status, 204, sv.text)
  assert.equal(psql(proj.ref, `select count(*) from pg_trigger where tgname='posts_touch' and tgtype & 2 = 0`).trim(), '1') // AFTER
  const ev = await s.html(`${base}/triggers?tab=event`)
  assert.match(ev.text, /Event \(/)
  const del = await s.hx(`${base}/triggers/delete`, 'POST', { schema: 'public', table: 'posts', name: 'posts_touch', confirm: 'posts_touch' })
  assert.equal(del.status, 204)
  assert.equal(psql(proj.ref, `select count(*) from pg_trigger where tgname='posts_touch'`).trim(), '0')
})

test('enumerated types: create, list, values escaped', async () => {
  const empty = await s.html(`${base}/types?schema=public`)
  assert.match(empty.text, /No enumerated types created yet/)
  const bad = await s.hx(`${base}/types`, 'POST', { schema: 'public', name: 'mood', values: '' })
  assert.equal(bad.status, 422)
  const ok = await s.hx(`${base}/types`, 'POST', { schema: 'public', name: 'mood', description: 'How it feels', values: 'sad\nok\n<img src=x onerror=alert(1)>' })
  assert.equal(ok.status, 204, ok.text)
  assert.equal(psql(proj.ref, `select string_agg(enumlabel, ',' order by enumsortorder) from pg_enum e join pg_type t on t.oid=e.enumtypid where typname='mood'`).trim(), 'sad,ok,<img src=x onerror=alert(1)>')
  const list = await s.html(`${base}/types?schema=public`)
  assert.match(list.text, /mood/)
  assert.doesNotMatch(list.text, /<img src=x/)
  assert.match(list.text, /&lt;img src=x onerror=alert\(1\)&gt;/)
})

test('indexes: list, view definition, create, drop', async () => {
  const list = await s.html(`${base}/indexes?schema=public`)
  assert.match(list.text, /authors_pkey/)
  assert.match(list.text, /View definition/)
  const view = await s.sheet(`${base}/indexes?schema=public&edit=authors_pkey`)
  assert.match(view.text, /CREATE UNIQUE INDEX authors_pkey ON public\.authors USING btree \(id\)/)
  const form = await s.sheet(`${base}/indexes?schema=public&new=1&table=posts`)
  assert.match(form.text, /author_id/)
  const nocols = await s.hx(`${base}/indexes`, 'POST', { schema: 'public', table: 'posts', method: 'btree' })
  assert.equal(nocols.status, 422)
  const ok = await s.hxPairs(`${base}/indexes`, [['schema', 'public'], ['table', 'posts'], ['method', 'btree'], ['columns', 'author_id'], ['name', 'posts_author_idx']])
  assert.equal(ok.status, 204, ok.text)
  assert.match(psql(proj.ref, `select indexdef from pg_indexes where indexname='posts_author_idx'`), /btree \(author_id\)/)
  const dlg = await s.hx(`${base}/indexes/_delete?schema=public&name=posts_author_idx`)
  assert.match(dlg.text, /Delete index posts_author_idx/)
  const del = await s.hx(`${base}/indexes/delete`, 'POST', { schema: 'public', name: 'posts_author_idx', confirm: 'posts_author_idx' })
  assert.equal(del.status, 204)
  assert.equal(psql(proj.ref, `select count(*) from pg_indexes where indexname='posts_author_idx'`).trim(), '0')
})

test('publications: flags and per-table switches', async () => {
  const list = await s.html(`${base}/publications`)
  assert.match(list.text, /supabase_realtime/)
  const detail = await s.html(`${base}/publications?name=supabase_realtime&schema=public`)
  assert.match(detail.text, /Tables in supabase_realtime/)
  const add = await s.hx(`${base}/publications/table`, 'POST', { name: 'supabase_realtime', schema: 'public', table: 'authors', on: '1' })
  assert.match(add.text, /Published/)
  assert.equal(psql(proj.ref, `select count(*) from pg_publication_tables where tablename='authors'`).trim(), '1')
  const flag = await s.hx(`${base}/publications/flag`, 'POST', { name: 'supabase_realtime', flag: 'truncate', on: '0' })
  assert.equal(flag.status, 200)
  assert.equal(psql(proj.ref, `select pubtruncate from pg_publication where pubname='supabase_realtime'`).trim(), 'f')
  await s.hx(`${base}/publications/flag`, 'POST', { name: 'supabase_realtime', flag: 'truncate', on: '1' })
  await s.hx(`${base}/publications/table`, 'POST', { name: 'supabase_realtime', schema: 'public', table: 'authors', on: '0' })
})

test('roles list and settings show no secret', async () => {
  const roles = await s.html(`${base}/roles`)
  assert.match(roles.text, /anon/)
  assert.match(roles.text, /authenticated/)
  assert.match(roles.text, /Active connections/)
  const active = await s.html(`${base}/roles?show=active`)
  assert.equal(active.status, 200)
  const set = await s.html(`${base}/settings`)
  assert.match(set.text, /\[YOUR-PASSWORD\]/)
  assert.match(set.text, /max_connections/)
  const pw = (await import('node:fs')).readFileSync(path.join(DATA_DIR, '.db_password'), 'utf8').trim()
  assert.doesNotMatch(set.text, new RegExp(pw.replace(/[.*+?^${}()|[\]\\]/g, '\\$&')))
})

test('extensions: used-by column, shim note, enable and disable', async () => {
  const r = await s.html(`${base}/extensions`)
  assert.match(r.text, /pg_cron and pg_net are provided by kilerstack/)
  assert.match(r.text, /Used by/)
  const on = await s.hx(`${base}/extensions/pg_trgm/enable`, 'POST')
  assert.equal(on.status, 200)
  assert.equal(psql(proj.ref, `select count(*) from pg_extension where extname='pg_trgm'`).trim(), '1')
  const dlg = await s.hx(`${base}/extensions/pg_trgm/_disable`)
  assert.match(dlg.text, /Disable extension pg_trgm/)
  const off = await s.hx(`${base}/extensions/pg_trgm/disable`, 'POST', { confirm: 'pg_trgm', count: '0' })
  assert.ok([200, 204].includes(off.status), String(off.status))
  assert.equal(psql(proj.ref, `select count(*) from pg_extension where extname='pg_trgm'`).trim(), '0')
})

test('backups: back up now, list, download, restore asks for a name', async () => {
  const empty = await s.html(`${base}/backups`)
  assert.match(empty.text, /Scheduled backups/)
  const start = await s.hx(`${base}/backups`, 'POST')
  assert.equal(start.status, 200)
  const row = await until(async () => {
    const r = await s.region(`${base}/backups/_list`, 'backup-list')
    return /\/download"/.test(r.text) ? r.text : null
  }, { timeout: 120000, what: 'the backup' })
  const id = row.match(/backups\/(\d+)\/download/)[1]
  const dl = await fetch(srv.origin + `${base}/backups/${id}/download`, { headers: { cookie: s.cookie } })
  assert.equal(dl.status, 200)
  const buf = Buffer.from(await dl.arrayBuffer())
  assert.ok(buf.length > 1000, 'backup file has content')
  assert.match(dl.headers.get('content-disposition') || '', /attachment/)
  const dlg = await s.hx(`${base}/backups/${id}/_restore`)
  assert.match(dlg.text, /Restore to new project/)
  assert.match(dlg.text, /NEW project/)
  const noName = await s.hx(`${base}/backups/${id}/restore`, 'POST', { name: '' })
  assert.equal(noName.status, 422)
  const restoreTab = await s.html(`${base}/backups?tab=restore`)
  assert.match(restoreTab.text, /Restoring creates a NEW project/)
})

test('cron screen still opens and offers a new job', async () => {
  const r = await s.html(`${base}/cron`)
  assert.match(r.text, /Cron Jobs/)
  assert.match(r.text, /New job \(SQL\)/)
})
