// Read a subscriber from the RevenueCat REST API (GET {base}/v1/subscribers/{user}) and store its entitlements.
// The refresh function and the ui function both use it; each function directory has its own copy (functions
// are standalone), and a test checks that the copies match.
import type postgres from 'npm:postgres@3.4.5'

type Sql = ReturnType<typeof postgres>
type Obj = Record<string, unknown>

/** A refresh that failed, with the HTTP status the refresh function answers. */
export class SyncError extends Error {
  constructor(public status: number, message: string) {
    super(message)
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

/** syncSubscriber refreshes one user (a Supabase user id) and answers its premium flag and rows. */
export async function syncSubscriber(sql: Sql, user: string) {
  const key = Deno.env.get('PLUGIN_REVENUECAT_SYNC_REVENUECAT_API_KEY') ?? ''
  if (!key) throw new SyncError(503, 'the secret REVENUECAT_API_KEY is not set: refresh is off')
  const base = (Deno.env.get('PLUGIN_REVENUECAT_SYNC_SETTING_API_BASE') || 'https://api.revenuecat.com').replace(/\/+$/, '')
  let answer: Obj
  try {
    const r = await fetch(`${base}/v1/subscribers/${encodeURIComponent(user)}`, {
      headers: { authorization: `Bearer ${key}`, accept: 'application/json' },
      signal: AbortSignal.timeout(15000),
    })
    if (!r.ok) {
      await r.body?.cancel()
      console.error('revenuecat refresh: the API answered', r.status)
      throw new SyncError(502, `RevenueCat answered ${r.status}`)
    }
    answer = obj(await r.json())
  } catch (e) {
    if (e instanceof SyncError) throw e
    console.error('revenuecat refresh: request failed', (e as Error).name)
    throw new SyncError(502, 'RevenueCat cannot be reached')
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
    return { premium: premium as boolean, subscriptions: rows }
  } catch (e) {
    console.error('revenuecat refresh: database error', (e as Error).message)
    throw new SyncError(500, 'the subscriptions could not be stored')
  }
}
