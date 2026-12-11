// POST {user_ids?: [...], topic?, title, body, data?, ttl?, android_channel_id?}
// with the service_role key: send a notification to every device of the
// users (at most 500 devices), or to one topic. Answers one result per
// recipient. A token that FCM reports as gone is deleted.
//
// Auth to FCM: a JWT signed with the service account key (RS256, WebCrypto)
// is exchanged at oauth_token_url for an access token, which is cached until
// shortly before it expires. Tokens and keys are never logged or returned.
import postgres from 'npm:postgres@3.4.5'

const sql = postgres(Deno.env.get('SUPABASE_DB_URL')!, { max: 3, prepare: false, idle_timeout: 20 })
const UUID = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/i
const MAX_DEVICES = 500
const PARALLEL = 10
const SCOPE = 'https://www.googleapis.com/auth/firebase.messaging'
const RESERVED_DATA = /^(from|notification|message_type|collapse_key)$|^(google|gcm)\./

const setting = (key: string) => (Deno.env.get(`PLUGIN_FCM_PUSH_SETTING_${key.toUpperCase()}`) ?? '').trim()

function reply(status: number, body: unknown) {
  return new Response(JSON.stringify(body), { status, headers: { 'content-type': 'application/json' } })
}

class HttpError extends Error {
  constructor(public status: number, message: string) {
    super(message)
  }
}

function roleOf(req: Request): unknown {
  const auth = req.headers.get('authorization')
  const token = auth ? auth.replace(/^Bearer\s+/i, '') : req.headers.get('apikey') ?? ''
  const part = token.split('.')[1] ?? ''
  try {
    return JSON.parse(atob(part.replace(/-/g, '+').replace(/_/g, '/').padEnd(Math.ceil(part.length / 4) * 4, '='))).role
  } catch {
    return null
  }
}

// ---- service account and OAuth ----

type Account = { projectID: string; email: string; key: string }

// account reads and checks FIREBASE_SERVICE_ACCOUNT on first use.
function account(): Account {
  const raw = Deno.env.get('PLUGIN_FCM_PUSH_FIREBASE_SERVICE_ACCOUNT') ?? ''
  if (!raw) throw new HttpError(503, 'the secret FIREBASE_SERVICE_ACCOUNT is not set')
  let sa
  try {
    sa = JSON.parse(raw)
  } catch {
    throw new HttpError(503, 'FIREBASE_SERVICE_ACCOUNT is not valid JSON')
  }
  for (const f of ['project_id', 'client_email', 'private_key']) {
    if (typeof sa?.[f] !== 'string' || !sa[f]) throw new HttpError(503, `FIREBASE_SERVICE_ACCOUNT has no ${f}`)
  }
  if (!/^[a-z0-9-]{1,64}$/.test(sa.project_id)) throw new HttpError(503, 'FIREBASE_SERVICE_ACCOUNT has an invalid project_id')
  if (!sa.private_key.includes('BEGIN PRIVATE KEY')) throw new HttpError(503, 'FIREBASE_SERVICE_ACCOUNT: private_key is not a PKCS#8 PEM key')
  return { projectID: sa.project_id, email: sa.client_email, key: sa.private_key.replace(/\\n/g, '\n') }
}

const b64url = (bytes: Uint8Array) => btoa(String.fromCharCode(...bytes)).replace(/\+/g, '-').replace(/\//g, '_').replace(/=+$/, '')
const b64urlText = (s: string) => b64url(new TextEncoder().encode(s))

async function signingKey(pem: string) {
  const b64 = pem.replace(/-----(BEGIN|END) PRIVATE KEY-----/g, '').replace(/\s+/g, '')
  let der
  try {
    der = Uint8Array.from(atob(b64), (ch) => ch.charCodeAt(0))
    return await crypto.subtle.importKey('pkcs8', der, { name: 'RSASSA-PKCS1-v1_5', hash: 'SHA-256' }, false, ['sign'])
  } catch {
    throw new HttpError(503, 'FIREBASE_SERVICE_ACCOUNT: private_key cannot be read as an RSA key')
  }
}

let cached: { id: string; token: string; until: number } | null = null

async function accessToken(sa: Account, tokenURL: string): Promise<string> {
  const id = `${sa.email}|${tokenURL}`
  if (cached && cached.id === id && Date.now() < cached.until) return cached.token
  const now = Math.floor(Date.now() / 1000)
  const unsigned = `${b64urlText(JSON.stringify({ alg: 'RS256', typ: 'JWT' }))}.${b64urlText(JSON.stringify({
    iss: sa.email, scope: SCOPE, aud: tokenURL, iat: now, exp: now + 3600,
  }))}`
  const sig = new Uint8Array(await crypto.subtle.sign('RSASSA-PKCS1-v1_5', await signingKey(sa.key), new TextEncoder().encode(unsigned)))
  let r
  try {
    r = await fetch(tokenURL, {
      method: 'POST',
      headers: { 'content-type': 'application/x-www-form-urlencoded' },
      body: new URLSearchParams({ grant_type: 'urn:ietf:params:oauth:grant-type:jwt-bearer', assertion: `${unsigned}.${b64url(sig)}` }),
      signal: AbortSignal.timeout(15000),
    })
  } catch (e) {
    throw new HttpError(502, `the OAuth token URL cannot be reached (${(e as Error).name})`)
  }
  const j = await r.json().catch(() => ({}))
  if (!r.ok || typeof j.access_token !== 'string') {
    const why = typeof j.error_description === 'string' ? `: ${j.error_description.slice(0, 200)}` : ''
    throw new HttpError(502, `the OAuth token request failed with status ${r.status}${why}`)
  }
  const life = typeof j.expires_in === 'number' ? j.expires_in : 3600
  cached = { id, token: j.access_token, until: Date.now() + Math.max(0, life - 120) * 1000 }
  return j.access_token
}

// ---- input ----

type Input = { userIDs: string[] | null; topic: string | null; title: string; body: string; data: Record<string, string> | null; ttl: number; channel: string }

function parseInput(b: Record<string, unknown>): Input {
  const hasUsers = b.user_ids !== undefined && b.user_ids !== null, hasTopic = b.topic !== undefined && b.topic !== null
  if (hasUsers === hasTopic) throw new HttpError(400, 'send either user_ids or topic')
  let userIDs: string[] | null = null
  if (hasUsers) {
    if (!Array.isArray(b.user_ids) || b.user_ids.length === 0 || b.user_ids.length > MAX_DEVICES ||
      !b.user_ids.every((u) => typeof u === 'string' && UUID.test(u))) {
      throw new HttpError(400, `user_ids must be a list of 1-${MAX_DEVICES} user ids`)
    }
    userIDs = [...new Set(b.user_ids as string[])]
  }
  if (hasTopic && (typeof b.topic !== 'string' || !/^[a-zA-Z0-9-_.~%]{1,900}$/.test(b.topic))) {
    throw new HttpError(400, 'topic must match [a-zA-Z0-9-_.~%]{1,900}')
  }
  if (typeof b.title !== 'string' || !b.title || b.title.length > 200) throw new HttpError(400, 'title is required: text of at most 200 characters')
  if (typeof b.body !== 'string' || b.body.length > 2000) throw new HttpError(400, 'body is required: text of at most 2000 characters')
  let data: Record<string, string> | null = null
  if (b.data !== undefined && b.data !== null) {
    if (typeof b.data !== 'object' || Array.isArray(b.data)) throw new HttpError(400, 'data must be an object of strings')
    data = {}
    for (const [k, v] of Object.entries(b.data as Record<string, unknown>)) {
      if (typeof v !== 'string') throw new HttpError(400, `data.${k} must be a string (FCM data values are strings)`)
      if (!k || RESERVED_DATA.test(k)) throw new HttpError(400, `data key ${k} is reserved by FCM`)
      data[k] = v
    }
    if (JSON.stringify(data).length > 4000) throw new HttpError(400, 'data is larger than 4 KB')
  }
  const ttl = b.ttl === undefined || b.ttl === null ? Number(setting('default_ttl') || 3600) : b.ttl
  if (typeof ttl !== 'number' || !Number.isInteger(ttl) || ttl < 0 || ttl > 2419200) throw new HttpError(400, 'ttl must be whole seconds from 0 to 2419200')
  if (b.android_channel_id !== undefined && (typeof b.android_channel_id !== 'string' || b.android_channel_id.length > 100)) {
    throw new HttpError(400, 'android_channel_id must be text of at most 100 characters')
  }
  const channel = (b.android_channel_id as string | undefined) ?? setting('android_channel_id')
  return { userIDs, topic: hasTopic ? (b.topic as string) : null, title: b.title, body: b.body, data, ttl, channel }
}

function message(inp: Input, target: { token?: string; topic?: string }) {
  const m: Record<string, unknown> = {
    ...target,
    notification: { title: inp.title, body: inp.body },
    android: { ttl: `${inp.ttl}s`, ...(inp.channel ? { notification: { channel_id: inp.channel } } : {}) },
    apns: { headers: { 'apns-expiration': inp.ttl === 0 ? '0' : String(Math.floor(Date.now() / 1000) + inp.ttl) } },
    webpush: { headers: { TTL: String(inp.ttl) } },
  }
  if (inp.data) m.data = inp.data
  return { message: m }
}

// ---- sending ----

type Outcome = { status: 'sent' | 'failed' | 'unregistered'; messageID?: string; error?: string }

// gone reports whether an FCM error means the token is no longer valid.
function gone(status: number, err: Record<string, unknown>) {
  const details = Array.isArray(err.details) ? err.details : []
  const code = details.map((d) => (d as Record<string, unknown>)?.errorCode).find((c) => typeof c === 'string')
  if (code === 'UNREGISTERED' || err.status === 'NOT_FOUND' || status === 404) return true
  // INVALID_ARGUMENT also covers a bad payload; only a bad token removes the device.
  return (code === 'INVALID_ARGUMENT' || err.status === 'INVALID_ARGUMENT') && /registration token/i.test(String(err.message ?? ''))
}

async function sendOne(url: string, sa: Account, tokenURL: string, body: unknown, secret: string): Promise<Outcome> {
  for (let attempt = 0; attempt < 2; attempt++) {
    let r
    try {
      r = await fetch(url, {
        method: 'POST',
        headers: { authorization: `Bearer ${await accessToken(sa, tokenURL)}`, 'content-type': 'application/json' },
        body: JSON.stringify(body),
        signal: AbortSignal.timeout(15000),
      })
    } catch (e) {
      return { status: 'failed', error: `FCM cannot be reached (${(e as Error).name})` }
    }
    const j = await r.json().catch(() => ({}))
    if (r.ok) return { status: 'sent', messageID: typeof j.name === 'string' ? j.name : undefined }
    if (r.status === 401 && attempt === 0) {
      cached = null // the access token was refused: get a new one once
      continue
    }
    const err = (j.error ?? {}) as Record<string, unknown>
    // The message is FCM's; it never needs the token, so a token in it is cut out.
    const text = `${r.status} ${String(err.status ?? '')} ${String(err.message ?? '')}`.trim().slice(0, 300)
    const clean = secret ? text.split(secret).join('[token]') : text
    return { status: gone(r.status, err) ? 'unregistered' : 'failed', error: clean }
  }
  return { status: 'failed', error: 'FCM refused the access token' }
}

async function pool<T, R>(items: T[], n: number, f: (x: T) => Promise<R>): Promise<R[]> {
  const out: R[] = new Array(items.length)
  let next = 0
  await Promise.all(Array.from({ length: Math.min(n, items.length) }, async () => {
    while (next < items.length) {
      const i = next++
      out[i] = await f(items[i])
    }
  }))
  return out
}

async function send(inp: Input) {
  const sa = account()
  const base = (setting('fcm_base_url') || 'https://fcm.googleapis.com').replace(/\/+$/, '')
  const tokenURL = setting('oauth_token_url') || 'https://oauth2.googleapis.com/token'
  const url = `${base}/v1/projects/${sa.projectID}/messages:send`
  await accessToken(sa, tokenURL) // fail early on a bad service account

  if (inp.topic) {
    const o = await sendOne(url, sa, tokenURL, message(inp, { topic: inp.topic }), '')
    await sql`insert into plugin_fcm_push.log (topic, title, status, error) values (${inp.topic}, ${inp.title}, ${o.status}, ${o.error ?? ''})`
    return { sent: o.status === 'sent' ? 1 : 0, failed: o.status === 'sent' ? 0 : 1, results: [{ topic: inp.topic, ...result(o) }] }
  }
  const devices = await sql`select id, user_id, token, platform from plugin_fcm_push.devices
    where user_id = any(${inp.userIDs}) order by id limit ${MAX_DEVICES + 1}`
  if (devices.length > MAX_DEVICES) throw new HttpError(400, `the users have more than ${MAX_DEVICES} devices: send in smaller batches`)
  const outcomes = await pool(devices, PARALLEL, (d) => sendOne(url, sa, tokenURL, message(inp, { token: d.token }), d.token))
  const gone = devices.filter((_, i) => outcomes[i].status === 'unregistered').map((d) => d.id)
  if (gone.length) await sql`delete from plugin_fcm_push.devices where id = any(${gone})`
  if (devices.length) {
    await sql`insert into plugin_fcm_push.log ${sql(devices.map((d, i) => ({
      user_id: d.user_id, token_id: d.id, title: inp.title, status: outcomes[i].status, error: outcomes[i].error ?? '',
    })))}`
  }
  const results = devices.map((d, i) => ({ user_id: d.user_id, device_id: Number(d.id), platform: d.platform, ...result(outcomes[i]) }))
  const sent = results.filter((r) => r.status === 'sent').length
  return { sent, failed: results.length - sent, results }
}

const result = (o: Outcome) => ({ status: o.status, ...(o.messageID ? { message_id: o.messageID } : {}), ...(o.error ? { error: o.error } : {}) })

Deno.serve(async (req) => {
  // Read the whole body before any answer: the builtin runtime can fail the next
  // request when a function answers with the request body unread.
  const raw = await req.text()
  if (roleOf(req) !== 'service_role') return reply(403, { error: 'this function needs the service_role key' })
  if (req.method !== 'POST') return reply(405, { error: 'use POST' })
  let body
  try {
    body = JSON.parse(raw)
  } catch {
    return reply(400, { error: 'the body is not valid JSON' })
  }
  if (!body || typeof body !== 'object' || Array.isArray(body)) return reply(400, { error: 'the body must be a JSON object' })
  try {
    return reply(200, await send(parseInput(body)))
  } catch (e) {
    if (e instanceof HttpError) return reply(e.status, { error: e.message })
    console.error('fcm-push send: error', (e as Error).name)
    return reply(500, { error: 'the notification could not be sent' })
  }
})
