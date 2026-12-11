-- Runs as the plugin login with search_path = plugin_feedback.

-- One row per report. The reporter's address is never stored: ip_hash is a
-- SHA-256 of the address and a random salt of this install, for the rate limit.
create table if not exists items (
  id              bigint generated always as identity primary key,
  created_at      timestamptz not null default now(),
  category        text not null,
  message         text not null check (length(message) between 1 and 20000),
  app_version     text not null default '' check (length(app_version) <= 50),
  device          text not null default '' check (length(device) <= 200),
  user_id         uuid,
  contact         text not null default '' check (length(contact) <= 254),
  screenshot_path text not null default '' check (length(screenshot_path) <= 512),
  status          text not null default 'new' check (status in ('new', 'triaged', 'in_progress', 'done', 'wontfix')),
  note            text not null default '' check (length(note) <= 4000),
  ip_hash         text not null default '',
  updated_at      timestamptz not null default now()
);
create index if not exists items_status on items (status, id desc);
create index if not exists items_user_time on items (user_id, created_at) where user_id is not null;
create index if not exists items_ip_time on items (ip_hash, created_at);

create table if not exists salt (
  id    boolean primary key default true check (id),
  value text not null
);
insert into salt (value) values (encode(sha256(convert_to(gen_random_uuid()::text || clock_timestamp()::text, 'utf8')), 'hex'))
  on conflict (id) do nothing;

-- submit stores one report after the rate limits: at most per_user_per_hour
-- reports per signed-in user and per_ip_per_hour per address in the last hour.
-- An advisory lock per user and per address makes the count and the insert
-- one step. It answers the new id, or raises 'rate limit' (P0001, hint 429).
create or replace function submit(p_category text, p_message text, p_app_version text, p_device text, p_user uuid,
                                  p_contact text, p_screenshot text, p_ip text)
returns bigint
language plpgsql set search_path = plugin_feedback, pg_temp as $$
declare
  h text := case when coalesce(p_ip, '') = '' then '' else
              encode(sha256(convert_to((select value from salt) || '|' || p_ip, 'utf8')), 'hex') end;
  per_user integer := coalesce(nullif(setting('per_user_per_hour'), '')::numeric::integer, 10);
  per_ip integer := coalesce(nullif(setting('per_ip_per_hour'), '')::numeric::integer, 30);
  new_id bigint;
begin
  if p_user is not null then
    perform pg_advisory_xact_lock(hashtext('plugin_feedback:user:' || p_user::text));
    if (select count(*) from items where user_id = p_user and created_at > now() - interval '1 hour') >= per_user then
      raise exception 'rate limit: at most % reports per hour per user', per_user using hint = '429';
    end if;
  end if;
  if h <> '' then
    perform pg_advisory_xact_lock(hashtext('plugin_feedback:ip:' || h));
    if (select count(*) from items where ip_hash = h and created_at > now() - interval '1 hour') >= per_ip then
      raise exception 'rate limit: at most % reports per hour from one address', per_ip using hint = '429';
    end if;
  end if;
  insert into items (category, message, app_version, device, user_id, contact, screenshot_path, ip_hash)
    values (p_category, p_message, coalesce(p_app_version, ''), coalesce(p_device, ''), p_user, coalesce(p_contact, ''),
            coalesce(p_screenshot, ''), h)
    returning id into new_id;
  return new_id;
end
$$;
