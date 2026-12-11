// Plugins (docs/plugins.md, Phase 1a): the notes-demo fixture plugin in a real project.
//
// Plugin functions run only in the builtin runtime:
//   KILERSTACK_FUNCTIONS=builtin KILERSTACK_FUNCTIONS_IMAGE=<local image> node --test plugins.test.mjs
// In container mode only the refusal test runs.
//
// The fixture probes its own limits from inside (functions/probe). This file
// checks the answers and the database directly.
import { test, before, after } from 'node:test'
import assert from 'node:assert/strict'
import http from 'node:http'
import fs from 'node:fs'
import os from 'node:os'
import path from 'node:path'
import { execFileSync, spawnSync } from 'node:child_process'
import { fileURLToPath } from 'node:url'
import { startServer, createProject, deleteProject, psql, psqlReload } from './helpers/server.mjs'
import { BIN, ORIGIN, DATA_DIR, DB_CONTAINER, META_DB, PREFIX, INSTANCE } from './helpers/env.mjs'

const BUILTIN = process.env.KILERSTACK_FUNCTIONS === 'builtin'
const FIXTURE = path.join(path.dirname(fileURLToPath(import.meta.url)), 'fixtures', 'plugins', 'notes-demo')
const ID = 'notes-demo'
const SCHEMA = 'plugin_notes_demo'
const stamp = Date.now()
const DENIED = /net access|NotCapable|PermissionDenied/
const sleep = (ms) => new Promise((r) => setTimeout(r, ms))

let srv, proj, other, token, roToken, otherToken, listener, allowed, work
const extraRefs = []
const tokenNames = []

const login = (ref) => `p_${ref}_pl_notes_demo`
const meta = (sql) => execFileSync('docker', ['exec', '-i', DB_CONTAINER, 'psql', '-U', 'supabase_admin', '-d', META_DB, '-At'],
  { input: sql, encoding: 'utf8' }).trim()
const cluster = (sql) => execFileSync('docker', ['exec', '-i', DB_CONTAINER, 'psql', '-U', 'supabase_admin', '-d', 'postgres', '-At'],
  { input: sql, encoding: 'utf8' }).trim()
const q = (ref, sql) => psql(ref, sql).trim()

// pkg copies the fixture, points net: at the local listener and applies edit(dir).
function pkg(edit) {
  const dir = fs.mkdtempSync(path.join(work, 'pkg-'))
  fs.cpSync(FIXTURE, dir, { recursive: true })
  const mf = path.join(dir, 'kilerstack-plugin.yaml')
  fs.writeFileSync(mf, fs.readFileSync(mf, 'utf8').replace('net:example.com', `net:${allowed}`))
  if (edit) edit(dir, (from, to) => {
    const text = fs.readFileSync(mf, 'utf8')
    assert.ok(text.includes(from), `manifest has no ${from}`)
    fs.writeFileSync(mf, text.replace(from, to))
  })
  return dir
}
const tarOf = (dir) => execFileSync('tar', ['-czf', '-', '-C', dir, '.'], { maxBuffer: 16 << 20 })

async function api(method, p, body, { tok = token, ref = proj.ref, gzip } = {}) {
  const headers = { authorization: `Bearer ${tok}` }
  if (gzip) headers['content-type'] = 'application/gzip'
  else if (body !== undefined) headers['content-type'] = 'application/json'
  const r = await fetch(`${srv.origin}/api/admin/projects/${ref}/plugins${p}`, {
    method, headers, body: gzip ?? (body === undefined ? undefined : JSON.stringify(body)),
  })
  const text = await r.text()
  let json = null
  try { json = JSON.parse(text) } catch {}
  return { status: r.status, text, json }
}
const install = (dir, query = '', opts = {}) => api('POST', query, undefined, { ...opts, gzip: tarOf(dir) })
const update = (dir, query = '') => api('POST', `/${ID}/update${query}`, undefined, { gzip: tarOf(dir) })
const detail = async (ref = proj.ref) => (await api('GET', `/${ID}`, undefined, { ref })).json

function cli(...args) {
  const input = typeof args.at(-1) === 'object' ? args.pop().input : undefined
  const r = spawnSync(BIN, args, { env: { ...process.env, KILERSTACK_URL: ORIGIN, KILERSTACK_TOKEN: token, PLUGIN_SECRET_VALUE: 'from-env' },
    encoding: 'utf8', input })
  return { status: r.status, out: `${r.stdout}${r.stderr}` }
}

async function fn(ref, slug, { query = '', key, method = 'GET', body } = {}) {
  const p = ref === proj?.ref ? proj : extraRefs.find((x) => x.ref === ref) ?? other
  const headers = { apikey: key ?? p.anonKey }
  if (body) headers['content-type'] = 'application/json'
  const r = await fetch(`${srv.origin}/p/${ref}/functions/v1/${slug}${query}`, { method, headers, body: body && JSON.stringify(body) })
  const text = await r.text()
  let json = null
  try { json = JSON.parse(text) } catch {}
  return { status: r.status, text, json }
}
const probe = async (ref = proj.ref, params = {}) => {
  const r = await fn(ref, `${ID}-probe`, { query: '?' + new URLSearchParams(params) })
  assert.equal(r.status, 200, r.text)
  return r.json
}

async function waitFor(what, f, ms = 30000) {
  const end = Date.now() + ms
  for (;;) {
    const v = await f()
    if (v) return v
    if (Date.now() > end) assert.fail(`timed out waiting for ${what}`)
    await sleep(500)
  }
}

// Nothing of the plugin is left in project ref (no login, schema, function, secret, cron job, trigger, record, package).
function assertGone(ref, { schemaKept = false } = {}) {
  const roles = cluster(`select rolname || ':' || rolcanlogin from pg_roles where rolname = '${login(ref)}'`)
  if (schemaKept) assert.equal(roles, `${login(ref)}:false`, 'the kept data is owned by a NOLOGIN role')
  else assert.equal(roles, '', 'login')
  assert.equal(q(ref, `select count(*) from pg_namespace where nspname = '${SCHEMA}'`), schemaKept ? '1' : '0', 'schema')
  assert.equal(q(ref, `select count(*) from cron.job where jobname like 'plugin:${ID}:%'`), '0', 'cron jobs')
  assert.equal(q(ref, `select count(*) from pg_trigger where tgname like 'plugin_notes_demo__%'`), '0', 'triggers')
  assert.equal(q(ref, `select count(*) from pg_policy where polname like 'plugin_notes_demo_%'`), '0', 'row policies')
  assert.equal(meta(`select count(*) from functions where ref = '${ref}' and slug like '${ID}-%'`), '0', 'function rows')
  assert.equal(meta(`select count(*) from project_env where ref = '${ref}' and key like 'PLUGIN_NOTES_DEMO_%'`), '0', 'secrets')
  assert.equal(fs.existsSync(path.join(DATA_DIR, 'functions', ref, `${ID}-api`)), false, 'function files')
  if (!schemaKept) {
    assert.equal(meta(`select count(*) from plugins where ref = '${ref}' and id = '${ID}'`), '0', 'record')
    assert.equal(fs.existsSync(path.join(DATA_DIR, 'plugins', ref, ID)), false, 'package dir')
  }
  // No right of the login outside its schema.
  if (schemaKept) {
    assert.equal(q(ref, `select count(*) from information_schema.role_table_grants where grantee = '${login(ref)}' and table_schema <> '${SCHEMA}'`), '0')
  }
}

const userTables = `
  create table public.plugin_e2e_inbox (id bigint generated always as identity primary key, body text not null,
    seen_by_plugin boolean not null default false);
  create table public.plugin_e2e_private (id bigint generated always as identity primary key, secret text);
  insert into public.plugin_e2e_private (secret) values ('top secret');`

before(async () => {
  work = fs.mkdtempSync(path.join(os.tmpdir(), 'e2e-plugins-'))
  srv = await startServer()
  proj = await createProject(srv, `e2e-plugins-${stamp}`)
  other = await createProject(srv, `e2e-plugins-other-${stamp}`)
  for (const [name, body] of [[`e2e-pl-${stamp}`, {}], [`e2e-pl-ro-${stamp}`, { read_only: true }],
    [`e2e-pl-one-${stamp}`, { projects: [other.ref] }]]) {
    const t = await srv.admin.request('POST', '/tokens', { name, ...body })
    assert.equal(t.status, 201, t.text)
    tokenNames.push(name)
    if (!token) token = t.json.token
    else if (!roToken) roToken = t.json.token
    else otherToken = t.json.token
  }
  await psqlReload(proj.ref, userTables)
  await psqlReload(other.ref, userTables)
  listener = http.createServer((req, res) => res.end('hi'))
  await new Promise((r) => listener.listen(0, '0.0.0.0', r))
  // The host a function uses to reach kilerstack (SUPABASE_URL) also reaches this listener.
  const host = process.platform === 'darwin' ? 'host.docker.internal'
    : execFileSync('docker', ['network', 'inspect', `${PREFIX}-${INSTANCE}-net`, '-f', '{{(index .IPAM.Config 0).Gateway}}'], { encoding: 'utf8' }).trim()
  allowed = `${host}:${listener.address().port}`
})

after(async () => {
  listener?.close()
  if (srv) {
    for (const r of [proj, other, ...extraRefs]) if (r) await deleteProject(srv, r.ref).catch(() => {})
    const list = await srv.admin.request('GET', '/tokens').catch(() => null)
    for (const tk of list?.json?.tokens ?? []) if (tokenNames.includes(tk.name)) await srv.admin.request('DELETE', `/tokens/${tk.id}`)
    await srv.stop()
  }
  if (work) fs.rmSync(work, { recursive: true, force: true })
})

test('lint works offline and names the file and key of a problem', () => {
  let r = cli('plugin', 'lint', FIXTURE)
  assert.equal(r.status, 0, r.out)
  assert.match(r.out, /ok: notes-demo 1\.0\.0/)
  const bad = pkg((dir, edit) => edit('  - { slug: probe, verify_jwt: false }', '  - { slug: probe, verfy_jwt: false }'))
  r = cli('plugin', 'lint', bad)
  assert.notEqual(r.status, 0)
  assert.match(r.out, /kilerstack-plugin\.yaml:\d+: functions\[1\]\.verfy_jwt: unknown key/)
})

test('container runtime: a plugin with functions is refused', { skip: BUILTIN && 'container mode only' }, async () => {
  const r = await install(pkg())
  assert.equal(r.status, 400, r.text)
  assert.match(r.json.message, /KILERSTACK_FUNCTIONS=builtin/)
  assertGone(proj.ref)
})

const b = { skip: !BUILTIN && 'needs KILERSTACK_FUNCTIONS=builtin' }

test('dry run validates and reports without changing anything', b, async () => {
  const r = await install(pkg(), '?dry_run=true')
  assert.equal(r.status, 200, r.text)
  assert.equal(r.json.dry_run, true)
  assert.deepEqual(r.json.functions, [`${ID}-api`, `${ID}-probe`])
  assert.deepEqual(r.json.migrations, ['001_init.sql'])
  assert.deepEqual(r.json.missing_secrets, ['API_TOKEN'])
  assert.deepEqual(r.json.exports, [`${SCHEMA}.note_count_for(text)`])
  assert.ok(r.json.permissions.includes('read:auth.users(email,id)'))
  const c = cli('plugin', 'install', pkg(), '--project', proj.ref, '--dry-run')
  assert.equal(c.status, 0, c.out)
  assert.match(c.out, /dry run: notes-demo 1\.0\.0 can be installed/)
  assertGone(proj.ref)
})

test('a failing install rolls back everything', b, async () => {
  const cases = [
    ['broken migration', pkg((dir) => fs.writeFileSync(path.join(dir, 'sql', '002_broken.sql'), 'create table half (id int);\nselect 1/0;\n')),
      /division by zero/],
    ['permission on a missing table', pkg((dir, edit) => edit('  - cron\n', '  - cron\n  - read:public.no_such_table\n')),
      /public\.no_such_table does not exist/],
    ['invoker trigger function', pkg((dir) => {
      const f = path.join(dir, 'sql', '001_init.sql')
      fs.writeFileSync(f, fs.readFileSync(f, 'utf8').replace('language plpgsql security definer', 'language plpgsql security invoker'))
    }), /SECURITY DEFINER/],
    ['system schema', pkg((dir, edit) => edit('  - cron\n', '  - cron\n  - read:storage.objects\n')), /system schema/],
    ['invoker export', pkg((dir) => {
      const f = path.join(dir, 'sql', '001_init.sql')
      fs.writeFileSync(f, fs.readFileSync(f, 'utf8').replace('language sql stable security definer', 'language sql stable security invoker'))
    }), /exports\[0\].*must be SECURITY DEFINER/],
    ['export without search_path', pkg((dir) => {
      const f = path.join(dir, 'sql', '001_init.sql')
      fs.writeFileSync(f, fs.readFileSync(f, 'utf8').replace('security definer set search_path = plugin_notes_demo, pg_temp as', 'security definer as'))
    }), /exports\[0\].*must pin search_path/],
    ['missing export', pkg((dir, edit) => edit('note_count_for(text)', 'note_count_for(uuid)')), /exports\[0\].*does not exist/],
  ]
  for (const [name, dir, msg] of cases) {
    const r = await install(dir)
    assert.equal(r.status, 400, `${name}: ${r.text}`)
    assert.match(r.json.message, msg, name)
    assertGone(proj.ref)
  }
})

test('install: needs-setup until the required secret is set; a second install is refused', b, async () => {
  const r = await install(pkg())
  assert.equal(r.status, 201, r.text)
  assert.equal(r.json.status, 'needs-setup')
  assert.deepEqual(r.json.missing_secrets, ['API_TOKEN'])
  const again = await install(pkg())
  assert.equal(again.status, 409, again.text)
  assert.match(again.json.message, /already installed/)
  const list = (await api('GET', '')).json.plugins
  assert.equal(list.length, 1)
  assert.equal(list[0].status, 'needs-setup')
  // The plugin's functions run while it needs setup.
  assert.equal((await probe()).current_user, login(proj.ref))
  // The login: no superuser, createrole, createdb, bypassrls; member of no role; CONNECT on its own database.
  assert.equal(cluster(`select rolsuper or rolcreaterole or rolcreatedb or rolbypassrls or rolreplication or not rolcanlogin
    from pg_roles where rolname = '${login(proj.ref)}'`), 'f')
  assert.equal(cluster(`select count(*) from pg_auth_members m join pg_roles r on r.oid = m.member where r.rolname = '${login(proj.ref)}'`), '0')
  assert.equal(q(proj.ref, `select nspowner::regrole::text from pg_namespace where nspname = '${SCHEMA}'`), login(proj.ref))
  assert.equal(cluster(`select has_database_privilege('${login(proj.ref)}', 'p_${proj.ref}', 'connect'),
    has_database_privilege('${login(proj.ref)}', 'p_${other.ref}', 'connect'), has_database_privilege('${login(proj.ref)}', 'p_${proj.ref}', 'create')`), 't|f|f')
})

test('the plugin login gets exactly the rights of its manifest', b, async () => {
  psql(proj.ref, "insert into auth.users (id, email, encrypted_password) values (gen_random_uuid(), 'pl@example.com', 'hash')")
  const p = await probe(proj.ref, { other_db: `p_${other.ref}`, meta_db: META_DB, allowed: `http://${allowed}/`, other: 'https://example.org/' })
  const ok = ['own_table', 'own_ddl', 'auth_users_cols', 'inbox_read', 'inbox_update_granted', 'setting_sql', 'net_allowed']
  const denied = ['auth_users_password', 'auth_users_star', 'private_read', 'private_write', 'inbox_update_other_column', 'inbox_delete',
    'storage_read', 'vault_read', 'cron_read', 'net_http', 'create_schema', 'create_in_public', 'create_extension', 'alter_role_superuser',
    'alter_role_bypassrls', 'alter_role_createrole', 'alter_role_other', 'grant_self_service_role', 'set_role_postgres',
    'invoker_trigger_fn', 'create_trigger_outside', 'other_db', 'meta_db', 'net_other',
    'export_to_invoker', 'export_unpin', 'export_public_path', 'export_grant_other']
  for (const k of ok) assert.equal(p[k]?.ok, true, `${k}: ${JSON.stringify(p[k])}`)
  for (const k of denied) assert.equal(p[k]?.ok, false, `${k} must fail: ${JSON.stringify(p[k])}`)
  // auth.users has row level security on: the read: permission comes with a policy for the plugin login.
  assert.equal(p.auth_users_cols.value[0].email, 'pl@example.com')
  assert.match(p.auth_users_password.error, /permission denied/)
  assert.match(p.create_schema.error, /permission denied/)
  assert.match(p.create_extension.error, /permission denied/)
  assert.match(p.alter_role_superuser.error, /permission denied/)
  assert.match(p.other_db.error, /permission denied for database/)
  assert.match(p.net_http.error, /permission denied for schema net/)
  assert.match(p.invoker_trigger_fn.error, /SECURITY DEFINER/)
  assert.match(p.net_other.error, DENIED)
  assert.equal(p.setting_sql.value[0].v, 'hello')
  for (const k of ['export_to_invoker', 'export_unpin', 'export_public_path', 'export_grant_other']) {
    assert.match(p[k].error, /callable by the app's roles/, k)
  }
})

test('plugin functions get no service key and no other secrets; normal functions never see plugin secrets', b, async () => {
  const fnApi = (method, p, body) => fetch(`${srv.origin}/api/admin/projects/${proj.ref}/functions${p}`, {
    method, headers: { authorization: `Bearer ${token}`, 'content-type': body instanceof Buffer ? 'application/gzip' : 'application/json' },
    body: body instanceof Buffer ? body : body && JSON.stringify(body),
  })
  // A normal function and project secrets.
  const iso = path.join(path.dirname(FIXTURE), '..', 'functions-isolation')
  let r = await fnApi('POST', '?only=plain', execFileSync('tar', ['-czf', '-', '-C', iso, '.']))
  assert.equal(r.status, 200, await r.text())
  r = await fnApi('PUT', '/secrets', { set: { GLOBAL_KEY: 'g' } })
  assert.equal(r.status, 204, await r.text())
  r = await fnApi('PUT', '/secrets', { set: { PLAIN_ONLY: 'p' }, functions: ['plain'] })
  assert.equal(r.status, 204, await r.text())
  assert.equal((await api('PUT', `/${ID}/secrets`, { set: { API_TOKEN: 'tok-1' } })).status, 200)

  const env = (await probe()).env
  const mine = env.filter((k) => !/^(DENO_.*|HOME|NO_COLOR)$/.test(k))
  assert.deepEqual(mine, ['PLUGIN_NOTES_DEMO_API_TOKEN', 'PLUGIN_NOTES_DEMO_SETTING_COLOR', 'PLUGIN_NOTES_DEMO_SETTING_EXTRA',
    'PLUGIN_NOTES_DEMO_SETTING_GREETING', 'PLUGIN_NOTES_DEMO_SETTING_HEALTHY', 'PLUGIN_NOTES_DEMO_SETTING_MAX_NOTES',
    'SUPABASE_ANON_KEY', 'SUPABASE_DB_URL', 'SUPABASE_URL'])
  const plain = await fn(proj.ref, 'plain')
  assert.equal(plain.status, 200, plain.text)
  assert.equal(plain.json.env.GLOBAL_KEY, 'g')
  assert.equal(plain.json.env.PLUGIN_NOTES_DEMO_API_TOKEN, undefined)
  // The plugin owns its functions and secrets: the functions API cannot change them.
  r = await fnApi('PATCH', `/${ID}-probe`, { isolated: false })
  assert.equal(r.status, 400)
  assert.match(await r.text(), /belongs to plugin notes-demo/)
  r = await fnApi('DELETE', `/${ID}-probe`)
  assert.equal(r.status, 400)
  r = await fnApi('PUT', '/secrets', { set: { PLUGIN_NOTES_DEMO_API_TOKEN: 'x' }, functions: null })
  assert.equal(r.status, 400)
  const fake = fs.mkdtempSync(path.join(work, 'fn-'))
  fs.mkdirSync(path.join(fake, `${ID}-api`))
  fs.writeFileSync(path.join(fake, `${ID}-api`, 'index.ts'), 'Deno.serve(() => new Response("hijack"))')
  r = await fnApi('POST', '', execFileSync('tar', ['-czf', '-', '-C', fake, '.']))
  assert.equal(r.status, 400)
  // prune keeps plugin functions.
  r = await fnApi('POST', '?only=plain&prune=true', execFileSync('tar', ['-czf', '-', '-C', iso, '.']))
  assert.equal(r.status, 200, await r.text())
  assert.equal((await fn(proj.ref, `${ID}-probe`)).status, 200)
  r = await fnApi('DELETE', '/plain')
  assert.equal(r.status, 204)
})

test('the trigger fires for API callers and the plugin writes through it', b, async () => {
  const r = await fetch(`${proj.url}/rest/v1/plugin_e2e_inbox`, {
    method: 'POST',
    headers: { apikey: proj.serviceKey, authorization: `Bearer ${proj.serviceKey}`, 'content-type': 'application/json', prefer: 'return=representation' },
    body: JSON.stringify({ body: 'from rest' }),
  })
  assert.equal(r.status, 201, await r.text())
  assert.equal(q(proj.ref, `select source from ${SCHEMA}.notes where body = 'from rest'`), 'trigger')
  assert.equal(q(proj.ref, `select seen_by_plugin from public.plugin_e2e_inbox where body = 'from rest'`), 't')
  assert.equal(q(proj.ref, `select count(*) from pg_trigger where tgname = 'plugin_notes_demo__1'`), '1')
})

// asRole runs SQL as one of the app's roles, the way PostgREST does.
const asRole = (ref, role, sql) => execFileSync('docker', ['exec', '-i', DB_CONTAINER, 'psql', '-U', 'supabase_admin', '-d', `p_${ref}`,
  '-v', 'ON_ERROR_STOP=1', '-qAt'], { input: `set role ${role};\n${sql};\n`, encoding: 'utf8', stdio: ['pipe', 'pipe', 'pipe'] }).trim()
const canCall = (ref, role, fn) => q(ref, `select has_function_privilege('${role}', '${fn}', 'execute')`)

test("exports: the app's roles call the exported function and nothing else of the schema", b, async () => {
  const fnSig = `${SCHEMA}.note_count_for(text)`
  assert.equal(asRole(proj.ref, 'authenticated', `select ${SCHEMA}.note_count_for('trigger')`), '1')
  assert.equal(asRole(proj.ref, 'anon', `select ${SCHEMA}.note_count_for('api')`), '0')
  for (const role of ['anon', 'authenticated', 'service_role']) {
    assert.equal(canCall(proj.ref, role, fnSig), 't', role)
    assert.equal(canCall(proj.ref, role, `${SCHEMA}.note_count()`), 'f', `${role}: a function that is not exported`)
    assert.equal(canCall(proj.ref, role, `${SCHEMA}.restore_probe(text)`), 'f', role)
    assert.equal(canCall(proj.ref, role, `${SCHEMA}.setting(text)`), 'f', role)
  }
  assert.throws(() => asRole(proj.ref, 'authenticated', `select ${SCHEMA}.note_count()`), /permission denied for function note_count/)
  assert.throws(() => asRole(proj.ref, 'authenticated', `select count(*) from ${SCHEMA}.notes`), /permission denied for table notes/)
  // An RLS policy of the app wraps the export; PostgREST evaluates it for a real API caller.
  await psqlReload(proj.ref, `create table public.plugin_e2e_gated (id int primary key);
    insert into public.plugin_e2e_gated values (1);
    alter table public.plugin_e2e_gated enable row level security;
    grant select on public.plugin_e2e_gated to anon, authenticated;
    create policy gated on public.plugin_e2e_gated for select using (${SCHEMA}.note_count_for('trigger') > 0);`)
  const rest = async () => {
    const r = await fetch(`${proj.url}/rest/v1/plugin_e2e_gated?select=id`, { headers: { apikey: proj.anonKey } })
    assert.equal(r.status, 200, await r.clone().text())
    return (await r.json()).length
  }
  assert.equal(await rest(), 1)
  // Disable revokes the export (the policy then fails), enable grants it again.
  assert.equal((await api('POST', `/${ID}/disable`)).status, 200)
  assert.equal(canCall(proj.ref, 'authenticated', fnSig), 'f')
  assert.equal(q(proj.ref, `select has_schema_privilege('anon', '${SCHEMA}', 'usage')`), 'f')
  const denied = await fetch(`${proj.url}/rest/v1/plugin_e2e_gated?select=id`, { headers: { apikey: proj.anonKey } })
  assert.ok([401, 403].includes(denied.status), `permission denied for schema: ${denied.status}`)
  await denied.body?.cancel()
  assert.equal((await api('POST', `/${ID}/enable`)).status, 200)
  assert.equal(await rest(), 1)
  psql(proj.ref, 'drop table public.plugin_e2e_gated')
})

test('cron jobs run as the plugin login and fail on a forbidden table', b, async () => {
  assert.equal(q(proj.ref, `select string_agg(jobname || '=' || username, ',' order by jobname) from cron.job`),
    `plugin:notes-demo:forbidden=${login(proj.ref)},plugin:notes-demo:tick=${login(proj.ref)}`)
  await waitFor('a tick', () => Number(q(proj.ref, `select count(*) from ${SCHEMA}.ticks`)) > 0)
  const failed = await waitFor('the forbidden job', () => q(proj.ref, `select d.username || '|' || d.return_message
    from cron.job_run_details d join cron.job j using (jobid) where j.jobname = 'plugin:notes-demo:forbidden' and d.status = 'failed' limit 1`))
  assert.equal(failed, `${login(proj.ref)}|permission denied for table plugin_e2e_private`)
  assert.equal(q(proj.ref, `select count(*) from cron.job_run_details where username = 'postgres' and command like '%plugin_notes_demo%'`), '0')
})

test('settings are validated and reach SQL and the function env', b, async () => {
  let r = await api('PUT', `/${ID}/settings`, { max_notes: 500 })
  assert.equal(r.status, 400)
  assert.match(r.json.message, /above the maximum 100/)
  for (const bad of [{ color: 'blue' }, { homepage: 'ftp://x' }, { healthy: 'maybe' }, { nope: 1 }, { extra: '{bad' }]) {
    assert.equal((await api('PUT', `/${ID}/settings`, bad)).status, 400, JSON.stringify(bad))
  }
  const c = cli('plugin', 'config', ID, '--project', proj.ref, '--set', 'greeting=hi there', '--set', 'max_notes=7', '--set', 'extra={"b":[1,2]}')
  assert.equal(c.status, 0, c.out)
  assert.equal(q(proj.ref, `select ${SCHEMA}.setting('greeting') || '|' || ${SCHEMA}.setting('max_notes') || '|' || ${SCHEMA}.setting('extra')`),
    'hi there|7|{"b":[1,2]}')
  const a = await fn(proj.ref, `${ID}-api`, { key: proj.anonKey })
  assert.equal(a.status, 200, a.text)
  assert.equal(a.json.greeting, 'hi there')
  assert.equal(a.json.max_notes, '7')
  assert.equal(a.json.extra, '{"b":[1,2]}')
  r = await api('PUT', `/${ID}/settings`, { greeting: null })
  assert.equal(r.json.settings.greeting, 'hello', 'null resets to the default')
  const d = await detail()
  assert.equal(d.settings.find((s) => s.key === 'max_notes').value, 7)
  assert.equal(d.settings.find((s) => s.key === 'greeting').is_default, true)
})

test('secrets are write-only; a set required secret makes the plugin ready', b, async () => {
  let r = await api('PUT', `/${ID}/secrets`, { delete: ['API_TOKEN'] })
  assert.equal(r.json.status, 'needs-setup')
  const c = cli('plugin', 'secret', ID, '--project', proj.ref, 'API_TOKEN', '--stdin', { input: 'from-stdin-secret\n' })
  assert.equal(c.status, 0, c.out)
  assert.doesNotMatch(c.out, /from-stdin-secret/)
  assert.match(c.out, /notes-demo is installed/)
  const env = cli('plugin', 'secret', ID, '--project', proj.ref, 'API_TOKEN', '--from-env', 'PLUGIN_SECRET_VALUE')
  assert.equal(env.status, 0, env.out)
  r = await api('GET', `/${ID}`)
  assert.equal(r.json.plugin.status, 'installed')
  assert.deepEqual(r.json.secrets.map((s) => [s.key, s.is_set]), [['API_TOKEN', true]])
  assert.doesNotMatch(r.text, /from-env|from-stdin/)
  assert.doesNotMatch((await api('GET', '')).text, /from-env|from-stdin/)
  assert.equal((await api('PUT', `/${ID}/secrets`, { set: { OTHER: 'x' } })).status, 400)
  assert.equal(meta(`select functions from project_env where ref = '${proj.ref}' and key = 'PLUGIN_NOTES_DEMO_API_TOKEN'`),
    `{${ID}-api,${ID}-probe}`)
  const a = await fn(proj.ref, `${ID}-api`)
  assert.equal(a.json.has_token, true)
  assert.equal((await fn(proj.ref, `${ID}-api`, { key: 'not-a-jwt' })).status, 401, 'verify_jwt')
})

test('health check runs as the plugin login', b, async () => {
  let c = cli('plugin', 'health', ID, '--project', proj.ref)
  assert.equal(c.status, 0, c.out)
  assert.match(c.out, /healthy/)
  await api('PUT', `/${ID}/settings`, { healthy: false })
  const r = await api('POST', `/${ID}/health`)
  assert.equal(r.status, 200)
  assert.equal(r.json.healthy, false)
  assert.match(r.json.error, /returned false/)
  assert.equal((await detail()).plugin.health_ok, false)
  await api('PUT', `/${ID}/settings`, { healthy: null })
  c = cli('plugin', 'health', ID, '--project', proj.ref)
  assert.equal(c.status, 0, c.out)
})

test('token scopes: read-only reads but cannot manage or set secrets; a project token manages its own project only', b, async () => {
  const ro = { tok: roToken }
  assert.equal((await api('GET', '', undefined, ro)).status, 200)
  const d = await api('GET', `/${ID}`, undefined, ro)
  assert.equal(d.status, 200)
  assert.doesNotMatch(d.text, /from-env/)
  assert.equal((await api('POST', `/${ID}/health`, undefined, ro)).status, 200)
  for (const [m, p, body] of [['PUT', `/${ID}/secrets`, { set: { API_TOKEN: 'x' } }], ['PUT', `/${ID}/settings`, { greeting: 'x' }],
    ['POST', `/${ID}/disable`], ['DELETE', `/${ID}`], ['GET', `/${ID}/secrets`]]) {
    assert.equal((await api(m, p, body, ro)).status, 403, `${m} ${p}`)
  }
  assert.equal((await install(pkg(), '?dry_run=true', ro)).status, 403)
  // A token for the other project only.
  const one = { tok: otherToken }
  assert.equal((await api('GET', '', undefined, one)).status, 403)
  assert.equal((await api('PUT', `/${ID}/secrets`, { set: { API_TOKEN: 'x' } }, one)).status, 403)
  const own = await install(pkg(), '?dry_run=true', { tok: otherToken, ref: other.ref })
  assert.equal(own.status, 200, own.text)
})

const TAGS_SQL = `create table tags (id int primary key);
create function tag_count() returns bigint
language sql stable security definer set search_path = plugin_notes_demo, pg_temp as $$ select count(*) from plugin_notes_demo.tags $$;
`

test('update: new migrations only, permission increase needs approval, a failing update keeps the old version', b, async () => {
  const v11 = pkg((dir, edit) => {
    edit('version: 1.0.0', 'version: 1.1.0')
    edit('  - cron\n', '  - cron\n  - read:public.plugin_e2e_private\n')
    edit('  - plugin_notes_demo.note_count_for(text)\n', '  - plugin_notes_demo.note_count_for(text)\n  - plugin_notes_demo.tag_count()\n')
    fs.writeFileSync(path.join(dir, 'sql', '002_tags.sql'), TAGS_SQL)
  })
  let r = await update(v11)
  assert.equal(r.status, 409, r.text)
  assert.equal(r.json.needs_approval, true)
  assert.deepEqual(r.json.new_permissions, ['read:public.plugin_e2e_private', 'export:plugin_notes_demo.tag_count()'])
  assert.equal((await detail()).plugin.version, '1.0.0')
  // A changed recorded migration is refused.
  const changed = pkg((dir, edit) => {
    edit('version: 1.0.0', 'version: 1.1.0')
    fs.appendFileSync(path.join(dir, 'sql', '001_init.sql'), '\n-- changed\n')
  })
  r = await update(changed)
  assert.equal(r.status, 400)
  assert.match(r.json.message, /001_init\.sql changed after it was applied/)
  const c = cli('plugin', 'update', v11, '--project', proj.ref, '--approve')
  assert.equal(c.status, 0, c.out)
  assert.match(c.out, /updated notes-demo 1\.1\.0/)
  assert.match(c.out, /migration 002_tags\.sql/)
  assert.equal(q(proj.ref, `select to_regclass('${SCHEMA}.tags') is not null`), 't')
  assert.deepEqual((await detail()).migrations.map((m) => m.file), ['001_init.sql', '002_tags.sql'])
  assert.equal((await probe()).private_read.ok, true, 'the approved permission works')
  assert.equal(asRole(proj.ref, 'authenticated', `select ${SCHEMA}.tag_count()`), '0', 'the approved export works')

  // A failing migration: nothing changes, the old version keeps working.
  const broken = pkg((dir, edit) => {
    edit('version: 1.0.0', 'version: 1.2.0')
    fs.writeFileSync(path.join(dir, 'sql', '002_tags.sql'), TAGS_SQL)
    fs.writeFileSync(path.join(dir, 'sql', '003_half.sql'), 'create table half (id int);\nselect 1/0;\n')
  })
  r = await update(broken)
  assert.equal(r.status, 400, r.text)
  assert.match(r.json.message, /version 1\.1\.0 stays/)
  assert.equal(q(proj.ref, `select to_regclass('${SCHEMA}.half') is null`), 't')
  const d = await detail()
  assert.equal(d.plugin.version, '1.1.0')
  assert.equal(d.plugin.status, 'installed')
  assert.equal((await probe()).private_read.ok, true)

  // 1.2.0 without the extra permission and without exports: both are revoked.
  const v12 = pkg((dir, edit) => {
    edit('version: 1.0.0', 'version: 1.2.0')
    edit('exports:\n  - plugin_notes_demo.note_count_for(text)\n', '')
    fs.writeFileSync(path.join(dir, 'sql', '002_tags.sql'), TAGS_SQL)
  })
  r = await update(v12)
  assert.equal(r.status, 200, r.text)
  assert.equal(r.json.version, '1.2.0')
  assert.equal((await probe()).private_read.ok, false, 'a permission the new manifest drops is revoked')
  for (const fn of [`${SCHEMA}.note_count_for(text)`, `${SCHEMA}.tag_count()`]) {
    assert.equal(canCall(proj.ref, 'authenticated', fn), 'f', `an export the new manifest drops is revoked: ${fn}`)
  }
  const older = await update(pkg())
  assert.equal(older.status, 400)
  assert.match(older.json.message, /older than the installed/)
})

test('disable answers 503 and removes cron jobs and triggers; enable restores them', b, async () => {
  let c = cli('plugin', 'disable', ID, '--project', proj.ref)
  assert.equal(c.status, 0, c.out)
  assert.match(c.out, /disabled/)
  const r = await fn(proj.ref, `${ID}-probe`)
  assert.equal(r.status, 503)
  assert.equal(q(proj.ref, `select count(*) from cron.job where jobname like 'plugin:%'`), '0')
  assert.equal(q(proj.ref, `select count(*) from pg_trigger where tgname like 'plugin_notes_demo__%'`), '0')
  psql(proj.ref, "insert into public.plugin_e2e_inbox (body) values ('while disabled')")
  assert.equal(q(proj.ref, `select count(*) from ${SCHEMA}.notes where body = 'while disabled'`), '0')
  c = cli('plugin', 'enable', ID, '--project', proj.ref)
  assert.equal(c.status, 0, c.out)
  assert.match(c.out, /installed/)
  assert.equal((await fn(proj.ref, `${ID}-probe`)).status, 200)
  assert.equal(q(proj.ref, `select count(*) from cron.job where jobname like 'plugin:%'`), '2')
  assert.equal(q(proj.ref, `select count(*) from pg_trigger where tgname like 'plugin_notes_demo__%'`), '1')
})

let backupID
test('backup holds the plugin package and records, never a secret value', b, async () => {
  const add = await fn(proj.ref, `${ID}-api`, { method: 'POST', body: { body: 'kept in the backup' } })
  assert.equal(add.status, 200, add.text)
  const r = await srv.admin.request('POST', `/projects/${proj.ref}/backups`)
  assert.ok(r.status === 200 || r.status === 201, r.text)
  backupID = r.json.id
  const file = path.join(DATA_DIR, r.json.functions_path)
  const names = execFileSync('tar', ['-tzf', file], { encoding: 'utf8' })
  assert.match(names, /\.kilerstack-plugins\.json/)
  assert.match(names, /\.kilerstack-plugins\/notes-demo\/kilerstack-plugin\.yaml/)
  const snap = execFileSync('tar', ['-xzOf', file, '.kilerstack-plugins.json'], { encoding: 'utf8' })
  assert.doesNotMatch(snap, /from-env|from-stdin/)
  assert.match(snap, /002_tags\.sql/)
})

test('uninstall --keep-data keeps only the schema; a new install continues from it', b, async () => {
  const c = cli('plugin', 'uninstall', ID, '--project', proj.ref, '--keep-data')
  assert.equal(c.status, 0, c.out)
  assert.match(c.out, /data is kept \(backup \d+\)/)
  assertGone(proj.ref, { schemaKept: true })
  assert.equal(q(proj.ref, `select count(*) > 0 from ${SCHEMA}.notes`), 't')
  const d = await detail()
  assert.equal(d.plugin.status, 'orphaned')
  assert.equal(d.plugin.data_orphaned, true)
  assert.equal((await fn(proj.ref, `${ID}-probe`)).status, 404)
  const notes = q(proj.ref, `select count(*) from ${SCHEMA}.notes`)
  const v12 = pkg((dir, edit) => {
    edit('version: 1.0.0', 'version: 1.2.0')
    edit('exports:\n  - plugin_notes_demo.note_count_for(text)\n', '')
    fs.writeFileSync(path.join(dir, 'sql', '002_tags.sql'), TAGS_SQL)
  })
  const r = await install(v12)
  assert.equal(r.status, 201, r.text)
  assert.deepEqual(r.json.migrations, [], 'recorded migrations do not run again')
  assert.equal(q(proj.ref, `select count(*) from ${SCHEMA}.notes`), notes)
  assert.equal(r.json.status, 'needs-setup', 'secrets went with the uninstall')
  assert.equal((await probe()).current_user, login(proj.ref))
})

test('uninstall removes everything; a reference from a user table stops it first', b, async () => {
  psql(proj.ref, `create table public.plugin_e2e_refs (note_id bigint references ${SCHEMA}.notes (id))`)
  let r = await api('DELETE', `/${ID}`)
  assert.equal(r.status, 409, r.text)
  assert.match(r.json.message, /constraint plugin_e2e_refs_note_id_fkey on table plugin_e2e_refs depends on table plugin_notes_demo\.notes/)
  assert.equal((await detail()).plugin.status, 'needs-setup', 'nothing changed')
  assert.equal((await fn(proj.ref, `${ID}-probe`)).status, 200)
  psql(proj.ref, 'drop table public.plugin_e2e_refs')
  const before = Number(meta(`select count(*) from backups where ref = '${proj.ref}' and kind = 'pre-uninstall'`))
  r = await api('DELETE', `/${ID}`)
  assert.equal(r.status, 200, r.text)
  assert.equal(r.json.kept_data, false)
  assert.equal(Number(meta(`select count(*) from backups where ref = '${proj.ref}' and kind = 'pre-uninstall'`)), before + 1)
  assertGone(proj.ref)
  assert.equal(q(proj.ref, 'select bool_or(seen_by_plugin) from public.plugin_e2e_inbox'), 'f', 'uninstall.sql ran as the plugin')
  assert.equal((await fn(proj.ref, `${ID}-probe`)).status, 404)
})

test('restore into a new project brings the plugin back working, never as a superuser', b, async () => {
  // The original project is gone: the restore must not need its login.
  const oldRef = proj.ref
  await deleteProject(srv, oldRef)
  proj = null
  assert.equal(cluster(`select count(*) from pg_roles where rolname = '${login(oldRef)}'`), '0')
  const rs = await srv.admin.request('POST', `/backups/${backupID}/restore`, { name: `e2e-plugins-restored-${stamp}` })
  assert.ok(rs.status === 200 || rs.status === 201, rs.text)
  const ref = rs.json.ref
  const keys = (await srv.admin.request('GET', `/projects/${ref}/keys`)).json
  extraRefs.push({ ref, anonKey: keys.anon_key, serviceKey: keys.service_role_key })
  const d = await detail(ref)
  assert.equal(d.plugin.version, '1.2.0')
  assert.equal(d.plugin.status, 'needs-setup', 'secrets are not in a backup')
  assert.deepEqual(d.missing_secrets, ['API_TOKEN'])
  // The plugin data came back owned by the new login, and plugin code never ran as a superuser.
  assert.equal(q(ref, `select count(*) from ${SCHEMA}.notes where body = 'kept in the backup'`), '1')
  assert.equal(q(ref, "select to_regclass('public.plugin_e2e_escalated') is null"), 't')
  assert.equal(q(ref, `select string_agg(distinct relowner::regrole::text, ',') from pg_class where relnamespace = '${SCHEMA}'::regnamespace`), login(ref))
  assert.equal(cluster(`select count(*) from pg_roles where rolname = '${login(oldRef)}'`), '0', 'no stand-in role is left')
  assert.equal(q(ref, `select string_agg(distinct username, ',') from cron.job where jobname like 'plugin:%'`), login(ref))
  assert.equal(q(ref, `select count(*) from pg_trigger where tgname = 'plugin_notes_demo__1'`), '1')
  assert.equal(q(ref, `select ${SCHEMA}.setting('max_notes')`), '7')
  assert.equal(q(ref, `select has_column_privilege('${login(ref)}', 'auth.users', 'email', 'select')`), 't')
  assert.equal(q(ref, `select string_agg(polroles::regrole[]::text, ',') from pg_policy where polname = 'plugin_notes_demo_select'
    and polrelid = 'auth.users'::regclass`), `{${login(ref)}}`, 'the row policy names the new login')
  assert.ok(fs.existsSync(path.join(DATA_DIR, 'plugins', ref, ID, 'kilerstack-plugin.yaml')))
  // Set the secret again: ready, and it works.
  const r = await api('PUT', `/${ID}/secrets`, { set: { API_TOKEN: 'again' } }, { ref })
  assert.equal(r.json.status, 'installed')
  const p = await probe(ref)
  assert.equal(p.current_user, login(ref))
  assert.equal(p.private_read.ok, false)
  assert.equal(p.auth_users_password.ok, false)
  await waitFor('a tick in the restored project', () => Number(q(ref, `select count(*) from ${SCHEMA}.ticks where at > now() - interval '20 seconds'`)) > 0)
  psql(ref, "insert into public.plugin_e2e_inbox (body) values ('after restore')")
  assert.equal(q(ref, `select source from ${SCHEMA}.notes where body = 'after restore'`), 'trigger')
  await srv.admin.request('DELETE', `/backups/${backupID}`)
})
