-- Runs as the plugin login with search_path = plugin_fcm_push.

-- One row per device token. A token belongs to the user who registered it last.
create table if not exists devices (
  id           bigint generated always as identity primary key,
  user_id      uuid not null,
  token        text not null unique,
  platform     text not null check (platform in ('ios', 'android', 'web')),
  app_version  text not null default '',
  locale       text not null default '',
  created_at   timestamptz not null default now(),
  last_seen_at timestamptz not null default now()
);
create index if not exists devices_user on devices (user_id);
create index if not exists devices_seen on devices (last_seen_at);

-- One row per recipient of a send. It names the device by id, never by token.
create table if not exists log (
  id       bigint generated always as identity primary key,
  sent_at  timestamptz not null default now(),
  user_id  uuid,
  token_id bigint,
  topic    text,
  title    text not null default '',
  status   text not null check (status in ('sent', 'failed', 'unregistered')),
  error    text not null default ''
);
create index if not exists log_sent on log (sent_at);

create or replace view recent_log as
  select id, sent_at, status, user_id, token_id, topic, title, error from log order by sent_at desc, id desc limit 20;

-- The trigger on auth.users (manifest triggers): a deleted user's devices go.
-- SECURITY DEFINER and owned by the plugin login, as the standard requires.
create or replace function on_user_delete() returns trigger
language plpgsql security definer set search_path = plugin_fcm_push, pg_temp as $$
begin
  delete from plugin_fcm_push.devices where user_id = old.id;
  return old;
end
$$;

-- Daily (cron prune): devices not seen for 60 days, log rows older than 30 days.
create or replace function prune() returns void
language sql set search_path = plugin_fcm_push, pg_temp as $$
  delete from plugin_fcm_push.devices where last_seen_at < now() - interval '60 days';
  delete from plugin_fcm_push.log where sent_at < now() - interval '30 days';
$$;
