// The app redeems a code for the signed-in user. POST {code} -> {ok: true, code, metadata}
// or {error, reason}: 404 not_found, 409 already_redeemed / one_per_user / own_code,
// 410 disabled / expired / used_up, 429 rate_limited. POST {action: "status"} -> {redeemed: [...]}.
// The gateway checks the JWT signature.
import postgres from 'npm:postgres@3.4.5'

const sql = postgres(Deno.env.get('SUPABASE_DB_URL')!, { max: 3, prepare: false, idle_timeout: 20 })
const UUID = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/i
const STATUS: Record<string, [number, string]> = {
  not_found: [404, 'no such code'],
  disabled: [410, 'this code was disabled'],
  expired: [410, 'this code has expired'],
  used_up: [410, 'this code has no uses left'],
  already_redeemed: [409, 'you already redeemed this code'],
  one_per_user: [409, 'you already redeemed a code'],
  own_code: [409, 'you cannot redeem your own code'],
  rate_limited: [429, 'too many failed tries: wait an hour'],
}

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
  const c = claims(req)
  if (c.role !== 'authenticated' || typeof c.sub !== 'string' || !UUID.test(c.sub)) {
    return reply(401, { error: 'sign in first: this needs the JWT of a user' })
  }
  if (req.method !== 'POST') return reply(405, { error: 'use POST' })
  let b
  try {
    b = JSON.parse(await req.text())
  } catch {
    return reply(400, { error: 'the body is not valid JSON' })
  }
  if (!b || typeof b !== 'object' || Array.isArray(b)) return reply(400, { error: 'the body must be a JSON object' })
  try {
    if (b.action === 'status') {
      const rows = await sql`select r.code, r.redeemed_at, c.metadata from plugin_invite_codes.redemptions r
        join plugin_invite_codes.codes c using (code) where r.user_id = ${c.sub} order by r.redeemed_at`
      return reply(200, { redeemed: rows })
    }
    if (b.action !== undefined && b.action !== 'redeem') return reply(400, { error: 'action must be redeem or status' })
    if (typeof b.code !== 'string' || b.code.trim().length < 4 || b.code.length > 60) return reply(400, { error: 'code must be text of 4-40 characters' })
    const [{ r }] = await sql`select plugin_invite_codes.redeem(${c.sub}, ${b.code}) as r`
    if (r.ok) return reply(200, r)
    const [status, msg] = STATUS[r.reason] ?? [400, r.reason]
    return reply(status, { error: msg, reason: r.reason })
  } catch (e) {
    console.error('invite-codes redeem: database error', (e as Error).message)
    return reply(500, { error: 'the code could not be redeemed' })
  }
})
