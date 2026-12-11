// Operator API, service_role key only. POST {action, ...}:
//   {action: "create", count?, prefix?, length?, max_uses?, expires_at?, metadata?, batch?, created_by?} -> {codes: [...]}
//   {action: "disable", codes: [...]} / {action: "enable", codes: [...]}                                  -> {updated}
//   {action: "get", code}                                                   -> {code: {...}, redemptions: [...]}
//   {action: "list", batch?, limit?, offset?}                               -> {codes: [...], total}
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

class Bad extends Error {}
const int = (v: unknown, name: string, def: number) => {
  if (v === undefined || v === null) return def
  if (!Number.isInteger(v)) throw new Bad(`${name} must be a whole number`)
  return v as number
}
const codeList = (v: unknown): string[] => {
  if (!Array.isArray(v) || v.length < 1 || v.length > 1000 || !v.every((x) => typeof x === 'string')) throw new Bad('codes must be a list of 1-1000 codes')
  return (v as string[]).map((x) => x.trim().toUpperCase())
}

async function run(b: Record<string, unknown>) {
  switch (b.action) {
    case 'create': {
      if (b.created_by !== undefined && b.created_by !== null && (typeof b.created_by !== 'string' || !UUID.test(b.created_by))) throw new Bad('created_by must be a user id')
      if (b.expires_at !== undefined && b.expires_at !== null && (typeof b.expires_at !== 'string' || isNaN(Date.parse(b.expires_at)))) throw new Bad('expires_at must be an ISO time')
      if (b.prefix !== undefined && typeof b.prefix !== 'string') throw new Bad('prefix must be text')
      if (b.batch !== undefined && typeof b.batch !== 'string') throw new Bad('batch must be text')
      const rows = await sql`select plugin_invite_codes.create_batch(${int(b.count, 'count', 1)}, ${((b.prefix as string) ?? '').toUpperCase()},
        ${int(b.length, 'length', 8)}, ${int(b.max_uses, 'max_uses', 1)}, ${(b.expires_at as string) ?? null}::timestamptz,
        ${b.metadata === undefined || b.metadata === null ? null : sql.json(b.metadata as never)}, ${(b.batch as string) ?? ''},
        ${(b.created_by as string) ?? null}::uuid) as code`
      return { codes: rows.map((r) => r.code) }
    }
    case 'disable':
    case 'enable': {
      const r = await sql`update plugin_invite_codes.codes set disabled = ${b.action === 'disable'} where code = any(${codeList(b.codes)})`
      return { updated: r.count }
    }
    case 'get': {
      if (typeof b.code !== 'string') throw new Bad('code is required')
      const [c] = await sql`select * from plugin_invite_codes.codes where code = ${b.code.trim().toUpperCase()}`
      if (!c) return { code: null, redemptions: [] }
      const red = await sql`select user_id, redeemed_at from plugin_invite_codes.redemptions where code = ${c.code} order by redeemed_at`
      return { code: c, redemptions: red }
    }
    case 'list': {
      const batch = typeof b.batch === 'string' ? b.batch : null
      const limit = Math.min(1000, Math.max(1, int(b.limit, 'limit', 100))), offset = Math.max(0, int(b.offset, 'offset', 0))
      const [{ total }] = await sql`select count(*)::int as total from plugin_invite_codes.codes where ${batch}::text is null or batch = ${batch}`
      const codes = await sql`select * from plugin_invite_codes.codes where ${batch}::text is null or batch = ${batch}
        order by created_at desc, code limit ${limit} offset ${offset}`
      return { codes, total }
    }
    default:
      throw new Bad('action must be create, disable, enable, get or list')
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
  try {
    return reply(200, await run(body))
  } catch (e) {
    if (e instanceof Bad) return reply(400, { error: e.message })
    const err = e as { code?: string; message?: string }
    if (err.code === '22023') return reply(400, { error: err.message })
    console.error('invite-codes admin: database error', err.message)
    return reply(500, { error: 'the codes could not be changed' })
  }
})
