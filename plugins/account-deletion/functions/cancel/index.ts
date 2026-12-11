// POST: the signed-in user cancels the open deletion request. 404 when
// there is none. The gateway checks the JWT and adds the CORS headers.
import postgres from 'npm:postgres@3.4.5'

const sql = postgres(Deno.env.get('SUPABASE_DB_URL')!, { max: 2, prepare: false, idle_timeout: 20 })
const UUID = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/i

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

Deno.serve(async (req) => {
  // Read the whole body before any answer: the builtin runtime can fail the next
  // request when a function answers with the request body unread.
  const raw = await req.text()
  const c = claims(req)
  if (c.role !== 'authenticated' || typeof c.sub !== 'string' || !UUID.test(c.sub)) {
    return reply(401, { error: 'sign in first: this needs the JWT of a user' })
  }
  if (req.method !== 'POST') return reply(405, { error: 'use POST' })
  try {
    const [r] = await sql`
      update plugin_account_deletion.requests set status = 'cancelled', cancelled_at = now()
       where user_id = ${c.sub} and status in ('requested', 'approved', 'failed')
      returning id, status, reason, requested_at, due_at, approved_at, cancelled_at, completed_at`
    if (!r) return reply(404, { error: 'there is no open deletion request' })
    return reply(200, { request: { ...r, id: Number(r.id) } })
  } catch (e) {
    console.error('account-deletion cancel: database error', (e as Error).message)
    return reply(500, { error: 'the request could not be cancelled' })
  }
})
