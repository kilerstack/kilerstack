// POST {token, platform, app_version?, locale?}: register the device of the
// signed-in user. A token that another user had moves to this user.
// POST {action: "unregister", token}: remove one of the user's devices (sign-out).
// The gateway checks the JWT and adds the CORS headers.
import postgres from 'npm:postgres@3.4.5'

const sql = postgres(Deno.env.get('SUPABASE_DB_URL')!, { max: 3, prepare: false, idle_timeout: 20 })
const UUID = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/i
const TOKEN = /^[A-Za-z0-9_:.\-]{1,4096}$/

function reply(status: number, body: unknown) {
  return new Response(JSON.stringify(body), { status, headers: { 'content-type': 'application/json' } })
}

function claims(req: Request): Record<string, unknown> {
  const auth = req.headers.get('authorization')
  const token = auth ? auth.replace(/^Bearer\s+/i, '') : req.headers.get('apikey') ?? ''
  const part = token.split('.')[1] ?? ''
  try {
    return JSON.parse(atob(part.replace(/-/g, '+').replace(/_/g, '/').padEnd(Math.ceil(part.length / 4) * 4, '=')))
  } catch {
    return {}
  }
}

const optText = (v: unknown, max: number) => v === undefined || v === null || (typeof v === 'string' && v.length <= max)

Deno.serve(async (req) => {
  // Read the whole body before any answer: the builtin runtime can fail the next
  // request when a function answers with the request body unread.
  const raw = await req.text()
  const c = claims(req)
  if (c.role !== 'authenticated' || typeof c.sub !== 'string' || !UUID.test(c.sub)) {
    return reply(401, { error: 'sign in first: this needs the JWT of a user' })
  }
  if (req.method !== 'POST') return reply(405, { error: 'use POST' })
  let body
  try {
    body = JSON.parse(raw)
  } catch {
    return reply(400, { error: 'the body is not valid JSON' })
  }
  if (!body || typeof body !== 'object' || Array.isArray(body)) return reply(400, { error: 'the body must be a JSON object' })
  if (typeof body.token !== 'string' || !TOKEN.test(body.token)) return reply(400, { error: 'token must be a device token' })
  try {
    if (body.action === 'unregister') {
      const r = await sql`delete from plugin_fcm_push.devices where token = ${body.token} and user_id = ${c.sub}`
      return reply(200, { deleted: r.count })
    }
    if (body.action !== undefined && body.action !== 'register') return reply(400, { error: 'action must be register or unregister' })
    if (!['ios', 'android', 'web'].includes(body.platform)) return reply(400, { error: 'platform must be ios, android or web' })
    if (!optText(body.app_version, 50)) return reply(400, { error: 'app_version must be text of at most 50 characters' })
    if (!optText(body.locale, 35)) return reply(400, { error: 'locale must be text of at most 35 characters' })
    const [d] = await sql`
      insert into plugin_fcm_push.devices (user_id, token, platform, app_version, locale)
      values (${c.sub}, ${body.token}, ${body.platform}, ${body.app_version ?? ''}, ${body.locale ?? ''})
      on conflict (token) do update set user_id = excluded.user_id, platform = excluded.platform,
        app_version = excluded.app_version, locale = excluded.locale, last_seen_at = now()
      returning id, platform, app_version, locale, created_at, last_seen_at`
    return reply(200, { device: { ...d, id: Number(d.id) } })
  } catch (e) {
    console.error('fcm-push register: database error', (e as Error).message)
    return reply(500, { error: 'the device could not be saved' })
  }
})
