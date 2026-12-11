-- Runs as the plugin login with search_path = plugin_notification_inbox.

-- One row per message in a user's inbox.
create table if not exists items (
  id         bigint generated always as identity primary key,
  user_id    uuid not null,
  title      text not null check (length(title) between 1 and 200),
  body       text not null default '' check (length(body) <= 4000),
  data       jsonb not null default '{}' check (jsonb_typeof(data) = 'object' and length(data::text) <= 8000),
  send_id    bigint,
  created_at timestamptz not null default now(),
  read_at    timestamptz
);
create index if not exists items_user on items (user_id, id desc);
create index if not exists items_unread on items (user_id) where read_at is null;
create index if not exists items_read on items (read_at) where read_at is not null;

-- One row per send (the log of the panel page).
create table if not exists sends (
  id         bigint generated always as identity primary key,
  created_at timestamptz not null default now(),
  source     text not null,           -- panel, admin, sql
  actor      text not null default '',
  segment    text not null,           -- user:<id>, users:<n>, all, email_domain:<domain>
  title      text not null,
  recipients integer not null,
  push       text not null default ''  -- '', queued, skipped: ..., failed: ...
);
create index if not exists sends_created on sends (created_at desc);

-- Row level security, forced for the plugin login too. A request of the app
-- runs with the caller's JWT claims in request.jwt.claims (the api function
-- sets them from the verified JWT): it sees and changes only the caller's rows.
-- Operator paths (send, the panel, the cron job) set plugin_notification_inbox.admin.
alter table items enable row level security;
alter table items force row level security;

create or replace function uid() returns uuid
language sql stable set search_path = plugin_notification_inbox, pg_temp as $$
  select case when s ~ '^[0-9a-fA-F]{8}-([0-9a-fA-F]{4}-){3}[0-9a-fA-F]{12}$' then s::uuid end
    from (select nullif(current_setting('request.jwt.claims', true), '')::jsonb ->> 'sub' as s) x
$$;

create or replace function is_admin() returns boolean
language sql stable set search_path = plugin_notification_inbox, pg_temp as $$
  select coalesce(current_setting('plugin_notification_inbox.admin', true), '') = 'on'
$$;

drop policy if exists own_items on items;
create policy own_items on items using (is_admin() or user_id = uid()) with check (is_admin() or user_id = uid());

-- send_to puts one message in the inbox of every user of a segment and, when
-- the setting also_push is on, queues a push through fcm-push if that plugin
-- is installed (an optional requires; see the README). Segments (jsonb):
--   {"kind": "user", "user_id": "<uuid>"}       {"kind": "users", "user_ids": [...]}  (at most 10000)
--   {"kind": "all"}                             {"kind": "email_domain", "domain": "example.com"}
-- It answers {"send_id", "recipients", "push"}.
create or replace function send_to(p_segment jsonb, p_title text, p_body text, p_data jsonb, p_source text, p_actor text)
returns jsonb
language plpgsql set search_path = plugin_notification_inbox, pg_temp as $$
declare
  kind text := p_segment ->> 'kind';
  label text;
  ids uuid[];
  n integer;
  sid bigint;
  v_push text := '';
  pdata jsonb;
  b uuid[];
  old_admin text := current_setting('plugin_notification_inbox.admin', true);
begin
  if p_title is null or length(p_title) < 1 or length(p_title) > 200 then
    raise exception 'title is required: text of at most 200 characters' using errcode = '22023';
  end if;
  if length(coalesce(p_body, '')) > 4000 then
    raise exception 'body must be text of at most 4000 characters' using errcode = '22023';
  end if;
  if p_data is not null and (jsonb_typeof(p_data) <> 'object' or length(p_data::text) > 8000) then
    raise exception 'data must be a JSON object of at most 8 KB' using errcode = '22023';
  end if;
  case kind
    when 'user' then
      if coalesce(p_segment ->> 'user_id', '') !~ '^[0-9a-fA-F]{8}-([0-9a-fA-F]{4}-){3}[0-9a-fA-F]{12}$' then
        raise exception 'user_id must be a user id' using errcode = '22023';
      end if;
      select array_agg(id) into ids from auth.users where id = (p_segment ->> 'user_id')::uuid;
      if ids is null then
        raise exception 'no user has the id %', p_segment ->> 'user_id' using errcode = '22023';
      end if;
      label := 'user:' || (p_segment ->> 'user_id');
    when 'users' then
      if coalesce(jsonb_typeof(p_segment -> 'user_ids'), '') <> 'array' then
        raise exception 'user_ids must be a list of 1-10000 user ids' using errcode = '22023';
      end if;
      if jsonb_array_length(p_segment -> 'user_ids') not between 1 and 10000
         or exists (select from jsonb_array_elements(p_segment -> 'user_ids') e
                     where jsonb_typeof(e) <> 'string' or e #>> '{}' !~ '^[0-9a-fA-F]{8}-([0-9a-fA-F]{4}-){3}[0-9a-fA-F]{12}$') then
        raise exception 'user_ids must be a list of 1-10000 user ids' using errcode = '22023';
      end if;
      select array_agg(u.id) into ids from auth.users u
        where u.id in (select (e #>> '{}')::uuid from jsonb_array_elements(p_segment -> 'user_ids') e);
      label := 'users:' || jsonb_array_length(p_segment -> 'user_ids');
    when 'all' then
      select array_agg(id) into ids from auth.users;
      label := 'all';
    when 'email_domain' then
      if coalesce(p_segment ->> 'domain', '') !~ '^[a-z0-9]([a-z0-9-]*[a-z0-9])?(\.[a-z0-9]([a-z0-9-]*[a-z0-9])?)+$' then
        raise exception 'domain must be a lower case domain name such as example.com' using errcode = '22023';
      end if;
      select array_agg(id) into ids from auth.users where lower(email) like '%@' || (p_segment ->> 'domain');
      label := 'email_domain:' || (p_segment ->> 'domain');
    else
      raise exception 'segment kind must be user, users, all or email_domain' using errcode = '22023';
  end case;
  n := coalesce(cardinality(ids), 0);
  if n > 100000 then
    raise exception 'the segment has % users; at most 100000 per send', n using errcode = '22023';
  end if;
  insert into sends (source, actor, segment, title, recipients) values (p_source, coalesce(p_actor, ''), label, p_title, n)
    returning id into sid;
  perform set_config('plugin_notification_inbox.admin', 'on', true);
  insert into items (user_id, title, body, data, send_id)
    select u, p_title, coalesce(p_body, ''), coalesce(p_data, '{}'), sid from unnest(ids) u;
  perform set_config('plugin_notification_inbox.admin', coalesce(old_admin, ''), true);

  if n > 0 and coalesce(setting('also_push'), '') = 'true' then
    -- FCM data values are strings; reserved keys are dropped.
    select coalesce(jsonb_object_agg(key, case when jsonb_typeof(value) = 'string' then value else to_jsonb(value::text) end), '{}')
      into pdata from jsonb_each(coalesce(p_data, '{}'))
      where key <> '' and key !~ '^(from|notification|message_type|collapse_key)$' and key !~ '^(google|gcm)\.';
    if length(pdata::text) > 4000 then
      pdata := '{}';
    end if;
    begin
      for b in select array_agg(u) from (select u, (row_number() over () - 1) / 500 as g from unnest(ids) u) x group by g loop
        execute 'select plugin_fcm_push.queue_push($1, $2, $3, $4)' using b, p_title, left(coalesce(p_body, ''), 2000), pdata;
      end loop;
      v_push := 'queued';
    exception
      when undefined_function or invalid_schema_name or insufficient_privilege then
        v_push := 'skipped: fcm-push is not installed or is disabled';
      when others then
        v_push := 'failed: ' || left(sqlerrm, 200);
    end;
    update sends set push = v_push where id = sid;
  end if;
  return jsonb_build_object('send_id', sid, 'recipients', n, 'push', v_push);
end
$$;

-- notify puts one message in one user's inbox: an export for SQL of the app
-- (a trigger, a function) and for plugins that require this one.
create or replace function notify(p_user uuid, p_title text, p_body text, p_data jsonb)
returns bigint
language plpgsql security definer set search_path = plugin_notification_inbox, pg_temp as $$
begin
  if p_user is null then
    raise exception 'user is required' using errcode = '22023';
  end if;
  return (send_to(jsonb_build_object('kind', 'user', 'user_id', p_user), p_title, p_body, p_data, 'sql', session_user) ->> 'send_id')::bigint;
end
$$;

-- unread_count is the number of unread messages of the caller (request.jwt.claims):
-- an export, for example behind an RPC function of the app.
create or replace function unread_count()
returns integer
language sql stable security definer set search_path = plugin_notification_inbox, pg_temp as $$
  select count(*)::integer from plugin_notification_inbox.items where user_id = plugin_notification_inbox.uid() and read_at is null
$$;

-- Daily (cron retention): read messages older than retention_days, and the send log after a year.
create or replace function prune() returns integer
language plpgsql set search_path = plugin_notification_inbox, pg_temp as $$
declare
  days integer := coalesce(nullif(setting('retention_days'), '')::numeric::integer, 90);
  n integer;
begin
  perform set_config('plugin_notification_inbox.admin', 'on', true);
  delete from items where read_at is not null and read_at < now() - make_interval(days => days);
  get diagnostics n = row_count;
  delete from sends where created_at < now() - interval '365 days';
  return n;
end
$$;
