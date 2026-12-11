// The inbox API of the app (user JWT). POST {action, ...}:
//   {action: "list", limit?, before?, unread_only?}   newest first: {items, unread, next_before}
//   {action: "read", ids: [...]}                       mark up to 100 messages read: {updated}
//   {action: "read_all"}                               mark every message read: {updated}
//   {action: "unread_count"}                           {unread}
// The gateway checks the JWT signature. Each call runs in a transaction with
// the caller's claims in request.jwt.claims, and the row policy of the table
// limits it to the caller's messages (see sql/001_init.sql).
import postgres from 'npm:postgres@3.4.5'

const sql = postgres(Deno.env.get('SUPABASE_DB_URL')!, { max: 3, prepare: false, idle_timeout: 20 })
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

class Bad extends Error {}

const ids = (v: unknown): number[] => {
  if (!Array.isArray(v) || v.length < 1 || v.length > 100 || !v.every((x) => Number.isSafeInteger(x) && x > 0)) {
    throw new Bad('ids must be a list of 1-100 message ids')
  }
  return v as number[]
}

const item = (r: Record<string, unknown>) => ({ ...r, id: Number(r.id) })

Deno.serve(async (req) => {
  const c = claims(req)
  if (c.role !== 'authenticated' || typeof c.sub !== 'string' || !UUID.test(c.sub)) {
    return reply(401, { error: 'sign in first: this needs the JWT of a user' })
  }
  if (req.method !== 'POST') return reply(405, { error: 'use POST' })
  let body
  try {
    body = JSON.parse(await req.text())
  } catch {
    return reply(400, { error: 'the body is not valid JSON' })
  }
  if (!body || typeof body !== 'object' || Array.isArray(body)) return reply(400, { error: 'the body must be a JSON object' })
  try {
    const out = await sql.begin(async (tx) => {
      // Only the claims the row policy needs: the user id and the role.
      await tx`select set_config('request.jwt.claims', ${JSON.stringify({ sub: c.sub, role: 'authenticated' })}, true)`
      switch (body.action) {
        case 'list': {
          const limit = body.limit ?? 20
          if (!Number.isInteger(limit) || limit < 1 || limit > 100) throw new Bad('limit must be 1-100')
          if (body.before !== undefined && (!Number.isSafeInteger(body.before) || body.before < 1)) throw new Bad('before must be a message id')
          if (body.unread_only !== undefined && typeof body.unread_only !== 'boolean') throw new Bad('unread_only must be true or false')
          const before = body.before ?? null
          const rows = await tx`select id, title, body, data, created_at, read_at from plugin_notification_inbox.items
            where (${before}::bigint is null or id < ${before}::bigint) and (${!body.unread_only} or read_at is null)
            order by id desc limit ${limit + 1}`
          const [{ unread }] = await tx`select count(*)::int as unread from plugin_notification_inbox.items where read_at is null`
          const page = rows.slice(0, limit).map(item)
          return { items: page, unread, next_before: rows.length > limit ? page[page.length - 1].id : null }
        }
        case 'read': {
          const r = await tx`update plugin_notification_inbox.items set read_at = now() where id = any(${ids(body.ids)}) and read_at is null`
          return { updated: r.count }
        }
        case 'read_all': {
          const r = await tx`update plugin_notification_inbox.items set read_at = now() where read_at is null`
          return { updated: r.count }
        }
        case 'unread_count': {
          const [{ unread }] = await tx`select count(*)::int as unread from plugin_notification_inbox.items where read_at is null`
          return { unread }
        }
        default:
          throw new Bad('action must be list, read, read_all or unread_count')
      }
    })
    return reply(200, out)
  } catch (e) {
    if (e instanceof Bad) return reply(400, { error: e.message })
    console.error('notification-inbox api: database error', (e as Error).message)
    return reply(500, { error: 'the inbox could not be read' })
  }
})
