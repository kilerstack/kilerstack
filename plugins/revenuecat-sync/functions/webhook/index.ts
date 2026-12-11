// RevenueCat webhook: POST {api_version, event: {...}}. RevenueCat sends the
// Authorization header set in its webhook settings; it must equal the secret
// REVENUECAT_WEBHOOK_AUTH (constant-time compare, with or without "Bearer ").
// A replayed event id is a no-op; an event older than the stored state of an
// entitlement does not change it. An accepted event answers 200 at once.
import postgres from 'npm:postgres@3.4.5'

const sql = postgres(Deno.env.get('SUPABASE_DB_URL')!, { max: 3, prepare: false, idle_timeout: 20 })
const UUID = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/i
const MAX_BODY = 256 << 10

type Event = Record<string, unknown>

function reply(status: number, body: unknown) {
  return new Response(JSON.stringify(body), { status, headers: { 'content-type': 'application/json' } })
}

// sameSecret compares two strings in constant time (their SHA-256 digests).
async function sameSecret(a: string, b: string) {
  const enc = new TextEncoder()
  const [x, y] = await Promise.all([crypto.subtle.digest('SHA-256', enc.encode(a)), crypto.subtle.digest('SHA-256', enc.encode(b))])
  const u = new Uint8Array(x), v = new Uint8Array(y)
  let diff = 0
  for (let i = 0; i < u.length; i++) diff |= u[i] ^ v[i]
  return diff === 0
}

const stripBearer = (s: string) => s.trim().replace(/^Bearer\s+/i, '').trim()
const str = (v: unknown) => (typeof v === 'string' ? v : '')
const ms = (v: unknown) => (typeof v === 'number' && Number.isFinite(v) ? new Date(v) : null)
const strings = (v: unknown) => (Array.isArray(v) ? v.filter((x): x is string => typeof x === 'string' && x !== '') : [])

// userOf is the first UUID among the ids of the event: the Supabase user.
const userOf = (ids: string[]) => ids.find((id) => UUID.test(id)) ?? null

// stateOf maps an event type to the new state of its entitlements; null: no change.
function stateOf(ev: Event, now: number): { status: string; willRenew: boolean | null; expires?: Date | null } | null {
  const exp = ms(ev.expiration_at_ms)
  switch (ev.type) {
    case 'INITIAL_PURCHASE':
    case 'RENEWAL':
    case 'PRODUCT_CHANGE':
    case 'UNCANCELLATION':
    case 'SUBSCRIPTION_EXTENDED':
      return { status: 'active', willRenew: true }
    case 'NON_RENEWING_PURCHASE':
    case 'TEMPORARY_ENTITLEMENT_GRANT':
      return { status: 'active', willRenew: false }
    case 'CANCELLATION':
      // Still active until it expires; a refund comes with an expiry in the past.
      return { status: exp && exp.getTime() <= now ? 'expired' : 'cancelled_active', willRenew: false }
    case 'BILLING_ISSUE': {
      const grace = ms(ev.grace_period_expiration_at_ms)
      return grace && grace.getTime() > now ? { status: 'grace', willRenew: null, expires: grace } : { status: 'billing_issue', willRenew: null }
    }
    case 'SUBSCRIPTION_PAUSED':
      // Paused at the end of the period: access stays until then (EXPIRATION follows).
      return { status: 'paused', willRenew: false }
    case 'EXPIRATION':
      return { status: 'expired', willRenew: false }
  }
  return null // TEST and others: stored, no state change
}

async function apply(tx: postgres.TransactionSql, ev: Event, defaultEnt: string) {
  const ts = ms(ev.event_timestamp_ms) ?? new Date()
  if (ev.type === 'TRANSFER') {
    const from = strings(ev.transferred_from), to = strings(ev.transferred_to)
    if (!from.length || !to.length) return { changed: 0 }
    const target = to[0], targetUser = userOf(to)
    const rows = await tx`
      with moved as (delete from plugin_revenuecat_sync.subscriptions where app_user_id = any(${from}) and app_user_id <> ${target} returning *)
      insert into plugin_revenuecat_sync.subscriptions as s (app_user_id, user_id, entitlement_id, product_id, store, status,
        period_type, will_renew, purchased_at, expires_at, environment, last_event_at)
      select ${target}, ${targetUser}::uuid, entitlement_id, product_id, store, status, period_type, will_renew, purchased_at,
             expires_at, environment, greatest(last_event_at, ${ts}) from moved
      on conflict (app_user_id, entitlement_id) do update set user_id = excluded.user_id, product_id = excluded.product_id,
        store = excluded.store, status = excluded.status, period_type = excluded.period_type, will_renew = excluded.will_renew,
        purchased_at = excluded.purchased_at, expires_at = excluded.expires_at, environment = excluded.environment,
        last_event_at = excluded.last_event_at, updated_at = now()
      where s.last_event_at <= excluded.last_event_at
      returning entitlement_id`
    return { changed: rows.length }
  }
  const state = stateOf(ev, Date.now())
  if (!state) return { changed: 0 }
  const appUser = str(ev.app_user_id)
  const user = userOf([appUser, str(ev.original_app_user_id), ...strings(ev.aliases)])
  const ents = strings(ev.entitlement_ids).length ? strings(ev.entitlement_ids) : str(ev.entitlement_id) ? [str(ev.entitlement_id)] : [defaultEnt]
  const product = ev.type === 'PRODUCT_CHANGE' && str(ev.new_product_id) ? str(ev.new_product_id) : str(ev.product_id)
  const hasExpiry = 'expires' in state || 'expiration_at_ms' in ev
  const expires = 'expires' in state ? state.expires ?? null : ms(ev.expiration_at_ms)
  const env = str(ev.environment).toLowerCase() === 'sandbox' ? 'sandbox' : 'production'
  let changed = 0, ignored = 0
  for (const ent of ents) {
    const rows = await tx`
      insert into plugin_revenuecat_sync.subscriptions as s (app_user_id, user_id, entitlement_id, product_id, store, status,
        period_type, will_renew, purchased_at, expires_at, environment, last_event_at)
      values (${appUser}, ${user}::uuid, ${ent}, ${product}, ${str(ev.store).toLowerCase()}, ${state.status},
        ${str(ev.period_type).toLowerCase()}, ${state.willRenew ?? false}, ${ms(ev.purchased_at_ms)}, ${expires}, ${env}, ${ts})
      on conflict (app_user_id, entitlement_id) do update set
        user_id = coalesce(excluded.user_id, s.user_id),
        product_id = coalesce(nullif(excluded.product_id, ''), s.product_id),
        store = coalesce(nullif(excluded.store, ''), s.store),
        status = excluded.status,
        period_type = coalesce(nullif(excluded.period_type, ''), s.period_type),
        will_renew = coalesce(${state.willRenew}::boolean, s.will_renew),
        purchased_at = coalesce(excluded.purchased_at, s.purchased_at),
        expires_at = case when ${hasExpiry}::boolean then excluded.expires_at else s.expires_at end,
        environment = excluded.environment,
        last_event_at = excluded.last_event_at,
        updated_at = now()
      where s.last_event_at <= excluded.last_event_at
      returning entitlement_id`
    if (rows.length) changed++
    else ignored++
  }
  return { changed, ignored }
}

Deno.serve(async (req) => {
  // Read the whole body before any answer: the builtin runtime can fail the next
  // request when a function answers with the request body unread.
  const raw = await req.text()
  if (req.method !== 'POST') return reply(405, { error: 'use POST' })
  const secret = Deno.env.get('PLUGIN_REVENUECAT_SYNC_REVENUECAT_WEBHOOK_AUTH') ?? ''
  if (!secret) return reply(503, { error: 'the secret REVENUECAT_WEBHOOK_AUTH is not set' })
  if (!(await sameSecret(stripBearer(req.headers.get('authorization') ?? ''), stripBearer(secret)))) {
    return reply(401, { error: 'the Authorization header does not match REVENUECAT_WEBHOOK_AUTH' })
  }
  if (raw.length > MAX_BODY) return reply(413, { error: 'the body is larger than 256 KB' })
  let body
  try {
    body = JSON.parse(raw)
  } catch {
    return reply(400, { error: 'the body is not valid JSON' })
  }
  const ev = body?.event
  if (!ev || typeof ev !== 'object' || Array.isArray(ev)) return reply(400, { error: 'the body has no event object' })
  const id = str(ev.id), type = str(ev.type)
  if (!id || id.length > 200) return reply(400, { error: 'event.id is required' })
  if (!/^[A-Z_]{1,64}$/.test(type)) return reply(400, { error: 'event.type is required' })
  if (type !== 'TRANSFER' && type !== 'TEST' && !str(ev.app_user_id)) return reply(400, { error: 'event.app_user_id is required' })
  const defaultEnt = Deno.env.get('PLUGIN_REVENUECAT_SYNC_SETTING_DEFAULT_ENTITLEMENT') || 'premium'
  try {
    const out = await sql.begin(async (tx) => {
      const fresh = await tx`insert into plugin_revenuecat_sync.events (id, event_type, app_user_id, payload)
        values (${id}, ${type}, ${str(ev.app_user_id)}, ${tx.json(body)}) on conflict (id) do nothing returning id`
      if (!fresh.length) return { duplicate: true }
      return await apply(tx, ev, defaultEnt)
    })
    return reply(200, { ok: true, id, type, ...out })
  } catch (e) {
    console.error('revenuecat webhook: database error', type, (e as Error).message)
    return reply(500, { error: 'the event could not be stored; RevenueCat will retry' })
  }
})
