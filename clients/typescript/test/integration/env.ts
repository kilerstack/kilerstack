// Helpers for the integration tests. They need a running kilerstack server:
//   KS_ORIGIN          server origin, default http://127.0.0.1:57000
//   KS_ADMIN_PASSWORD  admin password of that server (required)
//   KS_BIN             path of the kilerstack binary (needed only by the Edge Function test)
import { spawnSync } from 'node:child_process'
import { mkdtempSync, mkdirSync, writeFileSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { createClient, type KilerstackClient } from '../../src/index.js'

export const ORIGIN = process.env.KS_ORIGIN ?? 'http://127.0.0.1:57000'
export const PASSWORD = process.env.KS_ADMIN_PASSWORD
export const BIN = process.env.KS_BIN
export const sleep = (ms: number) => new Promise<void>((r) => setTimeout(r, ms))

/** Test options that keep tests quiet: no timers, memory session. */
export const quiet = { auth: { autoRefreshToken: false, persistSession: false } } as const

export interface Project {
  ref: string
  url: string
  anonKey: string
  serviceKey: string
  jwtSecret: string
  anon: KilerstackClient
  service: KilerstackClient
}

let admin: { cookie: string; csrf: string } | null = null

async function login() {
  if (admin) return admin
  const r = await fetch(`${ORIGIN}/api/admin/login`, { method: 'POST', headers: { 'content-type': 'application/json' }, body: JSON.stringify({ password: PASSWORD }) })
  if (!r.ok) throw new Error(`admin login failed: ${r.status} ${await r.text()}`)
  const cookie = r.headers.getSetCookie().map((c) => c.split(';')[0]).join('; ')
  admin = { cookie, csrf: ((await r.json()) as { csrf_token: string }).csrf_token }
  return admin
}

export async function api(method: string, path: string, body?: unknown, timeoutMs = 60000): Promise<{ status: number; json: any; text: string }> {
  const a = await login()
  const r = await fetch(`${ORIGIN}/api/admin${path}`, { method, headers: { cookie: a.cookie, 'x-csrf-token': a.csrf, 'content-type': 'application/json' }, body: body === undefined ? undefined : JSON.stringify(body), signal: AbortSignal.timeout(timeoutMs) })
  const text = await r.text()
  let json: any = null
  try {
    json = JSON.parse(text)
  } catch {
    /* empty body */
  }
  return { status: r.status, json, text }
}

export function haveServer(): boolean {
  return Boolean(PASSWORD)
}

/**
 * Create a project. The server has a known race: a sweep that runs once a minute can stop the builtin auth
 * of a project that is still being created. Then the call fails with 500 "no instance" or hangs.
 * The helper times out after 40 s, removes the leftover project and tries again.
 */
export async function createProject(name: string): Promise<Project> {
  let last = ''
  for (let attempt = 1; attempt <= 4; attempt++) {
    try {
      const r = await api('POST', '/projects?wait=true', { name }, 40000)
      if (r.status === 201) return finishProject(r.json.ref as string)
      last = `${r.status} ${r.text}`
    } catch (e) {
      last = String(e)
    }
    const list = await api('GET', '/projects')
    for (const x of (list.json?.projects ?? list.json ?? []) as { ref: string; name: string }[]) {
      if (x.name === name) await api('DELETE', `/projects/${x.ref}?confirm=${x.ref}`)
    }
    await sleep(2000)
  }
  throw new Error(`create project failed 4 times: ${last}`)
}

async function finishProject(ref: string): Promise<Project> {
  const k = await api('GET', `/projects/${ref}/keys?secret=true`)
  const url = `${ORIGIN}/p/${ref}`
  return {
    ref,
    url,
    anonKey: k.json.anon_key,
    serviceKey: k.json.service_role_key,
    jwtSecret: k.json.jwt_secret,
    anon: createClient(url, k.json.anon_key, quiet),
    service: createClient(url, k.json.service_role_key, quiet),
  }
}

export async function deleteProject(p: Project | undefined): Promise<void> {
  if (!p) return
  const r = await api('DELETE', `/projects/${p.ref}?confirm=${p.ref}`)
  if (r.status !== 204 && r.status !== 404) throw new Error(`delete project: ${r.status} ${r.text}`)
}

/** Run SQL as the project owner. Throws when a statement fails. Reloads the REST schema cache afterwards. */
export async function sql(p: Project, text: string): Promise<any[]> {
  const r = await api('POST', `/projects/${p.ref}/sql/exec`, { sql: text, role: 'postgres' })
  if (r.status !== 200) throw new Error(`sql: ${r.status} ${r.text}`)
  const stmts = (r.json.statements ?? []) as { error?: string | { message?: string }; rows?: any[] }[]
  for (const s of stmts) if (s.error) throw new Error(`sql error: ${typeof s.error === 'string' ? s.error : s.error.message}`)
  await api('POST', `/projects/${p.ref}/sql/exec`, { sql: `notify pgrst, 'reload schema'`, role: 'postgres' })
  await sleep(800)
  return stmts.flatMap((s) => s.rows ?? [])
}

/** Deploy a directory of functions with the kilerstack CLI. */
export async function deployFunctions(p: Project, files: Record<string, string>, extra: string[] = []): Promise<string> {
  if (!BIN) throw new Error('KS_BIN is not set')
  const dir = mkdtempSync(join(tmpdir(), 'ks-fn-'))
  for (const [name, content] of Object.entries(files)) {
    mkdirSync(join(dir, name.split('/').slice(0, -1).join('/')), { recursive: true })
    writeFileSync(join(dir, name), content)
  }
  const tok = await api('POST', '/tokens', { name: `ts-client-${Date.now()}` })
  const r = spawnSync(BIN, ['functions', 'deploy', p.ref, dir, ...extra], { env: { ...process.env, KILERSTACK_URL: ORIGIN, KILERSTACK_TOKEN: tok.json.token }, encoding: 'utf8' })
  if (tok.json?.id) await api('DELETE', `/tokens/${tok.json.id}`)
  if (r.status !== 0) throw new Error(`functions deploy failed: ${r.stdout}${r.stderr}`)
  return r.stdout
}

/** Wait until `fn` returns a truthy value. */
export async function until<T>(fn: () => T | Promise<T>, what: string, ms = 15000): Promise<NonNullable<T>> {
  const end = Date.now() + ms
  for (;;) {
    const v = await fn()
    if (v) return v as NonNullable<T>
    if (Date.now() > end) throw new Error(`timeout waiting for ${what}`)
    await sleep(100)
  }
}

let n = 0
export const uniq = (p: string) => `${p}-${Date.now().toString(36)}${(n++).toString(36)}`

/** RFC 6238 TOTP (SHA-1, 6 digits, 30 s) from a base32 secret. */
export async function totp(secretB32: string, at = Date.now()): Promise<string> {
  const { createHmac } = await import('node:crypto')
  const alphabet = 'ABCDEFGHIJKLMNOPQRSTUVWXYZ234567'
  let bits = ''
  for (const ch of secretB32.replace(/=+$/, '').toUpperCase()) bits += alphabet.indexOf(ch).toString(2).padStart(5, '0')
  const bytes = Buffer.from(bits.match(/.{8}/g)!.map((b) => parseInt(b, 2)))
  const counter = Buffer.alloc(8)
  counter.writeBigUInt64BE(BigInt(Math.floor(at / 1000 / 30)))
  const h = createHmac('sha1', bytes).update(counter).digest()
  const off = h[h.length - 1]! & 0xf
  const code = (h.readUInt32BE(off) & 0x7fffffff) % 1_000_000
  return String(code).padStart(6, '0')
}
