// Ops acceptance test: kilerstack db push, db import, backup run|list|restore.
//
// The CLI runs as a real client of the server (KILERSTACK_URL + KILERSTACK_TOKEN).
// db import is tested against a fake "cloud": a second supabase/postgres
// container with its own GoTrue, on the instance network. Test data comes
// from sibling projects (recallly, orbit, sayitup); they are read only.
import { test, before, after } from 'node:test'
import assert from 'node:assert/strict'
import { spawnSync, execFileSync } from 'node:child_process'
import fs from 'node:fs'
import os from 'node:os'
import path from 'node:path'
import { createClient } from '@supabase/supabase-js'
import { startServer, createProject, deleteProject, psql } from './helpers/server.mjs'
import { BIN, DATA_DIR, INSTANCE, FIRST_PORT, ORIGIN, DB_CONTAINER, PREFIX, META_DB } from './helpers/env.mjs'

const GROWLY = process.env.APPS_DIR || '/nonexistent'
const RECALLLY = path.join(GROWLY, 'recallly/supabase/migrations')
const ORBIT = path.join(GROWLY, 'orbit/supabase/migrations')
const SAYITUP = path.join(GROWLY, 'sayitup/Migrations')
const have = (p) => fs.existsSync(p)

// Fake cloud (Supabase cloud stand-in).
const POSTGRES_IMAGE = 'ghcr.io/supabase/postgres:17.12.0.006'
const GOTRUE_IMAGE = 'ghcr.io/supabase/gotrue:v2.199.0'
const NET = `${PREFIX}-${INSTANCE}-net`
const CLOUD_DB = `${PREFIX}-${INSTANCE}-cloud-db`
const CLOUD_AUTH = `${PREFIX}-${INSTANCE}-cloud-auth`
const CLOUD_AUTH_PORT = FIRST_PORT + 901
const CLOUD_PW = 'cloudpw'
const CLOUD_SECRET = 'cloud-jwt-secret-cloud-jwt-secret-1234'
const CLOUD_URL = `postgres://supabase_admin:${CLOUD_PW}@${CLOUD_DB}:5432/postgres`

const sleep = (ms) => new Promise((r) => setTimeout(r, ms))

let srv
let token
const refs = []

before(async () => {
  srv = await startServer()
  const mk = await srv.admin.request('POST', '/tokens', { name: 'e2e-ops' })
  assert.equal(mk.status, 201)
  token = mk.json.token
})

after(async () => {
  if (srv) {
    // Remove the backups this test made (backups outlive their project on purpose).
    const l = cli(['backup', 'list', '--json'])
    try {
      for (const b of JSON.parse(l.stdout).backups) {
        if (refs.includes(b.ref)) cli(['backup', 'delete', String(b.id)])
      }
    } catch { /* no list */ }
    for (const ref of refs) {
      await deleteProject(srv, ref).catch(() => {})
      fs.rmSync(path.join(DATA_DIR, 'storage', ref), { recursive: true, force: true })
    }
    await srv.stop()
  }
  for (const c of [CLOUD_AUTH, CLOUD_DB]) {
    spawnSync('docker', ['rm', '-f', '-v', c], { stdio: 'ignore' })
  }
})

/** Run the kilerstack CLI against the test server. */
function cli(args, env = {}) {
  const r = spawnSync(BIN, args, {
    env: { ...process.env, KILERSTACK_URL: ORIGIN, KILERSTACK_TOKEN: token, ...env },
    encoding: 'utf8',
    timeout: 20 * 60 * 1000,
    maxBuffer: 64 * 1024 * 1024,
  })
  return { status: r.status, stdout: r.stdout, stderr: r.stderr, all: `${r.stdout}\n${r.stderr}` }
}

async function newProject(name, extra) {
  const p = await createProject(srv, name, extra)
  refs.push(p.ref)
  return p
}

const count = (ref, sql) => Number(psql(ref, sql).trim())
const tmpDir = () => fs.mkdtempSync(path.join(os.tmpdir(), 'gb-ops-'))

/** Until the storage package is merged, create the storage tables orbit needs. */
function ensureStorageStub(ref) {
  if (psql(ref, `select to_regclass('storage.buckets') is not null`).trim() === 't') return
  psql(ref, `
create table storage.buckets (id text primary key, name text not null, owner uuid, public boolean default false,
  file_size_limit bigint, allowed_mime_types text[], created_at timestamptz default now(), updated_at timestamptz default now());
create table storage.objects (id uuid primary key default gen_random_uuid(), bucket_id text references storage.buckets(id),
  name text, owner uuid, metadata jsonb, created_at timestamptz default now(), updated_at timestamptz default now());
alter table storage.objects enable row level security;
create function storage.foldername(name text) returns text[] language sql immutable as $$ select string_to_array(name, '/') $$;
alter table storage.buckets owner to postgres;
alter table storage.objects owner to postgres;`)
}

// ---------------------------------------------------------------- db push

test('db push: recallly migrations apply, then a second push is a no-op', { skip: !have(RECALLLY) }, async () => {
  const p = await newProject('ops-recallly')
  const files = fs.readdirSync(RECALLLY).filter((f) => f.endsWith('.sql'))

  const r1 = cli(['db', 'push', p.ref, RECALLLY])
  assert.equal(r1.status, 0, r1.all)
  assert.match(r1.stdout, new RegExp(`${files.length} applied, 0 already applied, 0 failed`))
  assert.equal(count(p.ref, 'select count(*) from supabase_migrations.schema_migrations'), files.length)

  // Same record format as the Supabase CLI: version, name, statements[].
  const first = psql(p.ref, `select version || '|' || name || '|' || array_length(statements, 1) from supabase_migrations.schema_migrations order by version limit 1`).trim()
  assert.match(first, /^20260123000000\|drop_all\|\d+$/)

  const r2 = cli(['db', 'push', p.ref, RECALLLY])
  assert.equal(r2.status, 0, r2.all)
  assert.match(r2.stdout, new RegExp(`0 applied, ${files.length} already applied, 0 failed`))
  assert.equal(count(p.ref, 'select count(*) from supabase_migrations.schema_migrations'), files.length)

  // PostgREST got NOTIFY pgrst, 'reload schema': the new table is visible.
  const svc = createClient(p.url, p.serviceKey, { auth: { persistSession: false } })
  let err = null
  for (let i = 0; i < 20; i++) {
    ;({ error: err } = await svc.from('books').select('*', { count: 'exact', head: true }))
    if (!err) break
    await sleep(500)
  }
  assert.equal(err, null, 'books is visible through PostgREST')
})

test('db push: orbit migrations apply cleanly (storage schema stub until storage is merged)', { skip: !have(ORBIT) }, async () => {
  const p = await newProject('ops-orbit')
  ensureStorageStub(p.ref)
  const files = fs.readdirSync(ORBIT).filter((f) => f.endsWith('.sql'))
  const r = cli(['db', 'push', p.ref, ORBIT])
  assert.equal(r.status, 0, r.all)
  assert.match(r.stdout, new RegExp(`${files.length} applied, 0 already applied, 0 failed`))
  const again = cli(['db', 'push', p.ref, ORBIT])
  assert.match(again.stdout, new RegExp(`0 applied, ${files.length} already applied`))
  // orbit uses realtime on "messages": the migration adds it to the publication.
  assert.equal(count(p.ref, `select count(*) from pg_publication_tables where pubname = 'supabase_realtime' and tablename = 'messages'`), 1)
})

test('db push: sayitup layout (one file, or a file list) works and is idempotent', { skip: !have(SAYITUP) }, async () => {
  const complete = path.join(SAYITUP, 'complete_scheme_new.sql')
  const f006 = fs.readdirSync(SAYITUP).find((f) => /^006_.*\.sql$/.test(f))
  const f007 = fs.readdirSync(SAYITUP).find((f) => /^007_.*\.sql$/.test(f))
  assert.ok(f006 && f007)

  // File list, in the order given.
  const a = await newProject('ops-sayitup-list')
  const list = [complete, path.join(SAYITUP, f006), path.join(SAYITUP, f007)]
  const r1 = cli(['db', 'push', a.ref, ...list])
  assert.equal(r1.status, 0, r1.all)
  assert.match(r1.stdout, /3 applied, 0 already applied, 0 failed/)
  const r2 = cli(['db', 'push', a.ref, ...list])
  assert.match(r2.stdout, /0 applied, 3 already applied, 0 failed/)
  assert.equal(count(a.ref, `select count(*) from supabase_migrations.schema_migrations where version = 'complete_scheme_new'`), 1)
  // The signup trigger of 006 exists on auth.users.
  assert.equal(count(a.ref, `select count(*) from pg_trigger where tgname = 'on_auth_user_created' and not tgisinternal`), 1)

  // One file, then the directory: files that do not follow <version>_<name>.sql are ignored with a warning.
  const b = await newProject('ops-sayitup-single')
  const s1 = cli(['db', 'push', b.ref, complete])
  assert.equal(s1.status, 0, s1.all)
  assert.match(s1.stdout, /1 applied/)
  const s2 = cli(['db', 'push', b.ref, SAYITUP])
  assert.equal(s2.status, 0, s2.all)
  assert.match(s2.stdout, /2 applied, 0 already applied, 0 failed/)
  assert.match(s2.stderr, /ignored/)
})

test('db push: a failing file rolls back as a whole, earlier files stay, a fixed file applies later', async () => {
  const p = await newProject('ops-fail')
  const dir = tmpDir()
  fs.writeFileSync(path.join(dir, '20990101000000_ok.sql'), 'create table public.ok_t (i int);')
  fs.writeFileSync(path.join(dir, '20990101000001_bad.sql'), 'create table public.half_t (i int);\nselect * from public.does_not_exist;\n')
  const r = cli(['db', 'push', p.ref, dir])
  assert.notEqual(r.status, 0)
  assert.match(r.stdout, /1 applied, 0 already applied, 1 failed/)
  assert.match(r.stdout, /statement 2/)
  assert.match(r.stdout, /does_not_exist/)
  assert.equal(count(p.ref, `select count(*) from pg_class where relname = 'ok_t'`), 1)
  assert.equal(count(p.ref, `select count(*) from pg_class where relname = 'half_t'`), 0, 'the failed file left nothing behind')
  assert.equal(count(p.ref, 'select count(*) from supabase_migrations.schema_migrations'), 1)

  fs.writeFileSync(path.join(dir, '20990101000001_bad.sql'), 'create table public.half_t (i int);\n')
  const fixed = cli(['db', 'push', p.ref, dir])
  assert.equal(fixed.status, 0, fixed.all)
  assert.match(fixed.stdout, /1 applied, 1 already applied, 0 failed/)
})

test('db push --dry-run lists every failing statement and changes nothing', async () => {
  const p = await newProject('ops-dry')
  const dir = tmpDir()
  fs.writeFileSync(path.join(dir, '1_a.sql'), 'select * from nope_one;\ncreate table public.fine_t (i int);\nselect * from nope_two;\n')
  const r = cli(['db', 'push', p.ref, dir, '--dry-run'])
  assert.notEqual(r.status, 0)
  assert.match(r.stdout, /dry run/)
  assert.match(r.stdout, /statement 1/)
  assert.match(r.stdout, /statement 3/)
  assert.doesNotMatch(r.stdout, /statement 2/)
  assert.equal(count(p.ref, 'select count(*) from supabase_migrations.schema_migrations'), 0)
  assert.equal(count(p.ref, `select count(*) from pg_class where relname = 'fine_t'`), 0)

  fs.writeFileSync(path.join(dir, '1_a.sql'), 'create table public.fine_t (i int);\n')
  const ok = cli(['db', 'push', p.ref, dir, '--dry-run'])
  assert.equal(ok.status, 0, ok.all)
  assert.match(ok.stdout, /1 applied/)
  assert.equal(count(p.ref, `select count(*) from pg_class where relname = 'fine_t'`), 0, 'a dry run never keeps a table')
})

test('db push skips create extension pg_cron|pg_net and drops BEGIN/COMMIT', async () => {
  const p = await newProject('ops-skip')
  const f = path.join(tmpDir(), '001_ext.sql')
  fs.writeFileSync(f, [
    'create extension if not exists pg_cron;',
    'create extension if not exists "pg_net" with schema extensions;',
    'begin;',
    'create table public.skipme (i int);',
    'create function public.f() returns text language plpgsql as $$ begin return \'a;b\'; end; $$;',
    'commit;',
  ].join('\n'))
  const r = cli(['db', 'push', p.ref, f])
  assert.equal(r.status, 0, r.all)
  assert.match(r.stdout, /skipped/i)
  assert.equal(count(p.ref, `select count(*) from pg_extension where extname in ('pg_cron')`), 0)
  assert.equal(count(p.ref, `select count(*) from pg_class where relname = 'skipme'`), 1)
  assert.equal(psql(p.ref, 'select public.f()').trim(), 'a;b')
})

test('db push refuses a file older than the newest applied one unless --include-all, and warns about remote-only versions', async () => {
  const p = await newProject('ops-order')
  const dir = tmpDir()
  fs.writeFileSync(path.join(dir, '20990101000000_a.sql'), 'create table public.ord_a (i int);')
  fs.writeFileSync(path.join(dir, '20990103000000_c.sql'), 'create table public.ord_c (i int);')
  const first = cli(['db', 'push', p.ref, dir])
  assert.equal(first.status, 0, first.all)
  assert.match(first.stdout, /2 applied/)

  // A file that sorts before the newest applied version (a merged branch).
  fs.writeFileSync(path.join(dir, '20990102000000_b.sql'), 'create table public.ord_b (i int);')
  for (const extra of [[], ['--dry-run']]) {
    const r = cli(['db', 'push', p.ref, dir, ...extra])
    assert.notEqual(r.status, 0)
    assert.match(r.all, /20990102000000_b\.sql/)
    assert.match(r.all, /--include-all/)
    assert.match(r.all, /409/)
  }
  assert.equal(count(p.ref, `select count(*) from pg_class where relname = 'ord_b'`), 0, 'nothing was applied')
  const api = await fetch(`${ORIGIN}/api/admin/projects/${p.ref}/db/push`, {
    method: 'POST', headers: { authorization: `Bearer ${token}`, 'content-type': 'application/json' },
    body: JSON.stringify({ files: [{ name: '20990102000000_b.sql', sql: 'select 1' }] }),
  })
  assert.equal(api.status, 409)
  assert.match((await api.json()).message, /include_all/)

  const all = cli(['db', 'push', p.ref, dir, '--include-all', '--json'])
  assert.equal(all.status, 0, all.all)
  const res = JSON.parse(all.stdout)
  assert.equal(res.applied, 1)
  assert.ok(res.warnings.some((w) => /20990102000000_b\.sql: older than the newest applied version 20990103000000/.test(w)), res.warnings)
  assert.equal(count(p.ref, `select count(*) from pg_class where relname = 'ord_b'`), 1)

  // A version on the server without a local file is reported, not an error.
  fs.rmSync(path.join(dir, '20990101000000_a.sql'))
  const drift = cli(['db', 'push', p.ref, dir])
  assert.equal(drift.status, 0, drift.all)
  assert.match(drift.stdout, /version 20990101000000 is applied on the server but has no local file/)
  const j = JSON.parse(cli(['db', 'push', p.ref, dir, '--json']).stdout)
  assert.deepEqual(j.remote_only, ['20990101000000'])
})

test('db push: a bad token is rejected', async () => {
  const r = cli(['db', 'migrations', 'nobody'], { KILERSTACK_TOKEN: 'gbt_wrong' })
  assert.notEqual(r.status, 0)
  assert.match(r.all, /401/)
})

// ---------------------------------------------------------------- backup

test('backup: run, list, download, restore into a new project (rows, users, storage files)', async () => {
  const p = await newProject('ops-backup')
  psql(p.ref, `create table public.notes (id serial primary key, body text);
    insert into public.notes (body) select 'n' || g from generate_series(1, 25) g;
    grant select on public.notes to anon, authenticated;`)
  const email = `backup-${Date.now()}@example.com`
  const password = 'Passw0rd!backup'
  const anon = createClient(p.url, p.anonKey, { auth: { persistSession: false } })
  const up = await anon.auth.signUp({ email, password })
  assert.equal(up.error, null)
  const storageFile = path.join(DATA_DIR, 'storage', p.ref, 'avatars', 'hello.txt')
  fs.mkdirSync(path.dirname(storageFile), { recursive: true })
  fs.writeFileSync(storageFile, 'hello storage')

  const run = cli(['backup', 'run', p.ref, '--json'])
  assert.equal(run.status, 0, run.all)
  const b = JSON.parse(run.stdout)
  assert.ok(b.id > 0 && b.size > 0 && b.storage_size > 0)
  assert.equal(b.kind, 'manual')

  const list = JSON.parse(cli(['backup', 'list', p.ref, '--json']).stdout)
  assert.ok(list.backups.some((x) => x.id === b.id))

  const dl = path.join(tmpDir(), 'dump')
  const d = cli(['backup', 'download', String(b.id), dl])
  assert.equal(d.status, 0, d.all)
  assert.equal(fs.readFileSync(dl).subarray(0, 5).toString(), 'PGDMP', 'a pg_dump custom archive')

  // Change the original after the backup: the restore must not see it.
  psql(p.ref, `insert into public.notes (body) values ('after backup')`)

  const rs = cli(['backup', 'restore', String(b.id), '--name', 'ops-restored', '--json'])
  assert.equal(rs.status, 0, rs.all)
  const restored = JSON.parse(rs.stdout)
  refs.push(restored.ref)
  assert.notEqual(restored.ref, p.ref)

  assert.equal(count(restored.ref, 'select count(*) from public.notes'), 25, 'same row count as at backup time')
  assert.equal(count(restored.ref, 'select count(*) from auth.users'), count(p.ref, 'select count(*) from auth.users'))
  assert.equal(fs.readFileSync(path.join(DATA_DIR, 'storage', restored.ref, 'avatars', 'hello.txt'), 'utf8'), 'hello storage')

  // The restored project works: old password signs in, with the new project's keys.
  const keys = await srv.admin.request('GET', `/projects/${restored.ref}/keys`)
  assert.equal(keys.status, 200)
  const c = createClient(`${srv.origin}/p/${restored.ref}`, keys.json.anon_key, { auth: { persistSession: false } })
  const login = await c.auth.signInWithPassword({ email, password })
  assert.equal(login.error, null)
  assert.equal(login.data.user.email, email)
  const rows = await c.from('notes').select('*', { count: 'exact', head: true })
  assert.equal(rows.error, null)
  assert.equal(rows.count, 25)
})

test('backup run --all makes nightly backups and prunes old ones (7 days + 4 weeks)', async () => {
  const p = await newProject('ops-prune')
  const meta = (sql) => execFileSync('docker', ['exec', '-i', DB_CONTAINER, 'psql', '-U', 'supabase_admin', '-d', META_DB, '-At'], { input: sql, encoding: 'utf8' })
  // Old nightly rows: 2..15 days ago and three very old ones. Files do not exist; prune tolerates that.
  const ages = [...Array.from({ length: 14 }, (_, i) => i + 2), 40, 45, 60]
  const values = ages.map((n) => `('${p.ref}', 'ops-prune', 'backups/${p.ref}/fake-${n}.dump', 1, 'nightly', now() - interval '${n} days')`).join(',')
  meta(`insert into backups (ref, project_name, path, size, kind, created_at) values ${values};`)

  const r = cli(['backup', 'run', '--all', '--json'])
  assert.equal(r.status, 0, r.all)
  const res = JSON.parse(r.stdout).results.find((x) => x.ref === p.ref)
  assert.ok(res && res.backup && !res.error, JSON.stringify(res))
  assert.ok(res.pruned >= 3, 'the 40, 45 and 60 day old backups are gone')

  const left = meta(`select path from backups where ref = '${p.ref}' order by created_at desc`).trim().split('\n')
  assert.ok(left.length >= 6 && left.length <= 10, `kept ${left.length}`)
  assert.ok(!left.some((x) => /fake-(40|45|60)\./.test(x)))
  for (const n of [2, 3, 4, 5, 6]) assert.ok(left.some((x) => x.endsWith(`fake-${n}.dump`)), `day -${n} stays`)
  assert.ok(left.some((x) => !x.includes('fake-')), 'the new nightly backup stays')
})

// ---------------------------------------------------------------- db import

const CLOUD_SQL = `
create extension if not exists pg_trgm with schema extensions;
create table public.profiles (id uuid primary key references auth.users(id) on delete cascade, email text, note text);
alter table public.profiles enable row level security;
create policy "own profile" on public.profiles for select using (auth.uid() = id);
create table public.items (id bigserial primary key, owner uuid references auth.users(id), title text not null);
create index items_title_trgm on public.items using gin (title extensions.gin_trgm_ops);
alter table public.items enable row level security;
create policy "own items" on public.items for all using (auth.uid() = owner);
create function public.handle_new_user() returns trigger language plpgsql security definer set search_path = public as $$
begin
  insert into public.profiles (id, email, note) values (new.id, new.email, 'created by trigger');
  return new;
end $$;
create trigger on_auth_user_created after insert on auth.users for each row execute function public.handle_new_user();
alter table auth.users add column legacy_note text;
update auth.users set legacy_note = 'old column';
insert into public.profiles (id, email, note) select id, email, 'backfilled' from auth.users;
insert into public.items (owner, title) select id, 'item ' || g from auth.users, generate_series(1, 5) g;
alter publication supabase_realtime add table public.items;
create extension if not exists pg_cron;
select cron.schedule('nightly-cleanup', '0 3 * * *', 'select 1');
`

function cloudSql(sql) {
  return execFileSync('docker', ['exec', '-i', CLOUD_DB, 'psql', '-U', 'supabase_admin', '-d', 'postgres', '-v', 'ON_ERROR_STOP=1', '-At'], { input: sql, encoding: 'utf8' })
}

async function cloudSignup(email, password) {
  const r = await fetch(`http://127.0.0.1:${CLOUD_AUTH_PORT}/signup`, {
    method: 'POST', headers: { 'content-type': 'application/json' }, body: JSON.stringify({ email, password }),
  })
  assert.equal(r.status, 200, `cloud signup ${email}: ${await r.text()}`)
}

async function cloudLogin(email, password) {
  const r = await fetch(`http://127.0.0.1:${CLOUD_AUTH_PORT}/token?grant_type=password`, {
    method: 'POST', headers: { 'content-type': 'application/json' }, body: JSON.stringify({ email, password }),
  })
  assert.equal(r.status, 200)
  return r.json()
}

async function startFakeCloud() {
  for (const c of [CLOUD_AUTH, CLOUD_DB]) spawnSync('docker', ['rm', '-f', '-v', c], { stdio: 'ignore' })
  const log = ['--log-opt', 'max-size=10m', '--log-opt', 'max-file=3']
  execFileSync('docker', ['run', '-d', '--name', CLOUD_DB, '--network', NET, ...log, '--shm-size=128m',
    '-e', `POSTGRES_PASSWORD=${CLOUD_PW}`, POSTGRES_IMAGE, 'postgres', '-D', '/etc/postgresql', '-c', 'max_connections=50'], { stdio: 'ignore' })
  // The image restarts Postgres after its init scripts: wait for the second "ready" line.
  const deadline = Date.now() + 240000
  for (;;) {
    const logs = spawnSync('docker', ['logs', CLOUD_DB], { encoding: 'utf8' })
    const ready = ((logs.stdout + logs.stderr).match(/database system is ready to accept connections/g) || []).length
    if (ready >= 2) {
      try {
        if (cloudSql(`select count(*) from pg_roles where rolname = 'supabase_auth_admin'`).trim() === '1') break
      } catch { /* not yet */ }
    }
    assert.ok(Date.now() < deadline, 'fake cloud Postgres did not start')
    await sleep(2000)
  }
  cloudSql(`alter role supabase_auth_admin with password '${CLOUD_PW}'`)
  execFileSync('docker', ['run', '-d', '--name', CLOUD_AUTH, '--network', NET, ...log,
    '-p', `127.0.0.1:${CLOUD_AUTH_PORT}:9999`,
    '-e', 'GOTRUE_API_HOST=0.0.0.0', '-e', 'GOTRUE_API_PORT=9999',
    '-e', `API_EXTERNAL_URL=http://127.0.0.1:${CLOUD_AUTH_PORT}`,
    '-e', 'GOTRUE_DB_DRIVER=postgres',
    '-e', `GOTRUE_DB_DATABASE_URL=postgres://supabase_auth_admin:${CLOUD_PW}@${CLOUD_DB}:5432/postgres`,
    '-e', 'GOTRUE_DB_MAX_POOL_SIZE=3', '-e', 'GOTRUE_SITE_URL=http://localhost',
    '-e', `GOTRUE_JWT_SECRET=${CLOUD_SECRET}`, '-e', 'GOTRUE_JWT_EXP=3600', '-e', 'GOTRUE_JWT_AUD=authenticated',
    '-e', 'GOTRUE_JWT_DEFAULT_GROUP_NAME=authenticated', '-e', 'GOTRUE_JWT_ADMIN_ROLES=service_role',
    '-e', 'GOTRUE_EXTERNAL_EMAIL_ENABLED=true', '-e', 'GOTRUE_MAILER_AUTOCONFIRM=true',
    GOTRUE_IMAGE], { stdio: 'ignore' })
  for (let i = 0; ; i++) {
    try {
      const r = await fetch(`http://127.0.0.1:${CLOUD_AUTH_PORT}/health`)
      if (r.ok) break
    } catch { /* not yet */ }
    assert.ok(i < 90, 'fake cloud GoTrue did not start')
    await sleep(2000)
  }
}

test('db import: dry run, import, old password signs in, sessions survive, --clean second pass', async () => {
  await startFakeCloud()
  const oldEmail = 'cloud@example.com'
  const oldPassword = 'OldPassw0rd!'
  const secondEmail = 'second@example.com'
  const secondPassword = 'SecondPassw0rd!'
  await cloudSignup(oldEmail, oldPassword)
  cloudSql(CLOUD_SQL)
  await cloudSignup(secondEmail, secondPassword) // the trigger creates this profile
  const cloudSession = await cloudLogin(secondEmail, secondPassword)
  assert.equal(Number(cloudSql('select count(*) from public.profiles').trim()), 2)

  // The new project uses the cloud project's JWT secret.
  const p = await newProject('ops-import', { jwt_secret: CLOUD_SECRET })

  // ---- dry run: reads, reports, changes nothing in the project ----
  const dry = cli(['db', 'import', p.ref, CLOUD_URL, '--dry-run', '--json'])
  assert.equal(dry.status, 0, dry.all)
  const dr = JSON.parse(dry.stdout).report
  assert.equal(dr.dry_run, true)
  assert.equal(dr.auth.find((t) => t.table === 'users').source_rows, 2)
  assert.ok(dr.auth.find((t) => t.table === 'users').source_only_columns.includes('legacy_note'), 'column mapping report lists the extra cloud column')
  assert.ok(dr.auth.find((t) => t.table === 'users').source_only_columns_with_data[0].startsWith('legacy_note'))
  assert.equal(dr.extensions.find((e) => e.name === 'pg_trgm').action, 'install')
  assert.equal(dr.extensions.find((e) => e.name === 'pg_cron').action, 'shim')
  assert.equal(dr.cron_jobs, 1)
  assert.equal(dr.schema_checked, true)
  assert.deepEqual(dr.schema_check_errors ?? [], [])
  assert.ok(dr.auth_triggers.some((t) => t.includes('on_auth_user_created')))
  assert.equal(count(p.ref, 'select count(*) from auth.users'), 0)
  assert.equal(psql(p.ref, `select to_regclass('public.profiles') is null`).trim(), 't')
  assert.equal(count(p.ref, `select count(*) from pg_extension where extname = 'pg_trgm'`), 0)

  // ---- real import ----
  const imp = cli(['db', 'import', p.ref, CLOUD_URL, '--json'])
  assert.equal(imp.status, 0, imp.all)
  const rep = JSON.parse(imp.stdout).report
  assert.equal(rep.public_restored, true)
  assert.deepEqual(rep.errors ?? [], [])
  assert.equal(count(p.ref, 'select count(*) from auth.users'), 2)
  assert.equal(count(p.ref, 'select count(*) from public.profiles'), 2)
  assert.equal(count(p.ref, 'select count(*) from public.items'), 5)
  assert.equal(count(p.ref, `select count(*) from pg_extension where extname = 'pg_trgm'`), 1)
  assert.equal(count(p.ref, `select count(*) from pg_publication_tables where pubname = 'supabase_realtime' and tablename = 'items'`), 1)
  assert.equal(count(p.ref, `select count(*) from pg_trigger where tgname = 'on_auth_user_created' and not tgisinternal`), 1)
  if (rep.cron_copied) {
    assert.equal(count(p.ref, `select count(*) from cron.job where jobname = 'nightly-cleanup'`), 1)
  } else {
    assert.ok(rep.warnings.some((w) => /cron/i.test(w)), 'missing cron shim is reported')
  }

  // The moved user signs in with the OLD password (same JWT secret, same bcrypt hash).
  const anon = () => createClient(p.url, p.anonKey, { auth: { persistSession: false } })
  const c = anon()
  const login = await c.auth.signInWithPassword({ email: oldEmail, password: oldPassword })
  assert.equal(login.error, null)
  assert.equal(login.data.user.email, oldEmail)
  // RLS from the cloud schema works: the user sees only their own profile and items.
  const mine = await c.from('profiles').select('*')
  assert.equal(mine.error, null)
  assert.equal(mine.data.length, 1)
  assert.equal(mine.data[0].email, oldEmail)
  assert.equal((await c.from('items').select('*')).data.length, 5)
  assert.equal((await anon().from('profiles').select('*')).data.length, 0, 'anonymous sees nothing')

  // A session of the cloud keeps working: its access token is valid and its refresh token refreshes.
  const viaToken = await anon().auth.getUser(cloudSession.access_token)
  assert.equal(viaToken.error, null)
  assert.equal(viaToken.data.user.email, secondEmail)
  const refreshed = await anon().auth.refreshSession({ refresh_token: cloudSession.refresh_token })
  assert.equal(refreshed.error, null)
  assert.equal(refreshed.data.user.email, secondEmail)

  // The signup trigger was recreated: a new user gets a profile.
  const fresh = await anon().auth.signUp({ email: `fresh-${Date.now()}@example.com`, password: 'Passw0rd!fresh' })
  assert.equal(fresh.error, null)
  assert.equal(count(p.ref, 'select count(*) from public.profiles'), 3)

  // ---- a second import needs --clean ----
  const again = cli(['db', 'import', p.ref, CLOUD_URL])
  assert.notEqual(again.status, 0)
  assert.match(again.all, /--clean/)
  const clean = cli(['db', 'import', p.ref, CLOUD_URL, '--clean', '--json'])
  assert.equal(clean.status, 0, clean.all)
  assert.deepEqual(JSON.parse(clean.stdout).report.errors ?? [], [])
  assert.equal(count(p.ref, 'select count(*) from auth.users'), 2, 'the clean pass replaced the data')
  assert.equal(count(p.ref, 'select count(*) from public.profiles'), 2)
  assert.equal(count(p.ref, `select count(*) from pg_trigger where tgname = 'on_auth_user_created' and not tgisinternal`), 1)
  const again2 = await anon().auth.signInWithPassword({ email: oldEmail, password: oldPassword })
  assert.equal(again2.error, null)
})
