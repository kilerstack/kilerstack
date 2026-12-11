// Isolated functions, function lists on secrets and the per-function network list
// (docs/plugins.md, Phase 0).
//
// Runs in both modes (KILERSTACK_FUNCTIONS=container, the default, and =builtin).
// The network list works only in builtin mode; container mode must refuse it.
import { test, before, after } from 'node:test'
import assert from 'node:assert/strict'
import http from 'node:http'
import crypto from 'node:crypto'
import path from 'node:path'
import { execFileSync, spawnSync } from 'node:child_process'
import { fileURLToPath } from 'node:url'
import { startServer, createProject, deleteProject } from './helpers/server.mjs'
import { INSTANCE, PREFIX, DATA_DIR, BIN, ORIGIN } from './helpers/env.mjs'
import fs from 'node:fs'

const FIXTURES = path.join(path.dirname(fileURLToPath(import.meta.url)), 'fixtures', 'functions-isolation')
const BUILTIN = process.env.KILERSTACK_FUNCTIONS === 'builtin'
const stamp = Date.now()
// Variables the runtime itself sets (builtin: Deno settings; edge-runtime: SB_EXECUTION_ID).
const RUNTIME_VARS = /^(DENO_.*|HOME|NO_COLOR|SB_EXECUTION_ID)$/

let srv, proj, token
const extraRefs = [] // restored projects

const api = (method, p, body) =>
  fetch(`${srv.origin}/api/admin/projects/${proj.ref}${p}`, {
    method,
    headers: { authorization: `Bearer ${token}`, ...(body === undefined ? {} : { 'content-type': 'application/json' }) },
    body: body === undefined ? undefined : JSON.stringify(body),
  })
const call = (slug, tail = '') => fetch(`${proj.url}/functions/v1/${slug}${tail}`, { headers: { apikey: proj.anonKey } })
const envOf = async (slug) => {
  const r = await call(slug)
  assert.equal(r.status, 200, `${slug}: ${await r.clone().text()}`)
  return (await r.json()).env
}
const deploy = async (query = '') => {
  const tar = execFileSync('tar', ['-czf', '-', '-C', FIXTURES, '.'], { maxBuffer: 64 << 20 })
  const r = await fetch(`${srv.origin}/api/admin/projects/${proj.ref}/functions${query}`, {
    method: 'POST', headers: { authorization: `Bearer ${token}`, 'content-type': 'application/gzip' }, body: tar,
  })
  const text = await r.text()
  assert.equal(r.status, 200, text)
  return JSON.parse(text)
}
const setSecrets = async (body, status = 204) => {
  const r = await api('PUT', '/functions/secrets', body)
  assert.equal(r.status, status, await r.text())
  return r
}
const patch = async (slug, body, status = 200) => {
  const r = await api('PATCH', `/functions/${slug}`, body)
  const text = await r.text()
  assert.equal(r.status, status, text)
  return text ? JSON.parse(text) : null
}

before(async () => {
  srv = await startServer()
  proj = await createProject(srv, `e2e-fniso-${stamp}`)
  const t = await srv.admin.request('POST', '/tokens', { name: `e2e-fniso-${stamp}` })
  assert.equal(t.status, 201, t.text)
  token = t.json.token
  await deploy()
})

after(async () => {
  if (srv) for (const ref of extraRefs) await deleteProject(srv, ref).catch(() => {})
  if (srv && proj) await deleteProject(srv, proj.ref)
  if (srv) {
    await srv.admin.request('GET', '/tokens').then(async (r) => {
      for (const tk of r.json?.tokens ?? []) if (tk.name === `e2e-fniso-${stamp}`) await srv.admin.request('DELETE', `/tokens/${tk.id}`)
    }).catch(() => {})
    await srv.stop()
  }
})

test('deploy gives every function the default settings', async () => {
  const { functions } = await (await api('GET', '/functions')).json()
  for (const f of functions) {
    assert.equal(f.isolated, false, f.slug)
    assert.equal(f.net_allow, null, f.slug)
  }
})

test('secrets: input checks', async () => {
  await setSecrets({ set: { X_KEY: 'x' }, functions: [] }, 400)
  await setSecrets({ set: { X_KEY: 'x' }, functions: ['../plain'] }, 400)
  await setSecrets({ set: { X_KEY: 'x' }, functions: 'plain' }, 400)
  await setSecrets({ delete: ['X_KEY'], functions: ['plain'] }, 400)
  await patch('plain', {}, 400)
  await patch('nosuchfn', { isolated: true }, 404)
})

test('a normal function sees what it saw before; scoped secrets stay with their functions', async () => {
  await setSecrets({ set: { GLOBAL_KEY: 'g' } })
  await setSecrets({ set: { ISO_KEY: 'i' }, functions: ['iso'] })
  await setSecrets({ set: { ISO2_KEY: 'j' }, functions: ['iso2'] })
  await setSecrets({ set: { PLAIN_ONLY: 'p' }, functions: ['plain'] })
  const env = await envOf('plain')
  assert.equal(env.GLOBAL_KEY, 'g')
  assert.equal(env.PLAIN_ONLY, 'p', 'a list may name a normal function')
  assert.equal(env.SUPABASE_ANON_KEY, proj.anonKey)
  assert.equal(env.SUPABASE_SERVICE_ROLE_KEY, proj.serviceKey)
  assert.match(env.SUPABASE_DB_URL, /^postgresql:\/\//)
  assert.match(env.SUPABASE_URL, new RegExp(`/p/${proj.ref}$`))
  assert.equal(env.ISO_KEY, undefined, 'a scoped secret is invisible to other functions')
  assert.equal(env.ISO2_KEY, undefined)
  // Not isolated yet: iso sees the project secrets and its own.
  const before = await envOf('iso')
  assert.equal(before.GLOBAL_KEY, 'g')
  assert.equal(before.ISO_KEY, 'i')
  assert.equal(before.PLAIN_ONLY, undefined)

  const list = await (await api('GET', '/functions/secrets')).json()
  assert.deepEqual(list.scoped, { ISO_KEY: ['iso'], ISO2_KEY: ['iso2'], PLAIN_ONLY: ['plain'] })
  const meta = await (await api('GET', '/functions/secrets/meta')).json()
  assert.deepEqual(meta.secrets.find((s) => s.name === 'ISO_KEY').functions, ['iso'])
})

test('an isolated function sees only SUPABASE_URL, the anon key and its own secrets', async () => {
  const f = await patch('iso', { isolated: true })
  assert.equal(f.isolated, true)
  // Builtin mode: an isolated function always has a network list ([] when none was given).
  assert.deepEqual(f.net_allow, BUILTIN ? [] : null)
  await patch('iso2', { isolated: true })
  const env = await envOf('iso')
  assert.deepEqual(Object.keys(env).filter((k) => !RUNTIME_VARS.test(k)).sort(),
    ['ISO_KEY', 'SUPABASE_ANON_KEY', 'SUPABASE_URL'], JSON.stringify(Object.keys(env)))
  assert.equal(env.ISO_KEY, 'i')
  assert.equal(env.SUPABASE_ANON_KEY, proj.anonKey)
  assert.equal(env.SUPABASE_SERVICE_ROLE_KEY, undefined)
  assert.equal(env.SUPABASE_DB_URL, undefined)
  assert.equal(env.GLOBAL_KEY, undefined)
  assert.equal(env.ISO2_KEY, undefined, 'another function\'s secret')
  // The normal function is unchanged.
  assert.equal((await envOf('plain')).SUPABASE_SERVICE_ROLE_KEY, proj.serviceKey)
})

test('a missing assigned secret does not stop an isolated function', async () => {
  await setSecrets({ delete: ['ISO2_KEY'] })
  const env = await envOf('iso2')
  assert.equal(env.ISO2_KEY, undefined)
  assert.equal(env.SUPABASE_ANON_KEY, proj.anonKey)
})

test('replacing a value keeps the list; null makes a secret project-wide again', async () => {
  await setSecrets({ set: { ISO_KEY: 'i2' } })
  assert.equal((await envOf('iso')).ISO_KEY, 'i2')
  assert.equal((await envOf('plain')).ISO_KEY, undefined)
  await setSecrets({ set: { ISO_KEY: 'i3' }, functions: null })
  assert.equal((await envOf('plain')).ISO_KEY, 'i3')
  assert.equal((await envOf('iso')).ISO_KEY, undefined, 'an isolated function never sees a project-wide secret')
  await setSecrets({ set: { ISO_KEY: 'i' }, functions: ['iso'] })
  assert.equal((await envOf('iso')).ISO_KEY, 'i')
})

test('a redeploy keeps the settings; turning isolation off gives the full env back', async () => {
  await deploy()
  const { functions } = await (await api('GET', '/functions')).json()
  assert.equal(functions.find((f) => f.slug === 'iso').isolated, true)
  assert.equal(functions.find((f) => f.slug === 'plain').isolated, false)
  assert.equal((await envOf('iso')).SUPABASE_SERVICE_ROLE_KEY, undefined)
  await patch('iso2', { isolated: false, ...(BUILTIN ? { net_allow: null } : {}) })
  assert.equal((await envOf('iso2')).SUPABASE_SERVICE_ROLE_KEY, proj.serviceKey)
})

test('CLI: functions config and functions secrets', async () => {
  const cli = (...args) => {
    const r = spawnSync(BIN, args, { env: { ...process.env, KILERSTACK_URL: ORIGIN, KILERSTACK_TOKEN: token }, encoding: 'utf8' })
    return { status: r.status, out: `${r.stdout}${r.stderr}` }
  }
  let r = cli('functions', 'config', proj.ref, 'iso2', '--isolated', '--json')
  assert.equal(r.status, 0, r.out)
  assert.equal(JSON.parse(r.out).isolated, true)
  r = cli('functions', 'secrets', 'set', proj.ref, 'CLI_KEY=c1', '--functions', 'iso2')
  assert.equal(r.status, 0, r.out)
  assert.equal((await envOf('iso2')).CLI_KEY, 'c1')
  assert.equal((await envOf('plain')).CLI_KEY, undefined)
  r = cli('functions', 'secrets', 'list', proj.ref)
  assert.match(r.out, /CLI_KEY \(only iso2\)/)
  r = cli('functions', 'config', proj.ref, 'iso2', '--net', 'api.example.com')
  if (BUILTIN) {
    assert.equal(r.status, 0, r.out)
    assert.match(r.out, /isolated=true net=api\.example\.com/)
  } else {
    assert.notEqual(r.status, 0)
    assert.match(r.out, /builtin/)
  }
  r = cli('functions', 'list', proj.ref)
  assert.match(r.out, /iso2 .* isolated/)
  r = cli('functions', 'secrets', 'unset', proj.ref, 'CLI_KEY')
  assert.equal(r.status, 0, r.out)
  r = cli('functions', 'config', proj.ref, 'iso2', '--isolated=false', ...(BUILTIN ? ['--net', 'any'] : []))
  assert.equal(r.status, 0, r.out)
  assert.match(r.out, /isolated=false net=any host/)
})

// ---- network list ----

const DENIED = /^(NotCapable|PermissionDenied)$/ // Deno 2 names a missing permission NotCapable
const fetchVia = async (slug, query) => {
  const r = await call(slug, `?${new URLSearchParams(query)}`)
  assert.equal(r.status, 200, await r.clone().text())
  return r.json()
}

test('net_allow: input checks', async () => {
  for (const bad of [['*.example.com'], ['https://a.com'], ['a.com/x'], ['a.com:99999'], 'a.com', [1]]) {
    await patch('net', { net_allow: bad }, 400)
  }
  if (!BUILTIN) {
    // The container runtime cannot limit one function's network: refused.
    await patch('net', { net_allow: ['api.example.com'] }, 400)
    await patch('net', { net_allow: [] }, 400)
    await patch('net', { isolated: true, net_allow: [] }, 400)
    const f = await patch('net', { net_allow: null })
    assert.equal(f.net_allow, null)
    return
  }
  await patch('net', { isolated: true, net_allow: null }, 400) // an isolated function needs a list
  const f = await patch('net', { net_allow: ['API.example.com', 'api.example.com', '10.0.0.1:8080'] })
  assert.deepEqual(f.net_allow, ['api.example.com', '10.0.0.1:8080'])
  assert.equal((await patch('net', { net_allow: null })).net_allow, null)
})

test('builtin: a function reaches only the hosts on its list', { skip: !BUILTIN && 'builtin runtime only' }, async () => {
  const listener = http.createServer((req, res) => res.end('hi'))
  await new Promise((r) => listener.listen(0, '0.0.0.0', r))
  try {
    const self = new URL((await envOf('plain')).SUPABASE_URL)
    const allowed = `${self.hostname}:${listener.address().port}`
    const target = `http://${allowed}/`
    // No list: any host, as before.
    assert.equal((await fetchVia('net', { url: target })).status, 200)
    // A list: that host only. The change replaces the running worker at once.
    await patch('net', { net_allow: [allowed] })
    assert.equal((await fetchVia('net', { url: target })).status, 200)
    assert.match((await fetchVia('net', { url: 'https://example.com/' })).error, DENIED)
    assert.match((await fetchVia('net', { self: '1' })).error, DENIED, 'a normal function gets no implicit host')
    // An empty list: no network.
    await patch('net', { net_allow: [] })
    assert.match((await fetchVia('net', { url: target })).error, DENIED)
    // Isolated: no list given means no network, but the project's own URL works (supabase-js).
    await patch('net', { isolated: true, net_allow: [] })
    assert.equal((await fetchVia('net', { self: '1' })).status, 200)
    assert.match((await fetchVia('net', { url: target })).error, DENIED)
    assert.match((await fetchVia('net', { url: 'https://example.com/' })).error, DENIED)
    await patch('net', { net_allow: [allowed] })
    assert.equal((await fetchVia('net', { url: target })).status, 200)
  } finally {
    listener.close()
    await patch('net', { isolated: false, net_allow: null })
  }
})

test('the runtime port refuses a widened network list without the gateway signature', async () => {
  const port = execFileSync('docker', ['port', `${PREFIX}-${INSTANCE}-functions`, '9000'], { encoding: 'utf8' }).trim().split('\n')[0].split(':').pop()
  const env = Buffer.from(JSON.stringify({ SUPABASE_URL: 'x' })).toString('base64')
  const r = await fetch(`http://127.0.0.1:${port}/${proj.ref}/net?url=https://example.com/`, {
    headers: {
      'x-gb-fn': `${proj.ref}/net`, 'x-gb-version': 'forged', 'x-gb-env': env,
      'x-gb-net': 'example.com,evil.example', 'x-gb-sig': crypto.randomBytes(32).toString('hex'),
    },
  })
  assert.equal(r.status, 403, await r.text())
})

// ---- backups ----

test('backup and restore bring back the functions, their settings and files under the new ref', async () => {
  await patch('iso', { isolated: true, ...(BUILTIN ? { net_allow: ['api.example.com'] } : {}) })
  await patch('plain', { verify_jwt: false })
  const run = await srv.admin.request('POST', `/projects/${proj.ref}/backups`)
  assert.equal(run.status, 201, run.text)
  const b = run.json
  assert.ok(b.functions_size > 0, JSON.stringify(b))
  assert.match(b.functions_path, /\.functions\.tar\.gz$/)
  const listed = await srv.admin.request('GET', `/projects/${proj.ref}/backups`)
  assert.equal(listed.json.backups.find((x) => x.id === b.id).functions_size, b.functions_size)
  const out = path.join(fs.mkdtempSync(path.join(DATA_DIR, 'e2e-fniso-')), 'fn.tar.gz')
  const dl = spawnSync(BIN, ['backup', 'download', String(b.id), out, '--functions'],
    { env: { ...process.env, KILERSTACK_URL: ORIGIN, KILERSTACK_TOKEN: token }, encoding: 'utf8' })
  assert.equal(dl.status, 0, dl.stderr)
  const names = execFileSync('tar', ['-tzf', out], { encoding: 'utf8' })
  assert.match(names, /\.kilerstack-functions\.json/)
  assert.match(names, /iso\/index\.ts/)
  fs.rmSync(path.dirname(out), { recursive: true })

  // The old project is gone before the restore: a restore must not need it.
  const oldRef = proj.ref
  await deleteProject(srv, oldRef)
  const rs = await srv.admin.request('POST', `/backups/${b.id}/restore`, { name: `e2e-fniso-restored-${stamp}` })
  assert.ok(rs.status === 200 || rs.status === 201, rs.text)
  const ref = rs.json.ref
  extraRefs.push(ref)
  assert.notEqual(ref, oldRef)
  try {
    const keys = (await srv.admin.request('GET', `/projects/${ref}/keys`)).json
    proj = { ...proj, ref, url: `${srv.origin}/p/${ref}`, anonKey: keys.anon_key, serviceKey: keys.service_role_key }

    const { functions } = await (await api('GET', '/functions')).json()
    const by = Object.fromEntries(functions.map((f) => [f.slug, f]))
    assert.deepEqual(Object.keys(by).sort(), ['iso', 'iso2', 'net', 'plain'])
    assert.equal(by.iso.isolated, true)
    assert.deepEqual(by.iso.net_allow, BUILTIN ? ['api.example.com'] : null)
    assert.equal(by.plain.verify_jwt, false)
    assert.equal(by.plain.isolated, false)
    const dir = path.join(DATA_DIR, 'functions', ref)
    assert.ok(fs.existsSync(path.join(dir, 'iso', 'index.ts')), 'files under the new ref')
    assert.ok(!fs.existsSync(path.join(DATA_DIR, 'functions', oldRef)), 'nothing under the old ref')
    assert.ok(!fs.readdirSync(dir).some((n) => n.startsWith('.kilerstack')), 'the snapshot file is not left behind')

    // Secrets are not in a backup: the isolated function runs without its secret until it is set again.
    let env = await envOf('iso')
    assert.equal(env.ISO_KEY, undefined)
    assert.equal(env.SUPABASE_SERVICE_ROLE_KEY, undefined)
    assert.equal(env.SUPABASE_ANON_KEY, proj.anonKey)
    await setSecrets({ set: { ISO_KEY: 'back' }, functions: ['iso'] })
    env = await envOf('iso')
    assert.equal(env.ISO_KEY, 'back')
    assert.equal((await envOf('plain')).SUPABASE_SERVICE_ROLE_KEY, proj.serviceKey)
  } finally {
    await srv.admin.request('DELETE', `/backups/${b.id}`)
  }
})
