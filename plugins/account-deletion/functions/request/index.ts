// POST: the signed-in user asks to delete the account. Body (optional):
// {reason}. Idempotent: while a request is open, the same request comes
// back. With grace_days 0 in auto mode the user is deleted at once. The
// gateway checks the JWT and adds the CORS headers.
import postgres from 'npm:postgres@3.4.5'

const sql = postgres(Deno.env.get('SUPABASE_DB_URL')!, { max: 2, prepare: false, idle_timeout: 20 })
const UUID = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/i

function reply(status: number, body: unknown) {
  return new Response(JSON.stringify(body), { status, headers: { 'content-type': 'application/json' } })
}

// claims of the JWT the gateway verified (Authorization, or apikey without it).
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

// The answer for the user: no error text (it can name database objects).
const userView = (r: Record<string, unknown>) => ({
  id: Number(r.id), status: r.status, reason: r.reason, requested_at: r.requested_at, due_at: r.due_at,
  approved_at: r.approved_at, cancelled_at: r.cancelled_at, completed_at: r.completed_at,
})

Deno.serve(async (req) => {
  // Read the whole body before any answer: the builtin runtime can fail the next
  // request when a function answers with the request body unread.
  const raw = await req.text()
  const c = claims(req)
  if (c.role !== 'authenticated' || typeof c.sub !== 'string' || !UUID.test(c.sub)) {
    return reply(401, { error: 'sign in first: this needs the JWT of a user' })
  }
  if (req.method !== 'POST') return reply(405, { error: 'use POST' })
  let reason = ''
  if (raw.trim()) {
    let body
    try {
      body = JSON.parse(raw)
    } catch {
      return reply(400, { error: 'the body is not valid JSON' })
    }
    if (!body || typeof body !== 'object' || Array.isArray(body)) return reply(400, { error: 'the body must be a JSON object' })
    if (body.reason !== undefined && (typeof body.reason !== 'string' || body.reason.length > 1000)) {
      return reply(400, { error: 'reason must be text of at most 1000 characters' })
    }
    reason = body.reason ?? ''
  }
  try {
    const [user] = await sql`select id from auth.users where id = ${c.sub}`
    if (!user) return reply(404, { error: 'the user does not exist (any more)' })
    const [r] = await sql`select r.*, r.due_at <= now() as due from plugin_account_deletion.open_request(${c.sub}, ${reason}) r`
    const due = r.due === true
    const auto = (Deno.env.get('PLUGIN_ACCOUNT_DELETION_SETTING_MODE') ?? 'auto') === 'auto'
    if (r.status === 'requested' && due && auto) {
      await sql`select plugin_account_deletion.complete_request(${r.id})`
      const [done] = await sql`select * from plugin_account_deletion.requests where id = ${r.id}`
      return reply(200, { request: userView(done) })
    }
    return reply(200, { request: userView(r) })
  } catch (e) {
    console.error('account-deletion request: database error', (e as Error).message)
    return reply(500, { error: 'the request could not be saved' })
  }
})
