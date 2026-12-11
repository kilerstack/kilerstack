// Operator API, service_role key only. POST {action: "send", segment, title, body?, data?}:
//   segment {"kind": "user", "user_id"} | {"kind": "users", "user_ids": [...]} | {"kind": "all"}
//           | {"kind": "email_domain", "domain": "example.com"}
// Answers {send_id, recipients, push}. The gateway checks the JWT signature.
import postgres from 'npm:postgres@3.4.5'

const sql = postgres(Deno.env.get('SUPABASE_DB_URL')!, { max: 2, prepare: false, idle_timeout: 20 })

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
  let body
  try {
    body = JSON.parse(await req.text())
  } catch {
    return reply(400, { error: 'the body is not valid JSON' })
  }
  if (!body || typeof body !== 'object' || Array.isArray(body)) return reply(400, { error: 'the body must be a JSON object' })
  if (body.action !== 'send') return reply(400, { error: 'action must be send' })
  if (!body.segment || typeof body.segment !== 'object' || Array.isArray(body.segment)) return reply(400, { error: 'segment must be an object' })
  if (typeof body.title !== 'string') return reply(400, { error: 'title is required: text of at most 200 characters' })
  if (body.body !== undefined && typeof body.body !== 'string') return reply(400, { error: 'body must be text' })
  try {
    const [{ r }] = await sql`select plugin_notification_inbox.send_to(${sql.json(body.segment)}, ${body.title}, ${body.body ?? ''},
      ${body.data === undefined || body.data === null ? null : sql.json(body.data)}, 'admin', 'service_role') as r`
    return reply(200, { ...r, send_id: Number(r.send_id) })
  } catch (e) {
    const err = e as { code?: string; message?: string }
    if (err.code === '22023') return reply(400, { error: err.message })
    console.error('notification-inbox admin: database error', err.message)
    return reply(500, { error: 'the message could not be sent' })
  }
})
