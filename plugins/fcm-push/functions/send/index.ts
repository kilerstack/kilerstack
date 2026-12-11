// POST {user_ids?: [...], topic?, title, body, data?, ttl?, android_channel_id?}
// with the service_role key: send a notification to every device of the
// users (at most 500 devices), or to one topic. Answers one result per
// recipient. A token that FCM reports as gone is deleted.
//
// The sending code is in push.ts (the ui function has a copy).
import postgres from 'npm:postgres@3.4.5'
import { HttpError, parseInput, send } from './push.ts'

const sql = postgres(Deno.env.get('SUPABASE_DB_URL')!, { max: 3, prepare: false, idle_timeout: 20 })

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
  const raw = await req.text()
  try {
    body = JSON.parse(raw)
  } catch {
    return reply(400, { error: 'the body is not valid JSON' })
  }
  if (!body || typeof body !== 'object' || Array.isArray(body)) return reply(400, { error: 'the body must be a JSON object' })
  try {
    return reply(200, await send(sql, parseInput(body)))
  } catch (e) {
    if (e instanceof HttpError) return reply(e.status, { error: e.message })
    console.error('fcm-push send: error', (e as Error).name)
    return reply(500, { error: 'the notification could not be sent' })
  }
})
