// Start (or reuse) a kilerstack server, open projects, clean up.
//
//   const srv = await startServer()          // builds bin/kilerstack, serves, waits for /healthz
//   const p = await createProject(srv, 'x')  // { ref, url, anonKey, serviceKey }
//   await psql(p.ref, 'create table ...')
//   await deleteProject(srv, p.ref)
//   await srv.stop()                         // only stops a server this call started
import { spawn, execFileSync } from 'node:child_process'
import fs from 'node:fs'
import path from 'node:path'
import { ROOT, BIN, DATA_DIR, ORIGIN, BASE_DOMAIN, DB_CONTAINER, INSTANCE, PREFIX } from './env.mjs'

const sleep = (ms) => new Promise((r) => setTimeout(r, ms))

async function healthy() {
  try {
    const r = await fetch(`${ORIGIN}/healthz`, { signal: AbortSignal.timeout(2000) })
    return r.ok
  } catch {
    return false
  }
}

export function build() {
  execFileSync('go', ['build', '-o', BIN, './cmd/kilerstack'], { cwd: ROOT, stdio: 'inherit' })
}

function adminPassword() {
  if (process.env.KILERSTACK_ADMIN_PASSWORD) return process.env.KILERSTACK_ADMIN_PASSWORD
  return fs.readFileSync(path.join(DATA_DIR, '.admin_password'), 'utf8').trim()
}

export async function startServer({ timeoutMs = 240000, env = {}, mustSpawn = false } = {}) {
  let child = null
  let log = ''
  if (mustSpawn && (await healthy())) throw new Error(`a server already answers on ${ORIGIN}; stop it first`)
  if (!(await healthy())) {
    build()
    child = spawn(BIN, ['serve'], {
      cwd: ROOT,
      env: { ...process.env, KILERSTACK_BASE_DOMAIN: BASE_DOMAIN, KILERSTACK_URL_SCHEME: 'http', ...env },
      stdio: ['ignore', 'pipe', 'pipe'],
    })
    child.stdout.on('data', (d) => { log += d })
    child.stderr.on('data', (d) => { log += d })
    let exited = null
    child.on('exit', (code) => { exited = code })
    const deadline = Date.now() + timeoutMs
    while (!(await healthy())) {
      if (exited !== null) throw new Error(`kilerstack serve exited with ${exited}\n${log}`)
      if (Date.now() > deadline) {
        child.kill('SIGTERM')
        throw new Error(`kilerstack serve not healthy after ${timeoutMs} ms\n${log}`)
      }
      await sleep(500)
    }
  }
  const srv = {
    origin: ORIGIN,
    started: child !== null,
    password: adminPassword(),
    log: () => log,
    async stop() {
      if (!child) return
      child.kill('SIGTERM')
      await new Promise((resolve) => {
        const t = setTimeout(() => { child.kill('SIGKILL'); resolve() }, 15000)
        child.on('exit', () => { clearTimeout(t); resolve() })
      })
    },
  }
  srv.admin = await adminClient(srv)
  return srv
}

/** Log in to the admin API with the password. Returns request(method, path, body). */
export async function adminClient(srv, password = srv.password) {
  const r = await fetch(`${srv.origin}/api/admin/login`, {
    method: 'POST',
    headers: { 'content-type': 'application/json' },
    body: JSON.stringify({ password }),
  })
  if (!r.ok) throw new Error(`admin login failed: ${r.status} ${await r.text()}`)
  const cookie = r.headers.getSetCookie().map((c) => c.split(';')[0]).join('; ')
  const { csrf_token: csrf } = await r.json()
  return {
    csrf,
    async request(method, p, body) {
      const res = await fetch(`${srv.origin}/api/admin${p}`, {
        method,
        headers: { cookie, 'x-csrf-token': csrf, 'content-type': 'application/json' },
        body: body === undefined ? undefined : JSON.stringify(body),
      })
      const text = await res.text()
      let json = null
      try { json = JSON.parse(text) } catch { /* empty or not JSON */ }
      return { status: res.status, json, text }
    },
  }
}

/** Create a project through the admin API (waits until it runs). */
export async function createProject(srv, name, extra = {}) {
  const r = await srv.admin.request('POST', '/projects?wait=true', { name, ...extra })
  if (r.status !== 201) throw new Error(`create project: ${r.status} ${r.text}`)
  const k = await srv.admin.request('GET', `/projects/${r.json.ref}/keys?secret=true`)
  return {
    ref: r.json.ref,
    name,
    // Path mode: what supabase-js uses in the tests.
    url: `${srv.origin}/p/${r.json.ref}`,
    anonKey: k.json.anon_key,
    serviceKey: k.json.service_role_key,
    jwtSecret: k.json.jwt_secret,
  }
}

/**
 * The GOTRUE_* settings of a project's auth service, as `KEY=value` lines (what `env` prints in a
 * container). Container mode reads the container. Builtin mode (GoTrue inside the server) has no
 * container, so the admin API gives the same settings, with secrets blanked.
 */
export async function authEnvText(srv, ref) {
  const d = await srv.admin.request('GET', `/projects/${ref}`)
  if (d.json?.auth_mode === 'builtin') {
    const r = await srv.admin.request('GET', `/projects/${ref}/auth-env`)
    if (r.status !== 200) throw new Error(`auth-env: ${r.status} ${r.text}`)
    return Object.entries(r.json.env).map(([k, v]) => `${k}=${v}`).join('\n') + '\n'
  }
  return execFileSync('docker', ['exec', `${PREFIX}-${INSTANCE}-${ref}-auth`, 'env'], { encoding: 'utf8' })
}

export async function deleteProject(srv, ref) {
  const r = await srv.admin.request('DELETE', `/projects/${ref}?confirm=${ref}`)
  if (r.status !== 204 && r.status !== 404) throw new Error(`delete project: ${r.status} ${r.text}`)
}

/** Run SQL as supabase_admin in a project DB through `docker exec psql`. Returns stdout. */
export function psql(ref, sql) {
  return execFileSync(
    'docker',
    ['exec', '-i', DB_CONTAINER, 'psql', '-U', 'supabase_admin', '-d', `p_${ref}`, '-v', 'ON_ERROR_STOP=1', '-At'],
    { input: sql, encoding: 'utf8' },
  )
}

/** psql plus a PostgREST schema reload, so new tables and functions are visible. */
export async function psqlReload(ref, sql) {
  const out = psql(ref, `${sql}\nnotify pgrst, 'reload schema';`)
  await sleep(700)
  return out
}

export { INSTANCE }
