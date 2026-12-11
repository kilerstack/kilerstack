-- Runs as the plugin login with search_path = plugin_revenuecat_sync.

-- One row per RevenueCat app user and entitlement.
create table if not exists subscriptions (
  app_user_id    text not null,
  user_id        uuid,          -- the Supabase user: app_user_id (or an alias) when it is a UUID
  entitlement_id text not null,
  product_id     text not null default '',
  store          text not null default '',
  status         text not null
                 check (status in ('active', 'grace', 'billing_issue', 'paused', 'expired', 'cancelled_active')),
  period_type    text not null default '',
  will_renew     boolean not null default false,
  purchased_at   timestamptz,
  expires_at     timestamptz,   -- null: never (a lifetime purchase)
  environment    text not null default 'production' check (environment in ('sandbox', 'production')),
  last_event_at  timestamptz not null,
  updated_at     timestamptz not null default now(),
  primary key (app_user_id, entitlement_id)
);
create index if not exists subscriptions_user on subscriptions (user_id) where user_id is not null;

-- Raw webhook events, kept 90 days (cron prune-events). The id makes a replay a no-op.
create table if not exists events (
  id          text primary key,
  event_type  text not null,
  app_user_id text not null default '',
  received_at timestamptz not null default now(),
  payload     jsonb not null
);
create index if not exists events_received on events (received_at);

create or replace view events_recent as
  select id, event_type, app_user_id, received_at from events order by received_at desc;

-- Exported (manifest exports): the app's RLS policies call it. SECURITY
-- DEFINER with a pinned search_path, so it runs with the plugin's rights only.
-- True while the user has an entitlement (any, or the named one) that is
-- active, in a billing grace period, cancelled but not yet expired, or paused
-- at the end of the period, and not past its expiry.
create or replace function is_premium(p_user uuid, p_entitlement text default null) returns boolean
language sql stable security definer set search_path = plugin_revenuecat_sync, pg_temp as $$
  select exists (
    select from plugin_revenuecat_sync.subscriptions s
     where s.user_id = p_user
       and (p_entitlement is null or s.entitlement_id = p_entitlement)
       and s.status in ('active', 'grace', 'cancelled_active', 'paused')
       and (s.expires_at is null or s.expires_at > now()))
$$;

create or replace function prune_events() returns bigint
language sql set search_path = plugin_revenuecat_sync, pg_temp as $$
  with d as (delete from events where received_at < now() - interval '90 days' returning 1) select count(*) from d
$$;
