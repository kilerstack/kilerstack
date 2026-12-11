// The app sends a report. POST {category, message, app_version?, device?, contact?, screenshot_path?}
// with the anon key or a user's JWT (then the report has the user id). Answers {id}.
// Limits: the body (max_body_kb), the fields, per_user_per_hour and per_ip_per_hour (429).
// The gateway checks the JWT signature and adds the CORS headers.
import postgres from 'npm:postgres@3.4.5'

const sql = postgres(Deno.env.get('SUPABASE_DB_URL')!, { max: 3, prepare: false, idle_timeout: 20 })
const UUID = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/i
// A storage path: <bucket>/<object path>. Only the text is stored; the plugin cannot read Storage.
const PATH = /^[a-z0-9][a-z0-9_.-]{1,62}\/[A-Za-z0-9 _.()/-]{1,440}$/

const setting = (key: string) => (Deno.env.get(`PLUGIN_FEEDBACK_SETTING_${key.toUpperCase()}`) ?? '').trim()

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

// The gateway appends the address it saw to X-Forwarded-For; earlier entries come from the client and are not trusted.
function clientIP(req: Request): string {
  const parts = (req.headers.get('x-forwarded-for') ?? '').split(',').map((s) => s.trim()).filter(Boolean)
  return parts.at(-1) ?? ''
}

const text = (v: unknown, name: string, max: number, required = false): string => {
  if (v === undefined || v === null) {
    if (required) throw new Bad(`${name} is required`)
    return ''
  }
  if (typeof v !== 'string' || v.length > max || (required && !v.trim())) {
    throw new Bad(`${name} must be text of ${required ? '1-' : 'at most '}${max} characters`)
  }
  return v.trim()
}

class Bad extends Error {}

Deno.serve(async (req) => {
  if (req.method !== 'POST') return reply(405, { error: 'use POST' })
  const maxBody = Math.min(256, Math.max(1, Number(setting('max_body_kb')) || 16)) * 1024
  if (Number(req.headers.get('content-length') ?? 0) > maxBody) return reply(413, { error: `the body is larger than ${maxBody >> 10} KB` })
  const raw = await req.text()
  if (new TextEncoder().encode(raw).length > maxBody) return reply(413, { error: `the body is larger than ${maxBody >> 10} KB` })
  let b
  try {
    b = JSON.parse(raw)
  } catch {
    return reply(400, { error: 'the body is not valid JSON' })
  }
  if (!b || typeof b !== 'object' || Array.isArray(b)) return reply(400, { error: 'the body must be a JSON object' })
  const c = claims(req)
  const user = c.role === 'authenticated' && typeof c.sub === 'string' && UUID.test(c.sub) ? c.sub : null
  try {
    const cats = (setting('categories') || 'bug,idea,question,other').split(',').map((s) => s.trim()).filter(Boolean)
    if (typeof b.category !== 'string' || !cats.includes(b.category)) throw new Bad(`category must be one of ${cats.join(', ')}`)
    const maxMsg = Math.min(20000, Math.max(1, Number(setting('max_message')) || 4000))
    const message = text(b.message, 'message', maxMsg, true)
    const appVersion = text(b.app_version, 'app_version', 50)
    const device = text(b.device, 'device', 200)
    const contact = text(b.contact, 'contact', 254)
    const shot = text(b.screenshot_path, 'screenshot_path', 500)
    if (shot && (!PATH.test(shot) || shot.split('/').some((p) => p === '..' || p === '.' || p === ''))) {
      throw new Bad('screenshot_path must be a storage path such as feedback/2026/12/shot.png')
    }
    const [{ id }] = await sql`select plugin_feedback.submit(${b.category}, ${message}, ${appVersion}, ${device}, ${user}::uuid,
      ${contact}, ${shot}, ${clientIP(req)}) as id`
    return reply(200, { id: Number(id) })
  } catch (e) {
    if (e instanceof Bad) return reply(400, { error: e.message })
    const err = e as { hint?: string; message?: string }
    if (err.hint === '429') return reply(429, { error: err.message })
    console.error('feedback submit: database error', err.message)
    return reply(500, { error: 'the report could not be saved' })
  }
})
