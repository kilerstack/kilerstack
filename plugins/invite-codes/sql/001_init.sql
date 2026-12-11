-- Runs as the plugin login with search_path = plugin_invite_codes.

-- A code: upper case letters, digits and "-". created_by is the user who
-- shares it (a referral code) or null (made by an operator).
create table if not exists codes (
  code       text primary key check (code ~ '^[A-Z0-9][A-Z0-9-]{3,39}$'),
  max_uses   integer not null default 1 check (max_uses between 1 and 1000000),
  uses       integer not null default 0 check (uses between 0 and max_uses),
  expires_at timestamptz,
  disabled   boolean not null default false,
  created_by uuid,
  batch      text not null default '' check (length(batch) <= 60),
  metadata   jsonb not null default '{}' check (jsonb_typeof(metadata) = 'object' and length(metadata::text) <= 4000),
  created_at timestamptz not null default now()
);
create index if not exists codes_batch on codes (batch, created_at desc);
create index if not exists codes_created_by on codes (created_by) where created_by is not null;

create table if not exists redemptions (
  id          bigint generated always as identity primary key,
  code        text not null references codes (code),
  user_id     uuid not null,
  redeemed_at timestamptz not null default now(),
  unique (code, user_id)
);
create index if not exists redemptions_user on redemptions (user_id);
create index if not exists redemptions_time on redemptions (redeemed_at);

-- Failed redeems, for the limit against guessing.
create table if not exists failures (
  user_id uuid not null,
  at      timestamptz not null default now(),
  reason  text not null
);
create index if not exists failures_user on failures (user_id, at);

-- new_code makes a random code: an optional prefix and "-", then p_len
-- characters of an alphabet without 0/O and 1/I (one random byte each, from
-- gen_random_uuid; 256 is a multiple of 32, so no bias).
create or replace function new_code(p_prefix text, p_len integer) returns text
language plpgsql volatile set search_path = plugin_invite_codes, pg_temp as $$
declare
  abc constant text := '23456789ABCDEFGHJKLMNPQRSTUVWXYZ';
  s text := '';
begin
  for i in 1..p_len loop
    s := s || substr(abc, get_byte(uuid_send(gen_random_uuid()), 0) % 32 + 1, 1);
  end loop;
  return case when coalesce(p_prefix, '') = '' then s else p_prefix || '-' || s end;
end
$$;

-- create_batch makes p_count new codes and returns them.
create or replace function create_batch(p_count integer, p_prefix text, p_len integer, p_max_uses integer, p_expires timestamptz,
                                        p_metadata jsonb, p_batch text, p_created_by uuid)
returns setof text
language plpgsql set search_path = plugin_invite_codes, pg_temp as $$
declare
  made integer := 0;
  tries integer := 0;
  c text;
begin
  if p_count is null or p_count not between 1 and 1000 then
    raise exception 'count must be 1-1000' using errcode = '22023';
  end if;
  if coalesce(p_prefix, '') !~ '^([A-Z0-9]{1,10})?$' then
    raise exception 'prefix must be 1-10 upper case letters or digits' using errcode = '22023';
  end if;
  if p_len is null or p_len not between 6 and 20 then
    raise exception 'length must be 6-20' using errcode = '22023';
  end if;
  if p_max_uses is null or p_max_uses not between 1 and 1000000 then
    raise exception 'max_uses must be 1-1000000' using errcode = '22023';
  end if;
  if p_expires is not null and p_expires <= now() then
    raise exception 'expires_at must be in the future' using errcode = '22023';
  end if;
  if p_metadata is not null and (jsonb_typeof(p_metadata) <> 'object' or length(p_metadata::text) > 4000) then
    raise exception 'metadata must be a JSON object of at most 4 KB' using errcode = '22023';
  end if;
  if length(coalesce(p_batch, '')) > 60 then
    raise exception 'batch must be at most 60 characters' using errcode = '22023';
  end if;
  while made < p_count loop
    tries := tries + 1;
    if tries > p_count * 5 + 20 then
      raise exception 'could not make unique codes: use a longer length' using errcode = '22023';
    end if;
    insert into codes (code, max_uses, expires_at, created_by, batch, metadata)
      values (new_code(p_prefix, p_len), p_max_uses, p_expires, p_created_by, coalesce(p_batch, ''), coalesce(p_metadata, '{}'))
      on conflict (code) do nothing
      returning code into c;
    if c is not null then
      made := made + 1;
      return next c;
      c := null;
    end if;
  end loop;
end
$$;

-- redeem uses one code for one user, all in one transaction: the use count
-- goes up only while uses < max_uses, so parallel redeems never pass the
-- limit. It answers {ok: true, code, metadata} or {ok: false, reason}
-- (not_found, disabled, expired, used_up, already_redeemed, one_per_user,
-- own_code, rate_limited). A failure is recorded, and too many failures in an
-- hour (max_failed_per_hour) stop further tries.
create or replace function redeem(p_user uuid, p_code text)
returns jsonb
language plpgsql set search_path = plugin_invite_codes, pg_temp as $$
declare
  c text := upper(btrim(coalesce(p_code, '')));
  max_failed integer := coalesce(nullif(setting('max_failed_per_hour'), '')::numeric::integer, 10);
  one_per_user boolean := coalesce(setting('one_code_per_user'), 'true') = 'true';
  r codes;
  why text;
begin
  perform pg_advisory_xact_lock(hashtext('plugin_invite_codes:user:' || p_user::text));
  if (select count(*) from failures where user_id = p_user and at > now() - interval '1 hour') >= max_failed then
    return jsonb_build_object('ok', false, 'reason', 'rate_limited');
  end if;
  if exists (select from redemptions where user_id = p_user and code = c) then
    why := 'already_redeemed';
  elsif one_per_user and exists (select from redemptions where user_id = p_user) then
    why := 'one_per_user';
  else
    update codes set uses = uses + 1
     where code = c and not disabled and (expires_at is null or expires_at > now()) and uses < max_uses
       and created_by is distinct from p_user
     returning * into r;
    if r.code is null then
      select * into r from codes where code = c;
      why := case when r.code is null then 'not_found' when r.disabled then 'disabled'
                  when r.expires_at <= now() then 'expired' when r.uses >= r.max_uses then 'used_up'
                  when r.created_by = p_user then 'own_code' else 'not_found' end;
    end if;
  end if;
  if why is not null then
    insert into failures (user_id, reason) values (p_user, why);
    return jsonb_build_object('ok', false, 'reason', why);
  end if;
  insert into redemptions (code, user_id) values (c, p_user);
  return jsonb_build_object('ok', true, 'code', r.code, 'metadata', r.metadata);
end
$$;

-- has_redeemed is an export for the app's RLS: has this user redeemed a code?
create or replace function has_redeemed(p_user uuid) returns boolean
language sql stable security definer set search_path = plugin_invite_codes, pg_temp as $$
  select exists (select from plugin_invite_codes.redemptions where user_id = p_user)
$$;

-- Daily (cron prune): failures older than a day.
create or replace function prune() returns void
language sql set search_path = plugin_invite_codes, pg_temp as $$
  delete from plugin_invite_codes.failures where at < now() - interval '1 day';
$$;
