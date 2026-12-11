-- Runs as the plugin login with search_path = plugin_llm_proxy.

-- One row per call: who, which model, tokens, the outcome. Never the prompt or the answer.
create table if not exists usage (
  id            bigint generated always as identity primary key,
  at            timestamptz not null default now(),
  user_id       uuid,                         -- null: a test from the panel
  model         text not null default '',
  input_tokens  integer not null default 0,
  output_tokens integer not null default 0,
  status        text not null check (status in ('ok', 'refused', 'error', 'quota')),
  error         text not null default '',
  latency_ms    integer not null default 0
);
create index if not exists usage_at on usage (at);
create index if not exists usage_user on usage (user_id, at);

-- The counters of one user and UTC day.
create table if not exists daily (
  user_id  uuid not null,
  day      date not null,
  requests integer not null default 0,
  tokens   integer not null default 0,
  primary key (user_id, day)
);
create index if not exists daily_day on daily (day);

-- A user's own limits; without a row the settings requests_per_day and tokens_per_day apply.
create table if not exists quotas (
  user_id          uuid primary key,
  requests_per_day integer not null check (requests_per_day >= 0),
  tokens_per_day   integer not null check (tokens_per_day >= 0),
  note             text not null default '' check (length(note) <= 200),
  updated_at       timestamptz not null default now()
);

-- limits_of answers the limits of a user.
create or replace function limits_of(p_user uuid, out requests_per_day integer, out tokens_per_day integer)
language sql stable set search_path = plugin_llm_proxy, pg_temp as $$
  select coalesce(q.requests_per_day, nullif(setting('requests_per_day'), '')::numeric::integer, 50),
         coalesce(q.tokens_per_day, nullif(setting('tokens_per_day'), '')::numeric::integer, 50000)
    from (select 1) x left join plugin_llm_proxy.quotas q on q.user_id = p_user
$$;

-- reserve counts one request of today when the user is under both limits, in
-- one statement (parallel calls cannot pass the limit). It answers
-- {ok, requests, tokens, requests_per_day, tokens_per_day}. The token limit
-- is checked before the call: one call can end above it.
create or replace function reserve(p_user uuid) returns jsonb
language plpgsql set search_path = plugin_llm_proxy, pg_temp as $$
declare
  l record;
  d plugin_llm_proxy.daily;
  today date := (now() at time zone 'UTC')::date;
begin
  select * into l from plugin_llm_proxy.limits_of(p_user);
  insert into plugin_llm_proxy.daily as x (user_id, day, requests) values (p_user, today, 1)
    on conflict (user_id, day) do update set requests = x.requests + 1
    where x.requests < l.requests_per_day and x.tokens < l.tokens_per_day
    returning * into d;
  if d.user_id is null or l.requests_per_day = 0 or l.tokens_per_day = 0 then
    if d.user_id is not null then
      update plugin_llm_proxy.daily set requests = requests - 1 where user_id = p_user and day = today;
    end if;
    select * into d from plugin_llm_proxy.daily where user_id = p_user and day = today;
    return jsonb_build_object('ok', false, 'requests', coalesce(d.requests, 0), 'tokens', coalesce(d.tokens, 0),
      'requests_per_day', l.requests_per_day, 'tokens_per_day', l.tokens_per_day);
  end if;
  return jsonb_build_object('ok', true, 'requests', d.requests, 'tokens', d.tokens,
    'requests_per_day', l.requests_per_day, 'tokens_per_day', l.tokens_per_day);
end
$$;

-- settle records a finished call: the tokens go on today's counter; a call
-- that failed before the provider answered gets its request back.
create or replace function settle(p_user uuid, p_model text, p_in integer, p_out integer, p_status text, p_error text,
                                  p_ms integer, p_refund boolean)
returns void
language plpgsql set search_path = plugin_llm_proxy, pg_temp as $$
declare
  today date := (now() at time zone 'UTC')::date;
begin
  insert into plugin_llm_proxy.usage (user_id, model, input_tokens, output_tokens, status, error, latency_ms)
    values (p_user, left(coalesce(p_model, ''), 100), greatest(coalesce(p_in, 0), 0), greatest(coalesce(p_out, 0), 0), p_status,
            left(coalesce(p_error, ''), 300), greatest(coalesce(p_ms, 0), 0));
  if p_user is not null then
    update plugin_llm_proxy.daily set tokens = tokens + greatest(coalesce(p_in, 0), 0) + greatest(coalesce(p_out, 0), 0),
        requests = requests - case when p_refund then 1 else 0 end
      where user_id = p_user and day = today;
  end if;
end
$$;

-- Daily (cron retention): the usage log after retention_days, counters after 90 days.
create or replace function prune() returns void
language plpgsql set search_path = plugin_llm_proxy, pg_temp as $$
begin
  delete from plugin_llm_proxy.usage
   where at < now() - make_interval(days => coalesce(nullif(setting('retention_days'), '')::numeric::integer, 30));
  delete from plugin_llm_proxy.daily where day < (now() at time zone 'UTC')::date - 90;
end
$$;
