-- Runs as the plugin login with search_path = plugin_fcm_push.

-- Notifications queued by SQL (queue_push, an export). The cron job deliver
-- calls the function fcm-push-deliver, which sends them with send (push.ts).
create table if not exists outbox (
  id         bigint generated always as identity primary key,
  user_ids   uuid[] not null,
  title      text not null,
  body       text not null default '',
  data       jsonb,
  status     text not null default 'queued' check (status in ('queued', 'sent', 'failed')),
  attempts   integer not null default 0,
  error      text not null default '',
  created_at timestamptz not null default now(),
  done_at    timestamptz
);
create index if not exists outbox_queued on outbox (id) where status = 'queued';

-- queue_push queues one notification to the devices of up to 500 users. It is
-- an export: the app's SQL and plugins that list fcm-push in requires call it.
-- It runs with the plugin's rights for any caller, so it checks every input.
create or replace function queue_push(p_user_ids uuid[], p_title text, p_body text, p_data jsonb)
returns bigint
language plpgsql security definer set search_path = plugin_fcm_push, pg_temp as $$
declare
  k text;
  v jsonb;
  new_id bigint;
begin
  if p_user_ids is null or cardinality(p_user_ids) < 1 or cardinality(p_user_ids) > 500 or array_position(p_user_ids, null) is not null then
    raise exception 'user_ids must be a list of 1-500 user ids' using errcode = '22023';
  end if;
  if p_title is null or p_title = '' or length(p_title) > 200 then
    raise exception 'title is required: text of at most 200 characters' using errcode = '22023';
  end if;
  if length(coalesce(p_body, '')) > 2000 then
    raise exception 'body must be text of at most 2000 characters' using errcode = '22023';
  end if;
  if p_data is not null and jsonb_typeof(p_data) <> 'null' then
    if jsonb_typeof(p_data) <> 'object' then
      raise exception 'data must be an object of strings' using errcode = '22023';
    end if;
    for k, v in select * from jsonb_each(p_data) loop
      if jsonb_typeof(v) <> 'string' then
        raise exception 'data.% must be a string (FCM data values are strings)', k using errcode = '22023';
      end if;
      if k = '' or k ~ '^(from|notification|message_type|collapse_key)$' or k ~ '^(google|gcm)\.' then
        raise exception 'data key % is reserved by FCM', k using errcode = '22023';
      end if;
    end loop;
    if length(p_data::text) > 4000 then
      raise exception 'data is larger than 4 KB' using errcode = '22023';
    end if;
  end if;
  insert into plugin_fcm_push.outbox (user_ids, title, body, data)
    values ((select array_agg(distinct u) from unnest(p_user_ids) u), p_title, coalesce(p_body, ''), nullif(p_data, 'null'::jsonb))
    returning id into new_id;
  return new_id;
end
$$;

-- Daily (cron prune): also outbox rows that are done for 7 days.
create or replace function prune() returns void
language sql set search_path = plugin_fcm_push, pg_temp as $$
  delete from plugin_fcm_push.devices where last_seen_at < now() - interval '60 days';
  delete from plugin_fcm_push.log where sent_at < now() - interval '30 days';
  delete from plugin_fcm_push.outbox where status <> 'queued' and done_at < now() - interval '7 days';
$$;
