// Write one entry from server code, service_role key only.
// POST {action, target?, details?, actor_id?, actor?} -> {id}
// SQL callers (the app, other plugins) use the export plugin_audit_log.write instead.
import postgres from 'npm:postgres@3.4.5'

const sql = postgres(Deno.env.get('SUPABASE_DB_URL')!, { max: 2, prepare: false, idle_timeout: 20 })
const UUID = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/i

function reply(status: number, body: unknown) {
  return new Response(JSON.stringify(body), { status, headers: { 'content-type': 'application/json' } })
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

Deno.serve(async (req) => {
  if (roleOf(req) !== 'service_role') return reply(403, { error: 'this function needs the service_role key' })
  if (req.method !== 'POST') return reply(405, { error: 'use POST' })
  let b
  try {
    b = JSON.parse(await req.text())
  } catch {
    return reply(400, { error: 'the body is not valid JSON' })
  }
  if (!b || typeof b !== 'object' || Array.isArray(b)) return reply(400, { error: 'the body must be a JSON object' })
  if (typeof b.action !== 'string') return reply(400, { error: 'action is required: text of at most 100 characters' })
  if (b.target !== undefined && typeof b.target !== 'string') return reply(400, { error: 'target must be text' })
  if (b.actor_id !== undefined && b.actor_id !== null && (typeof b.actor_id !== 'string' || !UUID.test(b.actor_id))) {
    return reply(400, { error: 'actor_id must be a user id' })
  }
  if (b.actor !== undefined && (typeof b.actor !== 'string' || b.actor.length > 200)) return reply(400, { error: 'actor must be text of at most 200 characters' })
  try {
    const [{ id }] = await sql`select plugin_audit_log.append(${b.action}, ${b.target ?? ''},
      ${b.details === undefined || b.details === null ? null : sql.json(b.details)}, ${b.actor_id ?? null}::uuid, ${b.actor ?? 'service_role'}, 'api') as id`
    return reply(200, { id: Number(id) })
  } catch (e) {
    const err = e as { code?: string; message?: string }
    if (err.code === '22023') return reply(400, { error: err.message })
    console.error('audit-log write: database error', err.message)
    return reply(500, { error: 'the entry could not be written' })
  }
})
