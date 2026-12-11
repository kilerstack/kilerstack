// Public read of the app config: update rules, maintenance, flags, config.
// GET ?platform=ios&app_version=1.2.3&device_id=... or POST the same as JSON.
// No JWT is needed. When the caller sends one, its user id (sub) buckets the
// rollout of flags; the gateway does not check it here, so a rollout is not
// access control. The gateway adds the CORS headers.
import postgres from 'npm:postgres@3.4.5'

const sql = postgres(Deno.env.get('SUPABASE_DB_URL')!, { max: 3, prepare: false, idle_timeout: 20 })

const setting = (key: string) => (Deno.env.get(`PLUGIN_APP_CONFIG_SETTING_${key.toUpperCase()}`) ?? '').trim()

function reply(status: number, body: unknown, headers: Record<string, string> = {}) {
  return new Response(JSON.stringify(body), { status, headers: { 'content-type': 'application/json', ...headers } })
}

// ---- versions ----

type Version = { nums: number[]; pre: string[] }

// parseVersion reads 1, 1.2, 1.2.3, v1.2.3, 1.2.3-beta.1 and 1.2.3+45. Null when it is not a version.
function parseVersion(s: string): Version | null {
  const m = /^v?(\d{1,9}(?:\.\d{1,9}){0,3})(?:-([0-9A-Za-z.-]+))?(?:\+[0-9A-Za-z.-]+)?$/.exec(s.trim())
  if (!m) return null
  const nums = m[1].split('.').map(Number)
  while (nums.length < 3) nums.push(0)
  return { nums, pre: m[2] ? m[2].split('.') : [] }
}

// compareVersions: -1, 0 or 1. 1.10.0 > 1.9.2; 1.2 = 1.2.0; 1.2.0-beta < 1.2.0.
function compareVersions(a: Version, b: Version): number {
  for (let i = 0; i < Math.max(a.nums.length, b.nums.length); i++) {
    const x = a.nums[i] ?? 0, y = b.nums[i] ?? 0
    if (x !== y) return x < y ? -1 : 1
  }
  if (!a.pre.length || !b.pre.length) return a.pre.length === b.pre.length ? 0 : a.pre.length ? -1 : 1
  for (let i = 0; i < Math.max(a.pre.length, b.pre.length); i++) {
    const x = a.pre[i], y = b.pre[i]
    if (x === undefined) return -1
    if (y === undefined) return 1
    const nx = /^\d+$/.test(x), ny = /^\d+$/.test(y)
    if (nx && ny && Number(x) !== Number(y)) return Number(x) < Number(y) ? -1 : 1
    if (nx !== ny) return nx ? -1 : 1
    if (x !== y) return x < y ? -1 : 1
  }
  return 0
}

const older = (v: Version | null, min: string) => {
  const m = parseVersion(min)
  return v !== null && m !== null && compareVersions(v, m) < 0
}

// ---- rollout ----

// bucket is a stable number 0-99 for a flag and a subject (user id or device id).
async function bucket(flag: string, subject: string) {
  const d = new Uint8Array(await crypto.subtle.digest('SHA-256', new TextEncoder().encode(`${flag}:${subject}`)))
  return (((d[0] << 24) | (d[1] << 16) | (d[2] << 8) | d[3]) >>> 0) % 100
}

// userOf returns the user id of a JWT (not verified, see the top) or null.
function userOf(req: Request): string | null {
  const auth = req.headers.get('authorization') ?? ''
  const token = auth.replace(/^Bearer\s+/i, '')
  const part = token.split('.')[1]
  if (!part) return null
  try {
    const claims = JSON.parse(atob(part.replace(/-/g, '+').replace(/_/g, '/').padEnd(Math.ceil(part.length / 4) * 4, '=')))
    return typeof claims.sub === 'string' && claims.sub ? claims.sub : null
  } catch {
    return null
  }
}

Deno.serve(async (req) => {
  // Read the whole body before any answer: the builtin runtime can fail the next
  // request when a function answers with the request body unread.
  const raw = await req.text()
  if (req.method !== 'GET' && req.method !== 'POST') return reply(405, { error: 'use GET or POST' })
  let input: Record<string, unknown> = {}
  if (req.method === 'POST') {
    try {
      const body = JSON.parse(raw)
      if (body && typeof body === 'object' && !Array.isArray(body)) input = body
      else return reply(400, { error: 'the body must be a JSON object' })
    } catch {
      return reply(400, { error: 'the body is not valid JSON' })
    }
  } else {
    input = Object.fromEntries(new URL(req.url).searchParams)
  }
  const platform = String(input.platform ?? '').toLowerCase()
  if (!['ios', 'android', 'web'].includes(platform)) return reply(400, { error: 'platform must be ios, android or web' })
  const appVersion = input.app_version == null || input.app_version === '' ? null : String(input.app_version)
  const version = appVersion === null ? null : parseVersion(appVersion)
  if (appVersion !== null && version === null) return reply(400, { error: 'app_version is not a version such as 1.2.3' })
  const deviceID = input.device_id == null || input.device_id === '' ? null : String(input.device_id)
  if (deviceID !== null && deviceID.length > 200) return reply(400, { error: 'device_id is longer than 200 characters' })

  let flags, config
  try {
    flags = await sql`select name, enabled, rollout_percent from plugin_app_config.flags`
    config = await sql`select key, value from plugin_app_config.config`
  } catch (e) {
    console.error('app-config get: database error', (e as Error).message)
    return reply(500, { error: 'the config is not available' })
  }

  const subject = userOf(req) ?? deviceID
  const outFlags: Record<string, boolean> = {}
  for (const f of flags) {
    let on = f.enabled && f.rollout_percent > 0
    if (on && f.rollout_percent < 100) on = subject !== null && (await bucket(f.name, subject)) < f.rollout_percent
    outFlags[f.name] = on
  }
  const outConfig: Record<string, unknown> = {}
  for (const c of config) outConfig[c.key] = c.value

  const prefix = platform === 'web' ? '' : platform
  const minV = prefix ? setting(`${prefix}_min_version`) : ''
  const recV = prefix ? setting(`${prefix}_recommended_version`) : ''
  const required = older(version, minV)
  const until = setting('maintenance_until') || null
  const untilTime = until ? Date.parse(until) : NaN
  const maintenance = setting('maintenance_enabled') === 'true' && !(untilTime < Date.now())

  return reply(200, {
    update: {
      required,
      recommended: required || older(version, recV),
      store_url: (prefix && setting(`${prefix}_store_url`)) || null,
      message: setting('update_message') || null,
    },
    maintenance: { enabled: maintenance, message: maintenance ? setting('maintenance_message') || null : null, until },
    flags: outFlags,
    config: outConfig,
  }, { 'cache-control': 'public, max-age=60', vary: 'Authorization' })
})
