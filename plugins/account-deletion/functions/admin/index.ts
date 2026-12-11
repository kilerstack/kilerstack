// Operator API, service_role key only. POST {action, ...}:
//   {action: "list", status?, limit?, offset?}
//   {action: "approve", id}            requested -> approved (manual mode needs it)
//   {action: "reject", id, note?}      open -> cancelled
//   {action: "delete-now", id}         delete the user now, whatever the grace period and mode
// The gateway checks the JWT signature and adds the CORS headers.
import postgres from 'npm:postgres@3.4.5'

const sql = postgres(Deno.env.get('SUPABASE_DB_URL')!, { max: 2, prepare: false, idle_timeout: 20 })
const STATUSES = ['requested', 'cancelled', 'approved', 'completed', 'failed']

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

class HttpError extends Error {
  constructor(public status: number, message: string) {
    super(message)
  }
}

function idOf(v: unknown): number {
  if (typeof v !== 'number' || !Number.isSafeInteger(v) || v < 1) throw new HttpError(400, 'id must be a request id')
  return v
}

const row = (r: Record<string, unknown>): Record<string, unknown> => ({ ...r, id: Number(r.id) })

async function one(id: number) {
  const [r] = await sql`select * from plugin_account_deletion.requests where id = ${id}`
  if (!r) throw new HttpError(404, `request ${id} does not exist`)
  return row(r)
}

async function run(body: Record<string, unknown>) {
  switch (body.action) {
    case 'list': {
      const status = body.status === undefined || body.status === null ? null : String(body.status)
      if (status !== null && !STATUSES.includes(status)) throw new HttpError(400, `status must be one of ${STATUSES.join(', ')}`)
      const limit = Number(body.limit ?? 50), offset = Number(body.offset ?? 0)
      if (!Number.isInteger(limit) || limit < 1 || limit > 500) throw new HttpError(400, 'limit must be 1-500')
      if (!Number.isInteger(offset) || offset < 0) throw new HttpError(400, 'offset must be 0 or more')
      const rows = await sql`select * from plugin_account_deletion.requests
        where ${status}::text is null or status = ${status} order by requested_at desc, id desc limit ${limit} offset ${offset}`
      return { requests: rows.map(row) }
    }
    case 'approve': {
      const id = idOf(body.id)
      const [r] = await sql`update plugin_account_deletion.requests set status = 'approved', approved_at = now()
        where id = ${id} and status = 'requested' returning *`
      if (!r) throw new HttpError(409, `request ${id} is not waiting (status ${(await one(id)).status})`)
      return { request: row(r) }
    }
    case 'reject': {
      const id = idOf(body.id)
      if (body.note !== undefined && (typeof body.note !== 'string' || body.note.length > 1000)) {
        throw new HttpError(400, 'note must be text of at most 1000 characters')
      }
      const [r] = await sql`update plugin_account_deletion.requests set status = 'cancelled', cancelled_at = now(),
        note = ${'rejected by an operator' + (body.note ? ': ' + body.note : '')}
        where id = ${id} and status in ('requested', 'approved', 'failed') returning *`
      if (!r) throw new HttpError(409, `request ${id} is not open (status ${(await one(id)).status})`)
      return { request: row(r) }
    }
    case 'delete-now': {
      const id = idOf(body.id)
      const before = await one(id)
      if (!['requested', 'approved', 'failed'].includes(before.status as string)) {
        throw new HttpError(409, `request ${id} is not open (status ${before.status})`)
      }
      await sql`select plugin_account_deletion.complete_request(${id})`
      return { request: await one(id) }
    }
  }
  throw new HttpError(400, 'action must be list, approve, reject or delete-now')
}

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
    return reply(200, await run(body))
  } catch (e) {
    if (e instanceof HttpError) return reply(e.status, { error: e.message })
    console.error('account-deletion admin: database error', (e as Error).message)
    return reply(500, { error: 'database error' })
  }
})
