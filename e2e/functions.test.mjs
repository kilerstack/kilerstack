// Edge Functions acceptance test: deploy a supabase/functions tree through the admin API,
// call it with the real supabase-js (functions.invoke) and check verify_jwt, secrets,
// limits, redeploy and delete.
import { test, before, after } from 'node:test'
import assert from 'node:assert/strict'
import crypto from 'node:crypto'
import fs from 'node:fs'
import http from 'node:http'
import os from 'node:os'
import path from 'node:path'
import zlib from 'node:zlib'
import { execFileSync } from 'node:child_process'
import { fileURLToPath } from 'node:url'
import { createClient } from '@supabase/supabase-js'
import { startServer, createProject, deleteProject, psqlReload } from './helpers/server.mjs'
import { HOST, PORT, BASE_DOMAIN, DATA_DIR } from './helpers/env.mjs'

const FIXTURES = path.join(path.dirname(fileURLToPath(import.meta.url)), 'fixtures', 'functions')
const opts = { auth: { persistSession: false, autoRefreshToken: false } }
const stamp = Date.now()
const password = 'Passw0rd!e2e-fn'

// Short limits so the limit tests finish fast. They apply only when this file starts the server.
process.env.KILERSTACK_FN_TIMEOUT_MS ||= '6000'
process.env.KILERSTACK_FN_MEMORY_MB ||= '128'

let srv, proj, token, anon, userClient, userEmail

/** tar.gz of a directory, built with the system tar. */
function pack(dir) {
  return execFileSync('tar', ['-czf', '-', '-C', dir, '.'], { maxBuffer: 64 << 20 })
}

async function api(method, p, { body, headers = {} } = {}) {
  const res = await fetch(`${srv.origin}/api/admin/projects/${proj.ref}${p}`, {
    method,
    headers: { authorization: `Bearer ${token}`, ...headers },
    body,
  })
  const text = await res.text()
  let json = null
  try { json = JSON.parse(text) } catch { /* not JSON */ }
  return { status: res.status, json, text, headers: res.headers }
}

const deploy = (buf, query = '') =>
  api('POST', `/functions${query}`, { body: buf, headers: { 'content-type': 'application/gzip' } })

const fnUrl = (slug) => `${proj.url}/functions/v1/${slug}`

/** Minimal tar writer for crafted archives (path traversal, links). */
function tarBuf(entries) {
  const blocks = []
  for (const e of entries) {
    const data = Buffer.from(e.data ?? '')
    const h = Buffer.alloc(512)
    h.write(e.name, 0, 100)
    h.write('0000644\0', 100)
    h.write('0000000\0', 108)
    h.write('0000000\0', 116)
    h.write(data.length.toString(8).padStart(11, '0') + '\0', 124)
    h.write('00000000000\0', 136)
    h.write('        ', 148)
    h.write(e.type ?? '0', 156)
    if (e.link) h.write(e.link, 157, 100)
    h.write('ustar\0' + '00', 257)
    let sum = 0
    for (const b of h) sum += b
    h.write(sum.toString(8).padStart(6, '0') + '\0 ', 148)
    blocks.push(h, data, Buffer.alloc((512 - (data.length % 512)) % 512))
  }
  blocks.push(Buffer.alloc(1024))
  return zlib.gzipSync(Buffer.concat(blocks))
}

function signJWT(secret, claims) {
  const b64 = (o) => Buffer.from(JSON.stringify(o)).toString('base64url')
  const head = b64({ alg: 'HS256', typ: 'JWT' })
  const body = b64(claims)
  const sig = crypto.createHmac('sha256', secret).update(`${head}.${body}`).digest('base64url')
  return `${head}.${body}.${sig}`
}

before(async () => {
  srv = await startServer()
  proj = await createProject(srv, `e2e-functions-${stamp}`)
  const t = await srv.admin.request('POST', '/tokens', { name: `e2e-functions-${stamp}` })
  assert.equal(t.status, 201, t.text)
  token = t.json.token

  await psqlReload(proj.ref, `
    create table public.fn_items (id int primary key, label text not null);
    insert into public.fn_items values (1, 'first'), (2, 'second');
    grant all on public.fn_items to service_role;
  `)
  anon = createClient(proj.url, proj.anonKey, opts)
  userClient = createClient(proj.url, proj.anonKey, opts)
  userEmail = `fn-${stamp}@example.com`
  const { error } = await userClient.auth.signUp({ email: userEmail, password })
  assert.ifError(error)
})

after(async () => {
  if (srv && proj) await deleteProject(srv, proj.ref)
  if (srv) {
    await srv.admin.request('GET', '/tokens').then(async (r) => {
      for (const tk of r.json?.tokens ?? []) {
        if (tk.name === `e2e-functions-${stamp}`) await srv.admin.request('DELETE', `/tokens/${tk.id}`)
      }
    }).catch(() => {})
    await srv.stop()
  }
})

test('deploy: tar.gz of supabase/functions, verify_jwt per function', async () => {
  const r = await deploy(pack(FIXTURES), '?no_verify_jwt=open')
  assert.equal(r.status, 200, r.text)
  const slugs = r.json.deployed.map((f) => f.slug).sort()
  assert.deepEqual(slugs, ['crash', 'echo', 'hello', 'hog', 'open', 'secret', 'selfcall', 'slow'])
  const byslug = Object.fromEntries(r.json.functions.map((f) => [f.slug, f]))
  assert.equal(byslug.open.verify_jwt, false)
  assert.equal(byslug.hello.verify_jwt, true)
  assert.equal(byslug.hello.version, 1)
  // the admin API reports the public URL (host mode here, because the e2e server has a base domain)
  assert.match(byslug.hello.url, new RegExp(`^http://${proj.ref}\\.${BASE_DOMAIN}/functions/v1/hello$`))

  const l = await api('GET', '/functions')
  assert.equal(l.status, 200)
  assert.equal(l.json.functions.length, 8)
  // files use the supabase/functions layout on disk
  const dir = path.join(DATA_DIR, 'functions', proj.ref)
  assert.ok(fs.existsSync(path.join(dir, 'hello', 'index.ts')))
  assert.ok(fs.existsSync(path.join(dir, '_shared', 'cors.ts')))
  assert.ok(fs.existsSync(path.join(dir, 'deno.json')))
})

test('functions.invoke returns 200 and JSON (supabase-js, _shared import)', async () => {
  const { data, error } = await anon.functions.invoke('hello', { body: { name: 'Ada' } })
  assert.ifError(error)
  assert.deepEqual(data, { message: 'hello Ada', version: 1 })
})

test('CORS: the gateway answers preflight; function CORS headers are replaced', async () => {
  const pre = await fetch(fnUrl('hello'), {
    method: 'OPTIONS',
    headers: {
      origin: 'https://app.example',
      'access-control-request-method': 'POST',
      'access-control-request-headers': 'authorization, x-client-info, apikey, content-type',
    },
  })
  assert.equal(pre.status, 204)
  assert.equal(pre.headers.get('access-control-allow-origin'), '*')
  const res = await fetch(fnUrl('hello'), { method: 'POST', headers: { apikey: proj.anonKey, origin: 'https://app.example' } })
  assert.equal(res.status, 200)
  assert.equal(res.headers.get('access-control-allow-origin'), '*')
})

test('secrets: set, read inside the function, never listed with values, delete', async () => {
  let r = await api('PUT', '/functions/secrets', {
    body: JSON.stringify({ set: { E2E_SECRET: 'top-secret-value' } }),
    headers: { 'content-type': 'application/json' },
  })
  assert.equal(r.status, 204, r.text)

  let inv = await anon.functions.invoke('secret')
  assert.ifError(inv.error)
  assert.equal(inv.data.value, 'top-secret-value')
  assert.deepEqual([inv.data.has_url, inv.data.has_anon, inv.data.has_service, inv.data.has_db_url], [true, true, true, true])
  // secrets are never written to disk
  assert.ok(!fs.existsSync(path.join(DATA_DIR, 'functions', proj.ref, '.env.json')))

  r = await api('GET', '/functions/secrets')
  assert.deepEqual(r.json.secrets, ['E2E_SECRET'])
  assert.ok(!r.text.includes('top-secret-value'))

  r = await api('PUT', '/functions/secrets', {
    body: JSON.stringify({ set: { SUPABASE_URL: 'http://evil' } }),
    headers: { 'content-type': 'application/json' },
  })
  assert.equal(r.status, 400)

  r = await api('PUT', '/functions/secrets', {
    body: JSON.stringify({ set: { BIG: 'x'.repeat(40000) } }),
    headers: { 'content-type': 'application/json' },
  })
  assert.equal(r.status, 400)

  r = await api('PUT', '/functions/secrets', {
    body: JSON.stringify({ delete: ['E2E_SECRET'] }),
    headers: { 'content-type': 'application/json' },
  })
  assert.equal(r.status, 204)
  inv = await anon.functions.invoke('secret')
  assert.equal(inv.data.value, null)
})

test('function calls its own project through SUPABASE_URL with supabase-js', async () => {
  const { data, error } = await userClient.functions.invoke('selfcall')
  assert.ifError(error)
  assert.equal(data.user_error, null)
  assert.equal(data.user_email, userEmail)
  assert.equal(data.rows_error, null)
  assert.deepEqual(data.rows, [{ id: 1, label: 'first' }, { id: 2, label: 'second' }])
})

test('verify_jwt=true: no key 401, bad token 401, foreign secret 401, anon key and user token pass', async () => {
  let r = await fetch(fnUrl('hello'), { method: 'POST' })
  assert.equal(r.status, 401)
  assert.equal((await r.json()).message, 'Missing authorization header')

  r = await fetch(fnUrl('hello'), { method: 'POST', headers: { authorization: 'Bearer not-a-jwt' } })
  assert.equal(r.status, 401)
  assert.equal((await r.json()).message, 'Invalid JWT')

  const forged = signJWT('x'.repeat(40), { role: 'service_role', exp: Math.floor(Date.now() / 1000) + 3600 })
  r = await fetch(fnUrl('hello'), { method: 'POST', headers: { authorization: `Bearer ${forged}`, apikey: forged } })
  assert.equal(r.status, 401)

  const expired = signJWT(proj.jwtSecret, { role: 'anon', exp: Math.floor(Date.now() / 1000) - 60 })
  r = await fetch(fnUrl('hello'), { method: 'POST', headers: { authorization: `Bearer ${expired}` } })
  assert.equal(r.status, 401)

  r = await fetch(fnUrl('hello'), { method: 'POST', headers: { authorization: `Bearer ${proj.anonKey}` } })
  assert.equal(r.status, 200)
  // only the apikey header: it acts as the bearer token, like on the other routes
  r = await fetch(fnUrl('hello'), { method: 'POST', headers: { apikey: proj.anonKey } })
  assert.equal(r.status, 200)
  const { data: sess } = await userClient.auth.getSession()
  r = await fetch(fnUrl('hello'), { method: 'POST', headers: { authorization: `Bearer ${sess.session.access_token}` } })
  assert.equal(r.status, 200)
})

test('verify_jwt=false: works without any key', async () => {
  const r = await fetch(fnUrl('open'))
  assert.equal(r.status, 200)
  assert.deepEqual(await r.json(), { open: true })
})

/** Raw GET that keeps the path as written (fetch would normalize dot segments away). */
function rawGet(rawPath, headers = {}) {
  return new Promise((resolve, reject) => {
    const req = http.request({ host: HOST, port: PORT, path: rawPath, method: 'GET', headers: { host: `${proj.ref}.${BASE_DOMAIN}`, ...headers } },
      (res) => { let b = ''; res.on('data', (d) => { b += d }); res.on('end', () => resolve({ status: res.statusCode, body: b })) })
    req.on('error', reject)
    req.end()
  })
}

test('dot segments cannot reach another function or project (verify_jwt bypass)', async () => {
  // Control: the guarded function needs a key, the open one does not.
  assert.equal((await rawGet('/functions/v1/hello')).status, 401)
  assert.equal((await rawGet('/functions/v1/open')).status, 200)
  const attacks = [
    '/functions/v1/open/../hello',
    '/functions/v1/open/%2e%2e/hello',
    '/functions/v1/open/%2E%2E/hello',
    '/functions/v1/open/.%2e/hello',
    '/functions/v1/open/..%2fhello',
    '/functions/v1/open/..%5chello',
    `/functions/v1/open/../../${proj.ref}/hello`,
    `/functions/v1/open/%2e%2e/%2e%2e/${proj.ref}/hello`,
    '/functions/v1/open/./x',
  ]
  for (const a of attacks) {
    const r = await rawGet(a)
    assert.ok(r.status === 400 || r.status === 404, `${a} -> ${r.status} ${r.body}`)
  }
  // Ordinary deep paths still work.
  const ok = await rawGet('/functions/v1/open/a/b..c/%252e%252e/d')
  assert.equal(ok.status, 200, ok.body)
})

test('PATCH toggles verify_jwt', async () => {
  let r = await api('PATCH', '/functions/hello', {
    body: JSON.stringify({ verify_jwt: false }),
    headers: { 'content-type': 'application/json' },
  })
  assert.equal(r.status, 200, r.text)
  assert.equal(r.json.verify_jwt, false)
  await new Promise((res) => setTimeout(res, 2200)) // gateway caches function rows for 2 s at most (dropped on PATCH)
  assert.equal((await fetch(fnUrl('hello'), { method: 'POST' })).status, 200)
  r = await api('PATCH', '/functions/hello', {
    body: JSON.stringify({ verify_jwt: true }),
    headers: { 'content-type': 'application/json' },
  })
  assert.equal(r.status, 200)
  assert.equal((await fetch(fnUrl('hello'), { method: 'POST' })).status, 401)
  r = await api('PATCH', '/functions/nope', {
    body: JSON.stringify({ verify_jwt: true }),
    headers: { 'content-type': 'application/json' },
  })
  assert.equal(r.status, 404)
})

test('request reaches the function with path, query, body; kilerstack headers are stripped', async () => {
  const res = await fetch(`${fnUrl('echo')}/a/b%20c?x=1&y=2`, {
    method: 'PUT',
    headers: { authorization: `Bearer ${proj.anonKey}`, 'x-gb-version': 'spoof', 'content-type': 'text/plain' },
    body: 'payload',
  })
  assert.equal(res.status, 200)
  const j = await res.json()
  assert.equal(j.method, 'PUT')
  assert.equal(j.path, '/echo/a/b%20c')
  assert.equal(j.query, '?x=1&y=2')
  assert.equal(j.body, 'payload')
  assert.deepEqual(j.gb_headers, [])
})

test('host mode works too', async () => {
  const status = await new Promise((resolve, reject) => {
    const req = http.request(
      { host: HOST, port: PORT, path: '/functions/v1/hello', method: 'POST', headers: { host: `${proj.ref}.${BASE_DOMAIN}`, apikey: proj.anonKey } },
      (res) => { res.resume(); res.on('end', () => resolve(res.statusCode)) },
    )
    req.on('error', reject)
    req.end()
  })
  assert.equal(status, 200)
})

test('unknown function: 404; throwing function: 5xx with a message', async (t) => {
  let r = await fetch(fnUrl('nope'), { headers: { apikey: proj.anonKey } })
  assert.equal(r.status, 404)
  r = await fetch(fnUrl('crash'), { headers: { apikey: proj.anonKey } })
  t.diagnostic(`crash: ${r.status} ${await r.clone().text()}`)
  assert.ok(r.status >= 500 && r.status < 600, `crash status ${r.status}`)
  const { error } = await anon.functions.invoke('crash')
  assert.ok(error, 'invoke reports an error')
})

test('limits: wall clock timeout and memory limit stop a function, the runtime survives', async (t) => {
  if (!srv.started) return t.skip('server was already running; its limits are unknown')
  const t0 = Date.now()
  let r = await fetch(fnUrl('slow'), { headers: { apikey: proj.anonKey } })
  t.diagnostic(`slow: ${r.status} ${await r.clone().text()} after ${Date.now() - t0} ms`)
  assert.ok(r.status >= 500, `slow status ${r.status}`)
  assert.ok(Date.now() - t0 < 20000, `slow took ${Date.now() - t0} ms`)

  r = await fetch(fnUrl('hog'), { headers: { apikey: proj.anonKey } })
  t.diagnostic(`hog: ${r.status} ${await r.clone().text()}`)
  assert.ok(r.status >= 500, `hog status ${r.status}`)

  const { data, error } = await anon.functions.invoke('hello')
  assert.ifError(error)
  assert.equal(data.message, 'hello world')
})

test('redeploy: new code is live at once, version counts up', async () => {
  const tmp = fs.mkdtempSync(path.join(os.tmpdir(), 'gb-fn-'))
  try {
    fs.cpSync(FIXTURES, tmp, { recursive: true })
    const f = path.join(tmp, 'hello', 'index.ts')
    fs.writeFileSync(f, fs.readFileSync(f, 'utf8').replace('version: 1', 'version: 2'))
    const r = await deploy(pack(tmp), '?only=hello&no_verify_jwt=open')
    assert.equal(r.status, 200, r.text)
    assert.deepEqual(r.json.deployed.map((x) => [x.slug, x.version]), [['hello', 2]])
    const { data, error } = await anon.functions.invoke('hello', { body: { name: 'Bo' } })
    assert.ifError(error)
    assert.deepEqual(data, { message: 'hello Bo', version: 2 })
  } finally {
    fs.rmSync(tmp, { recursive: true, force: true })
  }
})

test('bad archives are refused', async () => {
  let r = await deploy(Buffer.from('not a gzip'))
  assert.equal(r.status, 400)
  r = await deploy(tarBuf([{ name: '../evil/index.ts', data: 'x' }]))
  assert.equal(r.status, 400)
  r = await deploy(tarBuf([{ name: '/abs/index.ts', data: 'x' }]))
  assert.equal(r.status, 400)
  r = await deploy(tarBuf([{ name: 'a/index.ts', data: 'x' }, { name: 'a/link', type: '2', link: '/etc/passwd' }]))
  assert.equal(r.status, 400)
  r = await deploy(tarBuf([{ name: 'readme.md', data: 'no function here' }]))
  assert.equal(r.status, 400)
  r = await deploy(tarBuf([{ name: 'bad.name/index.ts', data: 'x' }]))
  assert.equal(r.status, 400)
  r = await api('POST', '/functions', { body: Buffer.from('x') })
  assert.equal(r.status, 400)
  // nothing from the refused archives was installed
  const l = await api('GET', '/functions')
  assert.equal(l.json.functions.length, 8)
  assert.ok(!fs.existsSync(path.join(DATA_DIR, 'functions', 'evil')))
})

test('CLI: kilerstack functions deploy (directory layout and single <slug>.ts files)', async () => {
  const bin = path.join(path.dirname(fileURLToPath(import.meta.url)), '..', 'bin', 'kilerstack')
  const env = { ...process.env, KILERSTACK_URL: srv.origin, KILERSTACK_TOKEN: token }
  const tmp = fs.mkdtempSync(path.join(os.tmpdir(), 'gb-cli-fn-'))
  try {
    fs.writeFileSync(path.join(tmp, 'cli-one.ts'), "Deno.serve(() => new Response(JSON.stringify({ cli: 'one' }), { headers: { 'content-type': 'application/json' } }))\n")
    const out = execFileSync(bin, ['functions', 'deploy', proj.ref, tmp, '--no-verify-jwt', 'cli-one'], { env, encoding: 'utf8' })
    assert.match(out, /deployed cli-one/)
    const list = execFileSync(bin, ['functions', 'list', proj.ref, '--json'], { env, encoding: 'utf8' })
    assert.ok(JSON.parse(list).functions.some((f) => f.slug === 'cli-one' && f.verify_jwt === false))
    const r = await fetch(fnUrl('cli-one'))
    assert.equal(r.status, 200)
    assert.deepEqual(await r.json(), { cli: 'one' })
    // a wrong layout names the expected one
    const empty = fs.mkdtempSync(path.join(os.tmpdir(), 'gb-cli-empty-'))
    try {
      assert.throws(() => execFileSync(bin, ['functions', 'deploy', proj.ref, empty], { env, encoding: 'utf8', stdio: 'pipe' }), /index\.ts/)
    } finally { fs.rmSync(empty, { recursive: true, force: true }) }
  } finally {
    fs.rmSync(tmp, { recursive: true, force: true })
    await api('DELETE', '/functions/cli-one')
  }
})

test('admin API needs authentication', async () => {
  const res = await fetch(`${srv.origin}/api/admin/projects/${proj.ref}/functions`)
  assert.equal(res.status, 401)
})

test('delete: function disappears, prune removes functions that left the tree', async () => {
  let r = await api('DELETE', '/functions/open')
  assert.equal(r.status, 204)
  assert.ok(!fs.existsSync(path.join(DATA_DIR, 'functions', proj.ref, 'open')))
  await new Promise((res) => setTimeout(res, 100))
  assert.equal((await fetch(fnUrl('open'))).status, 404)
  r = await api('DELETE', '/functions/open')
  assert.equal(r.status, 404)

  const tmp = fs.mkdtempSync(path.join(os.tmpdir(), 'gb-fn-'))
  try {
    fs.cpSync(path.join(FIXTURES, 'hello'), path.join(tmp, 'hello'), { recursive: true })
    fs.cpSync(path.join(FIXTURES, '_shared'), path.join(tmp, '_shared'), { recursive: true })
    r = await deploy(pack(tmp), '?prune=true')
    assert.equal(r.status, 200, r.text)
    assert.deepEqual(r.json.functions.map((f) => f.slug), ['hello'])
    assert.ok(!fs.existsSync(path.join(DATA_DIR, 'functions', proj.ref, 'echo')))
  } finally {
    fs.rmSync(tmp, { recursive: true, force: true })
  }
})

test('project delete removes the function files', async () => {
  const ref = proj.ref
  const dir = path.join(DATA_DIR, 'functions', ref)
  assert.ok(fs.existsSync(dir))
  await deleteProject(srv, ref)
  proj = null
  assert.ok(!fs.existsSync(dir))
})
