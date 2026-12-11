// The panel page "Subscribers" of revenuecat-sync (a ui function: only the panel calls it, never a client).
// Search a subscriber by user id or RevenueCat app user id, see the entitlements, refresh them from the
// RevenueCat API (the same code as the refresh function, sync.ts), and a chart of webhook events per day.
import {
  answer, badge, button, card, chart, empty, field, form, handler, page, stats, table, toast,
  type Answer, type Block, type Context, type Sql,
} from './ui.ts'
import { SyncError, syncSubscriber } from './sync.ts'

const UUID = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/i
interface State { user?: string; app?: string }

async function events(db: Sql): Promise<Block> {
  const rows = await db`select to_char(d, 'MM-DD') as day, count(e.id)::int as n
    from generate_series(date_trunc('day', now()) - interval '13 days', date_trunc('day', now()), interval '1 day') d
    left join plugin_revenuecat_sync.events e on e.received_at >= d and e.received_at < d + interval '1 day'
    group by d order by d`
  return chart('bar', 'Webhook events per day (14 days)', [{ name: 'events', points: rows.map((r) => ({ x: r.day, y: r.n })) }],
    { x_label: 'day', y_label: 'events' })
}

async function result(db: Sql, st: State): Promise<Block[]> {
  if (!st.user && !st.app) return []
  const rows = await db`select app_user_id, user_id, entitlement_id, product_id, store, status, will_renew, expires_at, environment, updated_at
    from plugin_revenuecat_sync.subscriptions
    where (${st.user ?? null}::uuid is not null and user_id = ${st.user ?? null}::uuid) or (${st.app ?? null}::text is not null and app_user_id = ${st.app ?? null})
    order by entitlement_id`
  const who = st.user ?? st.app ?? ''
  const [{ premium }] = st.user ? await db`select plugin_revenuecat_sync.is_premium(${st.user}) as premium` : [{ premium: rows.some((r) => ['active', 'grace', 'cancelled_active', 'paused'].includes(r.status) && (!r.expires_at || r.expires_at > new Date())) }]
  return [card(`Subscriber ${who}`, {
    blocks: [
      badge(premium ? 'premium' : 'not premium', premium ? 'ok' : 'default'),
      rows.length
        ? table([
          { key: 'entitlement_id', label: 'Entitlement', type: 'code' }, { key: 'status', label: 'Status', type: 'badge' },
          { key: 'product_id', label: 'Product' }, { key: 'store', label: 'Store' }, { key: 'will_renew', label: 'Renews', type: 'boolean' },
          { key: 'expires_at', label: 'Expires', type: 'date' }, { key: 'environment', label: 'Environment' },
        ], rows.map((r, i) => ({ id: i + 1, ...r, status: { text: r.status, tone: r.status === 'expired' ? 'default' : r.status === 'active' ? 'ok' : 'warn' } })))
        : empty('No entitlements stored', { text: 'No webhook named this subscriber yet. Refresh asks RevenueCat directly.' }),
    ],
    actions: st.user ? [button('Refresh from RevenueCat', 'refresh', { tone: 'primary', values: { user: st.user } })] : [],
  })]
}

async function draw(db: Sql, st: State): Promise<Block[]> {
  const [c] = await db`select
      count(distinct coalesce(user_id::text, app_user_id)) filter (where status in ('active', 'grace', 'cancelled_active', 'paused')
        and (expires_at is null or expires_at > now()))::int as active,
      count(*) filter (where status in ('billing_issue', 'grace'))::int as billing
    from plugin_revenuecat_sync.subscriptions`
  return [page('Subscribers', [
    stats([{ label: 'Active subscribers', value: c.active }, { label: 'Billing issues', value: c.billing, tone: c.billing ? 'warn' : 'default' }]),
    form('search', 'search', [
      field.user('user', 'User', { help: 'The Supabase user id (the RevenueCat app user id of a signed-in user).', default: st.user }),
      field.text('app_user_id', 'Or RevenueCat app user id', { max_length: 200, help: 'For an anonymous RevenueCat id ($RCAnonymousID:...).', default: st.app }),
    ], { submit: 'Search' }),
    ...await result(db, st),
    await events(db),
  ])]
}

async function run(ctx: Context<State>): Promise<Answer> {
  const { action, values: v, db } = ctx
  let st: State = { ...(ctx.state ?? {}) }
  let extra: Omit<Answer, 'ui' | 'blocks'> = {}
  if (action === 'search') {
    const user = String(v.user ?? '').trim(), app = String(v.app_user_id ?? '').trim()
    const errors: Record<string, string> = {}
    if (user && !UUID.test(user)) errors.user = 'Enter a user id (a UUID).'
    if (app.length > 200) errors.app_user_id = 'At most 200 characters.'
    if (!user && !app) errors.user = 'Enter a user id or a RevenueCat app user id.'
    if (Object.keys(errors).length) return answer(await draw(db, st), { errors, state: st })
    st = user ? { user: user.toLowerCase() } : { app }
  } else if (action === 'refresh') {
    const user = String(v.user ?? '')
    if (!UUID.test(user)) return answer(await draw(db, st), { toast: toast('Refresh needs a user id.', 'danger'), state: st })
    try {
      const r = await syncSubscriber(db, user)
      extra = { toast: toast(`Refreshed: ${r.subscriptions.length} entitlement(s), ${r.premium ? 'premium' : 'not premium'}`) }
    } catch (e) {
      if (!(e instanceof SyncError)) throw e
      extra = { toast: toast(`Refresh failed: ${e.message}`, 'danger') }
    }
    st = { user }
  }
  return answer(await draw(db, st), { ...extra, state: st })
}

handler(run)
