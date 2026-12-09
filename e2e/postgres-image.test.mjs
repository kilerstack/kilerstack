// Postgres image acceptance test. It runs in both modes (default Supabase image and
// KILERSTACK_POSTGRES_IMAGE=<kilerstack image>) and checks what kilerstack relies on:
// the roles, schemas and settings that the Supabase image creates at init, the
// extensions projects use, and that the image switch took effect.
import { test, before, after } from 'node:test'
import assert from 'node:assert/strict'
import { execFileSync } from 'node:child_process'
import { startServer, createProject, deleteProject, psql } from './helpers/server.mjs'
import { DB_CONTAINER } from './helpers/env.mjs'

const stamp = Date.now()
const DEFAULT_IMAGE = 'ghcr.io/supabase/postgres:17.12.0.006'
const wantImage = process.env.KILERSTACK_POSTGRES_IMAGE || DEFAULT_IMAGE
const ownImage = wantImage !== DEFAULT_IMAGE

let srv, proj
const sql = (q) => psql(proj.ref, q).trim()
const rows = (q) => sql(q).split('\n').filter(Boolean)

before(async () => {
  srv = await startServer()
  proj = await createProject(srv, `e2e-pgimg-${stamp}`)
})

after(async () => {
  if (proj) await deleteProject(srv, proj.ref).catch(() => {})
  if (srv) await srv.stop()
})

test('image: the container runs the configured image and the panel API reports its tag', async () => {
  const image = execFileSync('docker', ['inspect', DB_CONTAINER, '--format', '{{.Config.Image}}'], { encoding: 'utf8' }).trim()
  assert.equal(image, wantImage)
  const info = await srv.admin.request('GET', '/info')
  assert.equal(info.status, 200)
  assert.equal(info.json.images.postgres, wantImage.slice(wantImage.lastIndexOf('/') + 1))
  const ver = sql('select version()')
  if (ownImage) assert.match(ver, /Debian/, 'the kilerstack image is Debian based')
  assert.match(ver, /PostgreSQL 17\./)
})

test('base layer: roles and their attributes', () => {
  const got = Object.fromEntries(rows(`select rolname || '|' || rolsuper || '|' || rolcreaterole || '|' || rolcanlogin || '|' || rolbypassrls
    from pg_roles where rolname in ('supabase_admin','postgres','anon','authenticated','service_role','authenticator',
      'supabase_auth_admin','supabase_storage_admin','supabase_realtime_admin','dashboard_user')`)
    .map((l) => { const [n, ...r] = l.split('|'); return [n, r.join('|')] }))
  //                         super  createrole login bypassrls
  assert.deepEqual(got, {
    supabase_admin: 't|t|t|t',
    postgres: 'f|t|t|t', // demoted, as in the Supabase image
    anon: 'f|f|f|f',
    authenticated: 'f|f|f|f',
    service_role: 'f|f|f|t',
    authenticator: 'f|f|t|f',
    supabase_auth_admin: 'f|t|t|f',
    supabase_storage_admin: 'f|t|t|f',
    supabase_realtime_admin: 'f|f|f|f',
    dashboard_user: 'f|t|f|f',
  })
  // authenticator may become each API role, and postgres may too (the panel's role switch).
  const members = rows(`select r.rolname || '>' || m.rolname from pg_auth_members a
    join pg_roles r on r.oid = a.member join pg_roles m on m.oid = a.roleid
    where r.rolname in ('authenticator','postgres') and m.rolname in ('anon','authenticated','service_role') order by 1`)
  assert.deepEqual(members, ['authenticator>anon', 'authenticator>authenticated', 'authenticator>service_role',
    'postgres>anon', 'postgres>authenticated', 'postgres>service_role'])
})

test('base layer: statement timeouts, search paths and safeupdate', () => {
  const cfg = Object.fromEntries(rows(`select rolname || '|' || array_to_string(rolconfig, ';') from pg_roles
    where rolname in ('anon','authenticated','authenticator','supabase_auth_admin','supabase_storage_admin','postgres')`)
    .map((l) => l.split('|')))
  assert.match(cfg.anon, /statement_timeout=3s/)
  assert.match(cfg.authenticated, /statement_timeout=8s/)
  assert.match(cfg.authenticator, /statement_timeout=8s/)
  assert.match(cfg.authenticator, /lock_timeout=8s/)
  assert.match(cfg.authenticator, /safeupdate/, 'PostgREST refuses UPDATE and DELETE without WHERE')
  assert.match(cfg.supabase_auth_admin, /search_path=auth/)
  assert.match(cfg.supabase_storage_admin, /search_path=storage/)
  assert.match(cfg.postgres, /search_path=.*extensions/)
})

test('base layer: schemas, extensions, publication, event triggers in a project database', () => {
  const schemas = rows(`select nspname from pg_namespace where nspname in ('auth','storage','extensions','realtime','graphql_public') order by 1`)
  assert.deepEqual(schemas, ['auth', 'extensions', 'graphql_public', 'realtime', 'storage'])
  const exts = rows(`select e.extname || '@' || n.nspname from pg_extension e join pg_namespace n on n.oid = e.extnamespace
    where e.extname in ('pgcrypto','uuid-ossp','pg_stat_statements') order by 1`)
  assert.deepEqual(exts, ['pg_stat_statements@extensions', 'pgcrypto@extensions', 'uuid-ossp@extensions'])
  assert.equal(sql(`select count(*) from pg_publication where pubname = 'supabase_realtime'`), '1')
  assert.deepEqual(rows(`select evtname from pg_event_trigger where evtname in ('pgrst_ddl_watch','pgrst_drop_watch') order by 1`),
    ['pgrst_ddl_watch', 'pgrst_drop_watch'])
  // The GoTrue helpers exist and are owned by the auth admin.
  assert.equal(sql(`select string_agg(proname || ':' || pg_get_userbyid(proowner), ',' order by proname) from pg_proc
    where pronamespace = 'auth'::regnamespace and proname in ('uid','role','email')`),
    'email:supabase_auth_admin,role:supabase_auth_admin,uid:supabase_auth_admin')
})

test('base layer: server settings that Realtime and GoTrue need', () => {
  assert.equal(sql('show wal_level'), 'logical')
  assert.ok(Number(sql('show max_replication_slots')) >= 32)
  assert.equal(sql('show password_encryption'), 'scram-sha-256')
  assert.match(sql('show shared_preload_libraries'), /pg_stat_statements/)
})

test('base layer: grants reach the API roles for tables made by supabase_admin and by postgres', () => {
  sql(`create table public.img_admin (id int primary key);
    set role postgres; create table public.img_pg (id int primary key); reset role;`)
  for (const t of ['img_admin', 'img_pg']) {
    for (const role of ['anon', 'authenticated', 'service_role', 'postgres']) {
      assert.equal(sql(`select has_table_privilege('${role}', 'public.${t}', 'select, insert, update, delete')`), 't', `${role} on ${t}`)
    }
  }
  sql('drop table public.img_admin, public.img_pg')
})

test('extensions: pgvector, pg_trgm, pgjwt, PostGIS install in the extensions schema and work', () => {
  sql(`create extension if not exists vector with schema extensions;
    create extension if not exists pg_trgm with schema extensions;
    create extension if not exists pgjwt with schema extensions;
    create extension if not exists postgis with schema extensions;`)
  assert.equal(sql(`select '[1,0,0]'::extensions.vector <=> '[0,1,0]'::extensions.vector`), '1')
  assert.equal(sql(`select round(extensions.similarity('kilerstack', 'kilerstack')::numeric, 1)`), '1.0')
  assert.equal(sql(`select (extensions.verify(extensions.sign('{"sub":"x"}', 'k'), 'k')).valid`), 't')
  assert.equal(sql(`select extensions.st_astext(extensions.st_makepoint(1, 2))`), 'POINT(1 2)')
})

test('extensions: the list of available extensions has what projects ask for', () => {
  const have = new Set(rows('select name from pg_available_extensions'))
  const must = ['vector', 'postgis', 'pgjwt', 'pg_trgm', 'pgcrypto', 'uuid-ossp', 'pg_stat_statements', 'pg_graphql',
    'hstore', 'ltree', 'citext', 'unaccent', 'pgaudit', 'pg_repack', 'http', 'btree_gin', 'btree_gist', 'plpgsql_check']
  for (const n of must) assert.ok(have.has(n), `${n} is available`)
  // pg_cron and pg_net are provided by kilerstack, not by the image.
  assert.equal(sql(`select count(*) from pg_namespace where nspname in ('cron','net')`), '2')
})

test('pg_graphql: off until created, then answers a query (own image only; Supabase 17.12 ships it off too)', () => {
  assert.match(sql(`select graphql_public.graphql(query := '{ __typename }')::text`), /pg_graphql extension is not enabled/)
  sql('create extension if not exists pg_graphql')
  try {
    assert.match(sql(`select graphql_public.graphql(query := '{ __typename }')::text`), /"__typename": "Query"/)
  } finally {
    sql('drop extension if exists pg_graphql')
  }
  assert.match(sql(`select graphql_public.graphql(query := '{ __typename }')::text`), /pg_graphql extension is not enabled/)
})
