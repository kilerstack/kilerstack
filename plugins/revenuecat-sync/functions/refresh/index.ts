// POST: read the signed-in user's entitlements from the RevenueCat REST API
// (GET {api_base}/v1/subscribers/{user id}) and store them. Use it after a
// purchase or a restore, when the app should not wait for the webhook. Needs
// the secret REVENUECAT_API_KEY. The gateway checks the JWT and adds CORS.
import postgres from 'npm:postgres@3.4.5'

const sql = postgres(Deno.env.get('SUPABASE_DB_URL')!, { max: 2, prepare: false, idle_timeout: 20 })
const UUID = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/i

type Obj = Record<string, unknown>

function reply(status: number, body: unknown) {
  return new Response(JSON.stringify(body), { status, headers: { 'content-type': 'application/json' } })
}

function claims(req: Request): Obj {
  const auth = req.headers.get('authorization')
  const token = auth ? auth.replace(/^Bearer\s+/i, '') : req.headers.get('apikey') ?? ''
  const part = token.split('.')[1] ?? ''
  try {
    return JSON.parse(atob(part.replace(/-/g, '+').replace(/_/g, '/').padEnd(Math.ceil(part.length / 4) * 4, '=')))
  } catch {
    return {}
  }
}

const obj = (v: unknown): Obj => (v && typeof v === 'object' && !Array.isArray(v) ? (v as Obj) : {})
const date = (v: unknown) => (typeof v === 'string' && !Number.isNaN(Date.parse(v)) ? new Date(v) : null)
const str = (v: unknown) => (typeof v === 'string' ? v : '')

// entitlementRow maps one entitlement of the subscriber answer to a row.
function entitlementRow(ent: Obj, subs: Obj, now: number) {
  const product = str(ent.product_identifier)
  const sub = obj(subs[product])
  const expires = date(ent.expires_date)
  const grace = date(ent.grace_period_expires_date ?? sub.grace_period_expires_date)
  const expired = expires !== null && expires.getTime() <= now && !(grace && grace.getTime() > now)
  let status = 'active'
  if (expired) status = 'expired'
  else if (sub.billing_issues_detected_at && grace && grace.getTime() > now) status = 'grace'
  else if (sub.billing_issues_detected_at) status = 'billing_issue'
  else if (sub.unsubscribe_detected_at) status = 'cancelled_active'
  return {
    product,
    store: str(sub.store).toLowerCase(),
    status,
    periodType: str(sub.period_type).toLowerCase(),
    willRenew: !expired && expires !== null && !sub.unsubscribe_detected_at,
    purchased: date(ent.purchase_date ?? sub.purchase_date),
    expires: status === 'grace' ? grace : expires,
    env: sub.is_sandbox === true ? 'sandbox' : 'production',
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
  if (req.method !== 'POST') return reply(405, { error: 'use POST' })
  const key = Deno.env.get('PLUGIN_REVENUECAT_SYNC_REVENUECAT_API_KEY') ?? ''
  if (!key) return reply(503, { error: 'the secret REVENUECAT_API_KEY is not set: refresh is off' })
  const base = (Deno.env.get('PLUGIN_REVENUECAT_SYNC_SETTING_API_BASE') || 'https://api.revenuecat.com').replace(/\/+$/, '')
  const user = c.sub

  let answer: Obj
  try {
    const r = await fetch(`${base}/v1/subscribers/${encodeURIComponent(user)}`, {
      headers: { authorization: `Bearer ${key}`, accept: 'application/json' },
      signal: AbortSignal.timeout(15000),
    })
    if (!r.ok) {
      await r.body?.cancel()
      console.error('revenuecat refresh: the API answered', r.status)
      return reply(502, { error: `RevenueCat answered ${r.status}` })
    }
    answer = obj(await r.json())
  } catch (e) {
    console.error('revenuecat refresh: request failed', (e as Error).name)
    return reply(502, { error: 'RevenueCat cannot be reached' })
  }
  const subscriber = obj(answer.subscriber)
  const ents = obj(subscriber.entitlements), subs = obj(subscriber.subscriptions)
  const now = Date.now()
  try {
    await sql.begin(async (tx) => {
      const names = Object.keys(ents).filter((n) => n.length > 0 && n.length <= 200)
      for (const name of names) {
        const e = entitlementRow(obj(ents[name]), subs, now)
        await tx`
          insert into plugin_revenuecat_sync.subscriptions as s (app_user_id, user_id, entitlement_id, product_id, store, status,
            period_type, will_renew, purchased_at, expires_at, environment, last_event_at)
          values (${user}, ${user}::uuid, ${name}, ${e.product}, ${e.store}, ${e.status}, ${e.periodType}, ${e.willRenew},
            ${e.purchased}, ${e.expires}, ${e.env}, now())
          on conflict (app_user_id, entitlement_id) do update set user_id = excluded.user_id, product_id = excluded.product_id,
            store = excluded.store, status = excluded.status, period_type = excluded.period_type, will_renew = excluded.will_renew,
            purchased_at = excluded.purchased_at, expires_at = excluded.expires_at, environment = excluded.environment,
            last_event_at = now(), updated_at = now()`
      }
      // An entitlement RevenueCat no longer lists is over.
      await tx`update plugin_revenuecat_sync.subscriptions set status = 'expired', will_renew = false, last_event_at = now(), updated_at = now()
        where app_user_id = ${user} and status <> 'expired' and not (entitlement_id = any(${names}))`
    })
    const rows = await sql`
      select entitlement_id, product_id, store, status, period_type, will_renew, purchased_at, expires_at, environment, updated_at
        from plugin_revenuecat_sync.subscriptions where user_id = ${user} order by entitlement_id`
    const [{ premium }] = await sql`select plugin_revenuecat_sync.is_premium(${user}) as premium`
    return reply(200, { premium, subscriptions: rows })
  } catch (e) {
    console.error('revenuecat refresh: database error', (e as Error).message)
    return reply(500, { error: 'the subscriptions could not be stored' })
  }
})
