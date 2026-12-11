// GET: the latest deletion request of the signed-in user, or null. The
// gateway checks the JWT and adds the CORS headers.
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
  if (req.method !== 'GET' && req.method !== 'POST') return reply(405, { error: 'use GET or POST' })
  try {
    const [r] = await sql`
      select id, status, reason, requested_at, due_at, approved_at, cancelled_at, completed_at
        from plugin_account_deletion.requests where user_id = ${c.sub} order by requested_at desc, id desc limit 1`
    return reply(200, { request: r ? { ...r, id: Number(r.id) } : null })
  } catch (e) {
    console.error('account-deletion status: database error', (e as Error).message)
    return reply(500, { error: 'the status is not available' })
  }
})
