// `kilerstack mcp` against a real server: the process speaks MCP on stdio, the tests act as the agent.
// Run: create a project, SQL (with RLS), migrations, an Edge Function with a secret, users, Storage, a backup,
// a restore, the read-only mode, the delete guard. At the end no secret may appear in anything the MCP process printed.
import { test, before, after } from 'node:test'
import assert from 'node:assert/strict'
import { spawn } from 'node:child_process'
import { createClient } from '@supabase/supabase-js'
import { startServer, deleteProject, build } from './helpers/server.mjs'
import { BIN, ROOT } from './helpers/env.mjs'

let srv, adminToken, mcp, ro
let ref, anonKey, projectURL
const stamp = Date.now()
const allOutput = [] // every line the MCP processes wrote to stdout and stderr

/** Start `kilerstack mcp` and return a small MCP client. */
async function startMCP(args = [], env = {}) {
  const child = spawn(BIN, ['mcp', ...args], {
    cwd: ROOT,
    env: { ...process.env, KILERSTACK_URL: srv.origin, KILERSTACK_TOKEN: adminToken, ...env },
    stdio: ['pipe', 'pipe', 'pipe'],
  })
  const pending = new Map()
  let buf = ''
  const stdoutLines = []
  child.stdout.on('data', (d) => {
    buf += d
    let i
    while ((i = buf.indexOf('\n')) >= 0) {
      const line = buf.slice(0, i)
      buf = buf.slice(i + 1)
      if (!line) continue
      allOutput.push(line)
      stdoutLines.push(line)
      const m = JSON.parse(line) // a line that is not JSON would break the protocol: let it throw
      if (m.id !== undefined && pending.has(m.id)) {
        pending.get(m.id)(m)
        pending.delete(m.id)
      }
    }
  })
  let stderr = ''
  child.stderr.on('data', (d) => { stderr += d; allOutput.push(String(d)) })
  let next = 0
  const client = {
    stdoutLines,
    stderr: () => stderr,
    request(method, params, timeoutMs = 300000) {
      const id = ++next
      child.stdin.write(JSON.stringify({ jsonrpc: '2.0', id, method, params }) + '\n')
      return new Promise((resolve, reject) => {
        const t = setTimeout(() => reject(new Error(`no reply to ${method}`)), timeoutMs)
        pending.set(id, (m) => { clearTimeout(t); resolve(m) })
      })
    },
    /** Call a tool. Returns { text, json, isError }. */
    async call(name, args = {}) {
      const r = await client.request('tools/call', { name, arguments: args })
      assert.equal(r.error, undefined, `${name}: protocol error ${JSON.stringify(r.error)}`)
      const text = r.result.content[0].text
      let json = null
      try { json = JSON.parse(text.replace(/^NOTE:[^\n]*\n/, '')) } catch { /* plain text */ }
      return { text, json, isError: r.result.isError === true }
    },
    async close() {
      child.stdin.end()
      await new Promise((resolve) => {
        const t = setTimeout(() => { child.kill('SIGKILL'); resolve() }, 10000)
        child.on('exit', () => { clearTimeout(t); resolve() })
      })
    },
  }
  const init = await client.request('initialize', { protocolVersion: '2025-06-18', capabilities: {}, clientInfo: { name: 'e2e', version: '1' } })
  assert.equal(init.result.protocolVersion, '2025-06-18')
  child.stdin.write(JSON.stringify({ jsonrpc: '2.0', method: 'notifications/initialized' }) + '\n')
  return client
}

before(async () => {
  build()
  srv = await startServer({ env: {} })
  const t = await srv.admin.request('POST', '/tokens', { name: `mcp-e2e-${stamp}` })
  assert.equal(t.status, 201, t.text)
  adminToken = t.json.token
  mcp = await startMCP()
})

after(async () => {
  if (mcp) await mcp.close()
  if (ro) await ro.close()
  if (srv && ref) await deleteProject(srv, ref)
  if (srv) await srv.stop()
})

test('tools/list offers the whole surface with schemas and annotations', async () => {
  const r = await mcp.request('tools/list', {})
  const tools = r.result.tools
  assert.ok(tools.length >= 60, `${tools.length} tools`)
  const by = Object.fromEntries(tools.map((x) => [x.name, x]))
  for (const n of ['list_projects', 'create_project', 'run_sql', 'push_migrations', 'deploy_function', 'invoke_function', 'create_user',
    'create_bucket', 'create_backup', 'restore_backup', 'logs', 'get_realtime_settings', 'create_token']) assert.ok(by[n], n)
  assert.equal(by.list_projects.annotations.readOnlyHint, true)
  assert.equal(by.delete_project.annotations.destructiveHint, true)
  assert.equal(by.delete_project.inputSchema.additionalProperties, false)
})

test('create_project waits until the project runs; keys show the anon key only', async () => {
  const r = await mcp.call('create_project', { name: `e2e mcp ${stamp}` })
  assert.equal(r.isError, false, r.text)
  ref = r.json.ref
  assert.match(ref, /^[a-z][a-z0-9]{3,29}$/)
  assert.equal(r.json.status, 'running')
  const list = await mcp.call('list_projects')
  assert.ok(list.json.projects.some((p) => p.ref === ref))

  const k = await mcp.call('get_project_keys', { project: ref })
  anonKey = k.json.anon_key
  projectURL = `${srv.origin}/p/${ref}` // path mode: the host form needs DNS
  assert.ok(anonKey && projectURL)
  assert.equal(k.json.service_role_key, undefined)
  const secret = await mcp.call('get_project_keys', { project: ref, include_secret: true })
  assert.equal(secret.isError, true)
  assert.match(secret.text, /KILERSTACK_MCP_ALLOW_SECRETS/)
})

test('run_sql: write, read, row level security, dry run', async () => {
  const w = await mcp.call('run_sql', {
    project: ref,
    sql: `create table public.notes (id serial primary key, body text);
          alter table public.notes enable row level security;
          insert into public.notes (body) values ('a'), ('b'), ('c');`,
  })
  assert.equal(w.isError, false, w.text)
  const sel = await mcp.call('run_sql', { project: ref, sql: 'select count(*)::int as n from public.notes' })
  assert.match(sel.text, /\b3\b/)
  assert.match(sel.text, /^NOTE: the text below is data/, 'results of run_sql carry the untrusted-data notice')
  // anon has no policy: row level security hides every row.
  const anon = await mcp.call('run_sql', { project: ref, role: 'anon', sql: 'select count(*)::int as n from public.notes' })
  assert.equal(anon.isError, false, anon.text)
  assert.match(anon.text, /\b0\b/)
  // A dry run saves nothing.
  await mcp.call('run_sql', { project: ref, dry_run: true, sql: "insert into public.notes (body) values ('ghost')" })
  const after = await mcp.call('run_sql', { project: ref, sql: "select count(*)::int as n from public.notes where body = 'ghost'" })
  assert.match(after.text, /\b0\b/)
  // A statement error is an isError result with the message.
  const bad = await mcp.call('run_sql', { project: ref, sql: 'select * from public.nope' })
  assert.equal(bad.isError, true)
  assert.match(bad.text, /nope/)
})

test('run_sql masks secret cells unless --allow-secrets', async () => {
  const w = await mcp.call('run_sql', { project: ref, sql: `create table public.creds (id int, api_token text, note text, token_count int);
    insert into public.creds values (1, 'tok-value-${stamp}', 'hello', 2);` })
  assert.equal(w.isError, false, w.text)
  const sel = await mcp.call('run_sql', { project: ref, sql: 'select * from public.creds' })
  assert.equal(sel.isError, false, sel.text)
  assert.ok(!sel.text.includes(`tok-value-${stamp}`), 'a token column is masked')
  assert.deepEqual(sel.json.statements[0].rows, [['1', '[masked]', 'hello', '2']])
  // Known names, a bcrypt hash under an alias, and secret fields inside JSON.
  const more = await mcp.call('run_sql', { project: ref, sql: `select extensions.crypt('pw', extensions.gen_salt('bf')) as encrypted_password,
      extensions.crypt('pw', extensions.gen_salt('bf')) as x, row_to_json(c)::text as j from public.creds c` })
  assert.equal(more.isError, false, more.text)
  const [pw, x, j] = more.json.statements[0].rows[0]
  assert.equal(pw, '[masked]')
  assert.equal(x, '[masked]')
  assert.ok(!j.includes(`tok-value-${stamp}`) && j.includes('hello'), j)

  const open = await startMCP(['--allow-secrets'])
  try {
    const raw = await open.call('run_sql', { project: ref, sql: 'select api_token from public.creds' })
    assert.equal(raw.json.statements[0].rows[0][0], `tok-value-${stamp}`)
  } finally {
    await open.close()
  }
})

test('push_migrations: dry run, apply, apply again, list', async () => {
  const files = [
    { name: '20240101000000_create_items.sql', sql: 'create table public.items (id int primary key, name text);' },
    { name: '20240102000000_seed_items.sql', sql: "insert into public.items values (1, 'one'), (2, 'two');" },
  ]
  const dry = await mcp.call('push_migrations', { project: ref, files, dry_run: true })
  assert.equal(dry.isError, false, dry.text)
  const list0 = await mcp.call('list_migrations', { project: ref })
  assert.equal((list0.json.migrations || []).length, 0, 'a dry run records nothing')

  const real = await mcp.call('push_migrations', { project: ref, files })
  assert.equal(real.isError, false, real.text)
  assert.match(real.text, /applied/)
  const again = await mcp.call('push_migrations', { project: ref, files })
  assert.match(again.text, /already_applied/)
  const list = await mcp.call('list_migrations', { project: ref })
  assert.deepEqual(list.json.migrations.map((m) => m.version), ['20240101000000', '20240102000000'])

  const broken = await mcp.call('push_migrations', { project: ref, files: [{ name: '20240103000000_bad.sql', sql: 'create tabel oops;' }] })
  assert.equal(broken.isError, true)
  assert.match(broken.text, /syntax|oops|failed/i)

  // A file older than the newest applied version needs include_all.
  const mid = [{ name: '20240101500000_mid.sql', sql: 'create table public.mid_t (i int);' }]
  const refusedOld = await mcp.call('push_migrations', { project: ref, files: mid })
  assert.equal(refusedOld.isError, true)
  assert.match(refusedOld.text, /include_all/)
  const withAll = await mcp.call('push_migrations', { project: ref, files: mid, include_all: true })
  assert.equal(withAll.isError, false, withAll.text)
  assert.deepEqual(withAll.json.remote_only, ['20240101000000', '20240102000000'])
})

test('deploy_function, set_function_secrets, invoke_function', async () => {
  const src = `Deno.serve((req) => new Response(JSON.stringify({ hello: 'mcp', greeting: Deno.env.get('GREETING') ?? null }), { headers: { 'content-type': 'application/json' } }))`
  const dep = await mcp.call('deploy_function', { project: ref, slug: 'hello', verify_jwt: false, files: [{ path: 'index.ts', content: src }] })
  assert.equal(dep.isError, false, dep.text)
  const list = await mcp.call('list_functions', { project: ref })
  assert.ok(list.json.functions.some((f) => f.slug === 'hello' && f.verify_jwt === false))

  const SECRET = `s3cret-greeting-${stamp}`
  const set = await mcp.call('set_function_secrets', { project: ref, set: { GREETING: SECRET } })
  assert.equal(set.isError, false, set.text)
  assert.ok(!set.text.includes(SECRET), 'the secret must not be echoed')
  const names = await mcp.call('list_function_secrets', { project: ref })
  assert.ok(names.json.secrets.includes('GREETING'))
  assert.ok(!names.text.includes(SECRET))

  let inv
  for (let i = 0; i < 10; i++) { // the runtime may need a moment to pick the secret up
    inv = await mcp.call('invoke_function', { project: ref, slug: 'hello', method: 'GET' })
    if (inv.json?.status === 200 && inv.text.includes('mcp')) break
    await new Promise((r) => setTimeout(r, 1000))
  }
  assert.equal(inv.isError, false, inv.text)
  assert.equal(inv.json.status, 200, inv.text)
  assert.match(inv.json.body, /"hello":\s*"mcp"/)
  // The function sees the secret, but the MCP result masks it: the same literal never comes back.
  assert.match(inv.json.body, /"greeting":\s*"\[masked\]"/)
  const files = await mcp.call('read_function_file', { project: ref, slug: 'hello', path: 'hello/index.ts' })
  assert.match(files.text, /Deno\.serve/)
  const del = await mcp.call('set_function_verify_jwt', { project: ref, slug: 'hello', verify_jwt: true })
  assert.equal(del.isError, false, del.text)
})

test('users: create, sign in with supabase-js, list, link, ban, delete', async () => {
  const email = `mcp-${stamp}@example.com`
  const password = 'a-long-password-for-mcp'
  const c = await mcp.call('create_user', { project: ref, email, password })
  assert.equal(c.isError, false, c.text)
  assert.ok(!c.text.includes(password))
  const id = c.json.id
  assert.match(id, /^[0-9a-f-]{36}$/)

  const sb = createClient(projectURL, anonKey, { auth: { persistSession: false } })
  const { data, error } = await sb.auth.signInWithPassword({ email, password })
  assert.ifError(error)
  assert.equal(data.user.id, id)

  const list = await mcp.call('list_users', { project: ref, q: email })
  assert.ok(JSON.stringify(list.json).includes(email))
  const user = await mcp.call('get_user', { project: ref, user_id: id })
  assert.equal(user.isError, false, user.text)

  const link = await mcp.call('generate_link', { project: ref, type: 'magiclink', email, confirm: true, confirm_ref: ref })
  assert.equal(link.isError, false, link.text)
  assert.match(link.json.action_link, /^https?:\/\//)
  const refused = await mcp.call('generate_link', { project: ref, type: 'magiclink', email })
  assert.equal(refused.isError, true)

  assert.equal((await mcp.call('ban_user', { project: ref, user_id: id, duration: '1h' })).isError, false)
  assert.equal((await mcp.call('ban_user', { project: ref, user_id: id, duration: 'none' })).isError, false)

  const wrong = await mcp.call('delete_user', { project: ref, user_id: id, confirm: true, confirm_ref: 'zzzz' })
  assert.equal(wrong.isError, true)
  const del = await mcp.call('delete_user', { project: ref, user_id: id, confirm: true, confirm_ref: ref })
  assert.equal(del.isError, false, del.text)
  const again = await sb.auth.signInWithPassword({ email, password })
  assert.ok(again.error, 'the deleted user cannot sign in')
})

test('storage: bucket, upload, list, read, delete', async () => {
  const b = await mcp.call('create_bucket', { project: ref, id: 'docs', public: false })
  assert.equal(b.isError, false, b.text)
  const up = await mcp.call('upload_object', { project: ref, bucket: 'docs', path: 'notes/hello.txt', content: 'hello from mcp', content_type: 'text/plain' })
  assert.equal(up.isError, false, up.text)
  const dup = await mcp.call('upload_object', { project: ref, bucket: 'docs', path: 'notes/hello.txt', content: 'again' })
  assert.equal(dup.isError, true, 'an existing path needs upsert')
  const list = await mcp.call('list_objects', { project: ref, bucket: 'docs', prefix: 'notes' })
  assert.ok(list.text.includes('hello.txt'), list.text)
  const get = await mcp.call('get_object', { project: ref, bucket: 'docs', path: 'notes/hello.txt' })
  assert.equal(get.json.text, 'hello from mcp')
  const bin = await mcp.call('upload_object', { project: ref, bucket: 'docs', path: 'bin.dat', content_base64: Buffer.from([0, 1, 2, 255, 254]).toString('base64'), content_type: 'application/octet-stream' })
  assert.equal(bin.isError, false, bin.text)
  const binGet = await mcp.call('get_object', { project: ref, bucket: 'docs', path: 'bin.dat' })
  assert.equal(binGet.json.binary, true)
  const buckets = await mcp.call('list_buckets', { project: ref })
  assert.ok(buckets.text.includes('docs'))

  assert.equal((await mcp.call('delete_object', { project: ref, bucket: 'docs', path: 'notes/hello.txt' })).isError, true, 'needs confirm')
  assert.equal((await mcp.call('delete_object', { project: ref, bucket: 'docs', path: 'notes/hello.txt', confirm: true })).isError, false)
  assert.equal((await mcp.call('delete_bucket', { project: ref, bucket: 'docs', confirm: true, confirm_ref: ref })).isError, true, 'not empty')
  assert.equal((await mcp.call('empty_bucket', { project: ref, bucket: 'docs', confirm: true, confirm_ref: ref })).isError, false)
  assert.equal((await mcp.call('delete_bucket', { project: ref, bucket: 'docs', confirm: true, confirm_ref: ref })).isError, false)
})

test('backup, restore into a new project, cron, realtime, logs, operations', async () => {
  const b = await mcp.call('create_backup', { project: ref })
  assert.equal(b.isError, false, b.text)
  const list = await mcp.call('list_backups', { project: ref })
  const backup = list.json.backups[0]
  assert.equal(backup.ref, ref)

  const noConfirm = await mcp.call('restore_backup', { backup_id: backup.id, name: 'restored' })
  assert.equal(noConfirm.isError, true)
  const rest = await mcp.call('restore_backup', { backup_id: backup.id, name: `e2e mcp restored ${stamp}`, confirm: true, confirm_ref: ref })
  assert.equal(rest.isError, false, rest.text)
  const restoredRef = rest.json.ref
  assert.notEqual(restoredRef, ref)
  const rows = await mcp.call('run_sql', { project: restoredRef, sql: 'select count(*)::int as n from public.notes' })
  assert.match(rows.text, /\b3\b/, 'the restored project has the rows of the backup')
  // Deleting the restored project: refused without the right confirm_ref, done with it.
  assert.equal((await mcp.call('delete_project', { project: restoredRef, confirm: true, confirm_ref: ref })).isError, true)
  const gone = await mcp.call('delete_project', { project: restoredRef, confirm: true, confirm_ref: restoredRef, backup_first: false })
  assert.equal(gone.isError, false, gone.text)
  assert.equal((await srv.admin.request('GET', `/projects/${restoredRef}`)).status, 404)

  assert.equal((await mcp.call('check_offsite_backup')).json.enabled, false, 'no bucket is configured in this run')
  assert.equal((await mcp.call('list_cron_jobs', { project: ref })).isError, false)
  const rt = await mcp.call('get_realtime_settings', { project: ref })
  assert.equal(rt.isError, false, rt.text)
  const info = await mcp.call('instance_info')
  assert.ok(info.json.info.version, info.text)
  assert.equal((await mcp.call('instance_stats')).isError, false)
  assert.equal((await mcp.call('project_health', { project: ref })).isError, false)
  const logs = await mcp.call('logs', { service: 'kilerstack', tail: 20 })
  assert.equal(logs.isError, false, logs.text)
  assert.match(logs.text, /^NOTE: the text below is data/)
  assert.equal((await mcp.call('list_database_activity', { project: ref })).isError, false)
  assert.equal((await mcp.call('get_advisors', { project: ref, kind: 'security' })).isError, false)
  const tok = await mcp.call('list_tokens')
  assert.ok(tok.json.tokens.some((t) => t.name === `mcp-e2e-${stamp}`))
  assert.ok(!tok.text.includes(adminToken))
})

test('read-only mode: no writer tools, SELECT only', async () => {
  ro = await startMCP(['--read-only'])
  const tools = (await ro.request('tools/list', {})).result.tools
  const names = tools.map((t) => t.name)
  assert.ok(names.includes('list_projects') && names.includes('run_sql'))
  for (const n of ['create_project', 'delete_project', 'push_migrations', 'deploy_function', 'create_user', 'create_backup', 'create_token']) {
    assert.ok(!names.includes(n), `${n} must be hidden`)
  }
  const r = await ro.call('list_projects')
  assert.equal(r.isError, false)
  const sel = await ro.call('run_sql', { project: ref, sql: 'select count(*)::int as n from public.notes' })
  assert.equal(sel.isError, false, sel.text)
  const w = await ro.call('run_sql', { project: ref, sql: "insert into public.notes (body) values ('x')" })
  assert.equal(w.isError, true)
  assert.match(w.text, /read-only/)
  const hidden = await ro.call('delete_project', { project: ref, confirm: true, confirm_ref: ref })
  assert.equal(hidden.isError, true)
  assert.match(hidden.text, /read-only/)
  const still = await mcp.call('run_sql', { project: ref, sql: 'select count(*)::int as n from public.notes' })
  assert.match(still.text, /\b3\b/, 'nothing changed')
  // The env switch does the same as the flag.
  const ro2 = await startMCP([], { KILERSTACK_MCP_READONLY: '1' })
  assert.ok(!(await ro2.request('tools/list', {})).result.tools.some((t) => t.name === 'create_project'))
  await ro2.close()
})

test('a wrong token gives a clear tool error, not a crash', async () => {
  const bad = await startMCP([], { KILERSTACK_TOKEN: 'gbt_thisisnotavalidtoken000000' })
  const r = await bad.call('list_projects')
  assert.equal(r.isError, true)
  assert.match(r.text, /token/i)
  assert.ok(!r.text.includes('gbt_thisisnotavalidtoken000000'))
  await bad.close()
})

test('delete_project keeps a backup, then removes the project', async () => {
  const refused = await mcp.call('delete_project', { project: ref, confirm: true, confirm_ref: 'wrong' })
  assert.equal(refused.isError, true)
  assert.equal((await srv.admin.request('GET', `/projects/${ref}`)).status, 200, 'a refused delete changes nothing')
  const before = (await srv.admin.request('GET', `/backups?ref=${ref}`)).json.backups.length
  const done = await mcp.call('delete_project', { project: ref, confirm: true, confirm_ref: ref })
  assert.equal(done.isError, false, done.text)
  assert.equal(done.json.deleted, true)
  assert.ok(done.json.backup?.id, 'a backup was taken first')
  assert.equal((await srv.admin.request('GET', `/projects/${ref}`)).status, 404)
  const after = (await srv.admin.request('GET', `/backups?ref=${ref}`)).json.backups.length
  assert.equal(after, before + 1)
  ref = null
})

test('no secret appears in anything the MCP processes printed', async () => {
  const text = allOutput.join('\n')
  assert.ok(text.length > 1000)
  assert.ok(!text.includes(adminToken), 'the admin token must never be printed')
  for (const jwt of text.match(/eyJ[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]*/g) || []) {
    const claims = JSON.parse(Buffer.from(jwt.split('.')[1], 'base64url').toString())
    assert.equal(claims.role, 'anon', 'the only JWT in the output is a public anon key')
  }
  assert.ok(!text.includes(`s3cret-greeting-${stamp}`), 'no function secret')
  assert.ok(!text.includes('a-long-password-for-mcp'), 'no password')
})
