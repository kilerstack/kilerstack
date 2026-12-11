-- Runs as the plugin login with search_path = plugin_account_deletion.

create table if not exists requests (
  id           bigint generated always as identity primary key,
  user_id      uuid,          -- null after completion when anonymize_audit is on
  status       text not null default 'requested'
               check (status in ('requested', 'cancelled', 'approved', 'completed', 'failed')),
  reason       text not null default '',
  grace_days   integer not null default 0,
  note         text not null default '',
  requested_at timestamptz not null default now(),
  due_at       timestamptz not null,
  approved_at  timestamptz,
  cancelled_at timestamptz,
  completed_at timestamptz,
  error        text not null default ''
);
-- One open request per user. A failed one stays open until an operator acts.
create unique index if not exists requests_one_open on requests (user_id) where status in ('requested', 'approved', 'failed');
create index if not exists requests_due on requests (due_at) where status in ('requested', 'approved');
create index if not exists requests_user on requests (user_id, requested_at desc);

-- Kept after the deletion: no personal data, only a SHA-256 of the user id.
create table if not exists audit (
  id           bigint generated always as identity primary key,
  user_hash    text not null,
  completed_at timestamptz not null default now(),
  grace_days   integer not null,
  mode         text not null
);

create or replace view requests_recent as
  select id, status, user_id, reason, note, requested_at, due_at, approved_at, cancelled_at, completed_at, error
    from requests order by requested_at desc, id desc;

-- open_request returns the open request of a user, or makes one.
create or replace function open_request(p_user uuid, p_reason text) returns requests
language plpgsql set search_path = plugin_account_deletion, pg_temp as $$
declare
  r requests;
  days integer := coalesce(nullif(setting('grace_days'), '')::numeric::integer, 7);
begin
  select * into r from requests where user_id = p_user and status in ('requested', 'approved', 'failed');
  if found then
    return r;
  end if;
  insert into requests (user_id, reason, grace_days, due_at)
    values (p_user, coalesce(p_reason, ''), days, now() + make_interval(days => days))
    on conflict (user_id) where status in ('requested', 'approved', 'failed') do nothing
    returning * into r;
  if r.id is null then -- a parallel call made it
    select * into r from requests where user_id = p_user and status in ('requested', 'approved', 'failed');
  end if;
  return r;
end
$$;

-- complete_request deletes the user of one request. A failure marks the
-- request failed with the error; the caller's transaction goes on. The
-- app's tables reference auth.users(id) with on delete cascade.
create or replace function complete_request(p_id bigint) returns text
language plpgsql set search_path = plugin_account_deletion, pg_temp as $$
declare
  r requests;
  anon boolean := coalesce(setting('anonymize_audit'), 'true') = 'true';
  msg text;
begin
  select * into r from requests where id = p_id for update;
  if not found then
    return 'missing';
  end if;
  if r.status not in ('requested', 'approved', 'failed') then
    return r.status;
  end if;
  begin
    delete from auth.users where id = r.user_id;
    insert into audit (user_hash, grace_days, mode)
      values (encode(sha256(convert_to(r.user_id::text, 'UTF8')), 'hex'), r.grace_days, coalesce(setting('mode'), 'auto'));
    update requests set status = 'completed', completed_at = now(), error = '',
           user_id = case when anon then null else user_id end,
           reason = case when anon then '' else reason end
     where id = p_id;
    return 'completed';
  exception when others then
    get stacked diagnostics msg = message_text;
    update requests set status = 'failed', error = left(msg, 1000) where id = p_id;
    return 'failed';
  end;
end
$$;

-- process_due deletes the users of due requests, each in its own
-- transaction: one failure does not stop the others. auto mode takes
-- requested and approved requests, manual mode approved ones only. The cron
-- job process-due calls it. A procedure, so it can commit; names are
-- qualified because a procedure that commits cannot pin search_path.
create or replace procedure process_due()
language plpgsql as $$
declare
  r record;
  auto boolean := coalesce(plugin_account_deletion.setting('mode'), 'auto') = 'auto';
begin
  for r in select id from plugin_account_deletion.requests
            where due_at <= now() and (status = 'approved' or (status = 'requested' and auto))
            order by due_at, id limit 500 loop
    perform plugin_account_deletion.complete_request(r.id);
    commit;
  end loop;
end
$$;
