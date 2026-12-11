# revenuecat-sync

Keeps the subscriptions of your users in the project database, from RevenueCat webhooks, and gives the app's own SQL
a check: `plugin_revenuecat_sync.is_premium(user_id)`. Use it in RLS policies so premium rows are premium on the
server, not only in the app.

The app must log in to RevenueCat with the Supabase user id (`Purchases.logIn(session.user.id)`): the RevenueCat app
user id is then a UUID, and the plugin links it to the user. Anonymous RevenueCat ids are stored too; an alias that is
a UUID links them.

## Permissions and why

| Permission | Why |
|---|---|
| `net:api.revenuecat.com` | The `refresh` function reads a subscriber from the RevenueCat REST API. No other host. |
| `cron` | The job `prune-events` deletes raw webhook events older than 90 days (daily, 03:15 UTC). |
| `exports: plugin_revenuecat_sync.is_premium(uuid, text)` | The app's roles (`anon`, `authenticated`, `service_role`, `postgres`) may call this one function, for RLS. Nothing else of the plugin schema is visible to them. |

The plugin does not read `auth.users`.

## Settings and secrets

| Key | Kind | Default | What it does |
|---|---|---|---|
| `REVENUECAT_WEBHOOK_AUTH` | secret, required | - | The value of the **Authorization header** in the RevenueCat webhook settings. A request without it gets 401. |
| `REVENUECAT_API_KEY` | secret, optional | - | A secret REST API key (`sk_...`). Only `refresh` needs it. |
| `default_entitlement` | setting | `premium` | The entitlement of an event that names none (a product not attached to an entitlement). |
| `api_base` | setting (url) | `https://api.revenuecat.com` | Where `refresh` sends its request. Another host also needs a `net:` permission. |

## Set up RevenueCat

1. Install the plugin and set `REVENUECAT_WEBHOOK_AUTH` to a long random value (`openssl rand -hex 32`).
2. In RevenueCat, **Integrations > Webhooks > Add**: URL `https://<your host>/functions/v1/revenuecat-sync-webhook`
   (path mode: `https://<host>/p/<ref>/functions/v1/revenuecat-sync-webhook`), Authorization header: the same value.
3. Send a test event from RevenueCat. The page **Overview** lists it.

## Client API

### RLS with `is_premium`

```sql
-- Any active entitlement:
create policy "premium lessons" on public.lessons for select to authenticated
  using (plugin_revenuecat_sync.is_premium((select auth.uid())));
-- One entitlement:
create policy "pro exports" on public.exports for insert to authenticated
  with check (plugin_revenuecat_sync.is_premium((select auth.uid()), 'pro'));
```

`is_premium(user_id uuid, entitlement text default null)` is true while the user has an entitlement (any, or the named
one) whose status is `active`, `grace`, `cancelled_active` or `paused` and that has not expired (`expires_at` null
means a lifetime purchase). Then the app reads premium data with plain supabase-js:

```ts
const { data } = await supabase.from('lessons').select('*') // only premium users get the premium rows
```

### `GET /functions/v1/revenuecat-sync-status` (user JWT)

```ts
const { data } = await supabase.functions.invoke('revenuecat-sync-status', { method: 'GET' })
// { premium: true, subscriptions: [{ entitlement_id: 'premium', product_id: 'monthly', store: 'app_store',
//   status: 'active', period_type: 'normal', will_renew: true, purchased_at, expires_at, environment: 'production' }] }
```

### `POST /functions/v1/revenuecat-sync-refresh` (user JWT)

Reads the user's entitlements from RevenueCat now and stores them. Call it after a purchase or a restore when the app
should not wait for the webhook. Answers like `status`; 503 when `REVENUECAT_API_KEY` is not set, 502 when RevenueCat
fails.

```ts
const info = await Purchases.purchasePackage(pkg)
await supabase.functions.invoke('revenuecat-sync-refresh', { method: 'POST' })
```

With `fetch`: ``fetch(`${SUPABASE_URL}/functions/v1/revenuecat-sync-status`, { headers: { apikey, authorization: `Bearer ${token}` } })``.

Errors answer `{"error": "..."}` with status 400, 401, 405, 413, 500, 502 or 503.

## Panel

Besides the Overview page, the page **Subscribers** comes from the ui function `revenuecat-sync-ui` (only the panel
can call it: `/functions/v1/revenuecat-sync-ui` answers 404). Search a subscriber by Supabase user id or by
RevenueCat app user id; the card shows `is_premium` and the stored entitlements. **Refresh from RevenueCat** runs
the same code as the refresh function (`sync.ts`, so it needs `REVENUECAT_API_KEY`). A chart shows the webhook
events of the last 14 days. The plugin has no `read:auth.users` permission, so the user field takes a user id
(no e-mail search).

## How it works

- `webhook` (no JWT; the Authorization header is the check, compared in constant time, with or without `Bearer `)
  stores each event in `plugin_revenuecat_sync.events` by `event.id` (a replay is a no-op), then updates
  `plugin_revenuecat_sync.subscriptions`, one row per app user and entitlement, in the same transaction. A row
  ignores an event older than its `last_event_at` (out-of-order delivery).
- Event types: `INITIAL_PURCHASE`, `RENEWAL`, `PRODUCT_CHANGE` (the new product), `UNCANCELLATION`,
  `SUBSCRIPTION_EXTENDED`: active. `NON_RENEWING_PURCHASE`, `TEMPORARY_ENTITLEMENT_GRANT`: active, no renewal.
  `CANCELLATION`: `cancelled_active` until it expires (a refund expires at once). `BILLING_ISSUE`: `grace` until the
  grace period ends, else `billing_issue`. `SUBSCRIPTION_PAUSED`: `paused` (access stays to the end of the period).
  `EXPIRATION`: `expired`. `TRANSFER`: the rows move from `transferred_from` to `transferred_to`. `TEST` and others:
  stored only.
- `user_id` is the first UUID among `app_user_id`, `original_app_user_id` and `aliases`.
- The page **Overview** shows active subscribers, entitlements that end in 7 days without renewal, billing issues,
  events in 24 hours and the latest events.

## Limits

- The webhook answers 500 when the database fails; RevenueCat then retries.
- `refresh` trusts RevenueCat's state at that moment; a webhook event from before it does not undo it.
- `events.payload` keeps each raw event for 90 days, with the subscriber attributes RevenueCat sends (an e-mail, if
  your app sets `$email`).
- One RevenueCat project per kilerstack project. Prices, offerings and virtual currencies are not stored.
