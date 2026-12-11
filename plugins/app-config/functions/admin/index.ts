// Operator API: edit flags and config values. POST {action, ...} with the
// service_role key as the JWT (the gateway checks the signature; this
// function checks the role). The gateway adds the CORS headers.
//
//   {action: "list"}
//   {action: "set_flag", name, enabled?, rollout_percent?, description?}
//   {action: "delete_flag", name}
//   {action: "set_config", key, value, description?}
//   {action: "delete_config", key}
import postgres from 'npm:postgres@3.4.5'

const sql = postgres(Deno.env.get('SUPABASE_DB_URL')!, { max: 2, prepare: false, idle_timeout: 20 })
const NAME = /^[A-Za-z0-9_.-]{1,64}$/

function reply(status: number, body: unknown) {
  return new Response(JSON.stringify(body), { status, headers: { 'content-type': 'application/json' } })
}

// roleOf reads the role claim of the JWT the gateway verified (Authorization, or apikey without it).
function roleOf(req: Request): string | null {
  const auth = req.headers.get('authorization')
  const token = auth ? auth.replace(/^Bearer\s+/i, '') : req.headers.get('apikey') ?? ''
  const part = token.split('.')[1]
  if (!part) return null
  try {
    const claims = JSON.parse(atob(part.replace(/-/g, '+').replace(/_/g, '/').padEnd(Math.ceil(part.length / 4) * 4, '=')))
    return typeof claims.role === 'string' ? claims.role : null
  } catch {
    return null
  }
}

class BadRequest extends Error {}

function text(v: unknown, field: string, max: number): string {
  if (v === undefined || v === null) return ''
  if (typeof v !== 'string' || v.length > max) throw new BadRequest(`${field} must be text of at most ${max} characters`)
  return v
}

function name(v: unknown, field: string): string {
  if (typeof v !== 'string' || !NAME.test(v)) throw new BadRequest(`${field} must match [A-Za-z0-9_.-]{1,64}`)
  return v
}

async function run(body: Record<string, unknown>) {
  switch (body.action) {
    case 'list': {
      const flags = await sql`select name, enabled, rollout_percent, description, updated_at from plugin_app_config.flags order by name`
      const config = await sql`select key, value, description, updated_at from plugin_app_config.config order by key`
      return { flags, config }
    }
    case 'set_flag': {
      const n = name(body.name, 'name')
      if (body.enabled !== undefined && typeof body.enabled !== 'boolean') throw new BadRequest('enabled must be true or false')
      const pct = body.rollout_percent
      if (pct !== undefined && (typeof pct !== 'number' || !Number.isInteger(pct) || pct < 0 || pct > 100)) {
        throw new BadRequest('rollout_percent must be a whole number from 0 to 100')
      }
      const desc = body.description === undefined ? null : text(body.description, 'description', 500)
      const [flag] = await sql`
        insert into plugin_app_config.flags (name, enabled, rollout_percent, description)
        values (${n}, ${body.enabled ?? false}, ${pct ?? 100}, ${desc ?? ''})
        on conflict (name) do update set
          enabled = coalesce(${body.enabled ?? null}::boolean, flags.enabled),
          rollout_percent = coalesce(${pct ?? null}::int, flags.rollout_percent),
          description = coalesce(${desc}::text, flags.description),
          updated_at = now()
        returning name, enabled, rollout_percent, description, updated_at`
      return { flag }
    }
    case 'delete_flag': {
      const n = name(body.name, 'name')
      const r = await sql`delete from plugin_app_config.flags where name = ${n}`
      return { deleted: r.count }
    }
    case 'set_config': {
      const k = name(body.key, 'key')
      if (body.value === undefined) throw new BadRequest('value is required (any JSON value)')
      const raw = JSON.stringify(body.value)
      if (raw.length > 16384) throw new BadRequest('value is larger than 16 KB')
      const desc = body.description === undefined ? null : text(body.description, 'description', 500)
      const [config] = await sql`
        insert into plugin_app_config.config (key, value, description) values (${k}, ${sql.json(body.value as Parameters<typeof sql.json>[0])}, ${desc ?? ''})
        on conflict (key) do update set value = excluded.value,
          description = coalesce(${desc}::text, config.description), updated_at = now()
        returning key, value, description, updated_at`
      return { config }
    }
    case 'delete_config': {
      const k = name(body.key, 'key')
      const r = await sql`delete from plugin_app_config.config where key = ${k}`
      return { deleted: r.count }
    }
  }
  throw new BadRequest('action must be list, set_flag, delete_flag, set_config or delete_config')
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
    if (e instanceof BadRequest) return reply(400, { error: e.message })
    console.error('app-config admin: database error', (e as Error).message)
    return reply(500, { error: 'database error' })
  }
})
