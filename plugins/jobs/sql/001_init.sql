-- Runs as the plugin login with search_path = plugin_jobs.

-- A queue: where its jobs go and how they retry. target '' is a pull queue
-- (consumers call claim); otherwise the worker POSTs each job to target:
-- a function of this project (/functions/v1/<name>) or an http(s) URL whose
-- host is on the plugin's net: list.
create table if not exists queues (
  name            text primary key check (name ~ '^[a-z][a-z0-9_.-]{0,62}$'),
  target          text not null default '' check (target = '' or target ~ '^/functions/v1/[a-z0-9][a-z0-9_-]{0,63}$' or target ~ '^https?://[^\s/?#]+(/[^\s]*)?$'),
  max_attempts    integer not null default 5 check (max_attempts between 1 and 50),
  backoff_seconds integer not null default 30 check (backoff_seconds between 1 and 86400),
  timeout_seconds integer not null default 30 check (timeout_seconds between 1 and 60),
  paused          boolean not null default false,
  created_at      timestamptz not null default now(),
  updated_at      timestamptz not null default now()
);

-- One job. status: queued (waiting or waiting to retry), running (claimed,
-- leased until locked_until), done, dead (out of attempts), cancelled.
create table if not exists jobs (
  id              bigint generated always as identity primary key,
  queue           text not null references queues (name) on update cascade,
  payload         jsonb not null default '{}' check (length(payload::text) <= 65536),
  status          text not null default 'queued' check (status in ('queued', 'running', 'done', 'dead', 'cancelled')),
  run_at          timestamptz not null default now(),
  attempts        integer not null default 0,
  max_attempts    integer not null check (max_attempts between 1 and 50),
  backoff_seconds integer not null check (backoff_seconds between 1 and 86400),
  locked_until    timestamptz,
  last_error      text not null default '',
  created_at      timestamptz not null default now(),
  updated_at      timestamptz not null default now(),
  finished_at     timestamptz
);
create index if not exists jobs_due on jobs (queue, run_at, id) where status = 'queued';
create index if not exists jobs_lease on jobs (locked_until) where status = 'running';
create index if not exists jobs_status on jobs (status, id desc);
create index if not exists jobs_finished on jobs (finished_at) where finished_at is not null;

-- deny_end_users refuses a call made in an app request of a user (PostgREST
-- sets request.jwt.claims). Claiming and finishing jobs is for server code.
create or replace function deny_end_users() returns void
language plpgsql stable set search_path = plugin_jobs, pg_temp as $$
declare
  r text := nullif(current_setting('request.jwt.claims', true), '')::jsonb ->> 'role';
begin
  if r in ('anon', 'authenticated') then
    raise exception 'jobs: only server code may claim or finish jobs (the call has the JWT role %)', r using errcode = '42501';
  end if;
end
$$;

-- enqueue adds a job and returns its id. A new queue name makes a pull queue
-- with the defaults. run_at null: now; max_attempts null: the queue's.
create or replace function enqueue(p_queue text, p_payload jsonb, p_run_at timestamptz, p_max_attempts integer)
returns bigint
language plpgsql security definer set search_path = plugin_jobs, pg_temp as $$
declare
  q plugin_jobs.queues;
  new_id bigint;
begin
  if p_queue is null or p_queue !~ '^[a-z][a-z0-9_.-]{0,62}$' then
    raise exception 'queue must match [a-z][a-z0-9_.-]{0,62}' using errcode = '22023';
  end if;
  if p_payload is not null and length(p_payload::text) > 65536 then
    raise exception 'payload is larger than 64 KB' using errcode = '22023';
  end if;
  if p_max_attempts is not null and p_max_attempts not between 1 and 50 then
    raise exception 'max_attempts must be 1-50' using errcode = '22023';
  end if;
  insert into plugin_jobs.queues (name) values (p_queue) on conflict (name) do nothing;
  select * into q from plugin_jobs.queues where name = p_queue;
  insert into plugin_jobs.jobs (queue, payload, run_at, max_attempts, backoff_seconds)
    values (p_queue, coalesce(p_payload, '{}'), coalesce(p_run_at, now()), coalesce(p_max_attempts, q.max_attempts), q.backoff_seconds)
    returning id into new_id;
  return new_id;
end
$$;

create or replace function enqueue(p_queue text, p_payload jsonb)
returns bigint
language sql security definer set search_path = plugin_jobs, pg_temp as $$
  select plugin_jobs.enqueue(p_queue, p_payload, null, null)
$$;

-- take claims up to p_limit due jobs of the queues (all queues with a target
-- when p_queue is null) and leases them for p_lease_seconds. FOR UPDATE SKIP
-- LOCKED: two callers never get the same job.
create or replace function take(p_queue text, p_limit integer, p_lease_seconds integer)
returns table (id bigint, queue text, payload jsonb, attempts integer, max_attempts integer)
language plpgsql set search_path = plugin_jobs, pg_temp as $$
#variable_conflict use_column
begin
  return query
  with due as (
    select j.id from plugin_jobs.jobs j join plugin_jobs.queues q on q.name = j.queue
     where j.status = 'queued' and j.run_at <= now() and not q.paused
       and (case when p_queue is null then q.target <> '' else j.queue = p_queue end)
     order by j.run_at, j.id
     limit greatest(1, least(p_limit, 100))
     for update of j skip locked
  )
  update plugin_jobs.jobs j set status = 'running', attempts = j.attempts + 1, updated_at = now(),
         locked_until = now() + make_interval(secs => greatest(1, least(p_lease_seconds, 3600)))
    from due where j.id = due.id
  returning j.id, j.queue, j.payload, j.attempts, j.max_attempts;
end
$$;

-- claim is take for one pull queue, for consumers outside the plugin.
create or replace function claim(p_queue text, p_limit integer, p_lease_seconds integer)
returns table (id bigint, queue text, payload jsonb, attempts integer, max_attempts integer)
language plpgsql security definer set search_path = plugin_jobs, pg_temp as $$
#variable_conflict use_column
begin
  perform plugin_jobs.deny_end_users();
  if p_queue is null then
    raise exception 'queue is required' using errcode = '22023';
  end if;
  return query select * from plugin_jobs.take(p_queue, coalesce(p_limit, 1), coalesce(p_lease_seconds, 300));
end
$$;

-- complete marks a running job done. false: the job is not running (its
-- lease ran out and another run took it, or it was cancelled).
create or replace function complete(p_id bigint)
returns boolean
language plpgsql security definer set search_path = plugin_jobs, pg_temp as $$
begin
  perform plugin_jobs.deny_end_users();
  update plugin_jobs.jobs set status = 'done', locked_until = null, last_error = '', finished_at = now(), updated_at = now()
   where id = p_id and status = 'running';
  return found;
end
$$;

-- retry_or_die puts a failed run back in the queue after the backoff
-- (backoff_seconds * 2^(attempts-1), at most a day), or marks the job dead.
create or replace function retry_or_die(p_id bigint, p_error text)
returns text
language plpgsql set search_path = plugin_jobs, pg_temp as $$
declare
  st text;
begin
  update plugin_jobs.jobs set
      status = case when attempts >= max_attempts then 'dead' else 'queued' end,
      run_at = case when attempts >= max_attempts then run_at
               else now() + make_interval(secs => least(86400, backoff_seconds * power(2, greatest(attempts - 1, 0)))) end,
      finished_at = case when attempts >= max_attempts then now() end,
      locked_until = null, last_error = left(coalesce(p_error, ''), 2000), updated_at = now()
    where id = p_id and status = 'running'
    returning status into st;
  return st;
end
$$;

-- fail records a failed run: 'queued' (it retries later), 'dead', or null
-- when the job is not running.
create or replace function fail(p_id bigint, p_error text)
returns text
language plpgsql security definer set search_path = plugin_jobs, pg_temp as $$
begin
  perform plugin_jobs.deny_end_users();
  return plugin_jobs.retry_or_die(p_id, p_error);
end
$$;

-- Every minute (cron reap): a running job whose lease ran out counts as a failed run.
create or replace function reap() returns integer
language plpgsql set search_path = plugin_jobs, pg_temp as $$
declare
  r record;
  n integer := 0;
begin
  for r in select id from plugin_jobs.jobs where status = 'running' and locked_until < now() for update skip locked loop
    perform plugin_jobs.retry_or_die(r.id, 'the lease ran out: no complete or fail in time');
    n := n + 1;
  end loop;
  return n;
end
$$;

-- Daily (cron retention): done and cancelled jobs after retention_days, dead jobs after dead_retention_days.
create or replace function prune() returns integer
language plpgsql set search_path = plugin_jobs, pg_temp as $$
declare
  keep integer := coalesce(nullif(setting('retention_days'), '')::numeric::integer, 7);
  keep_dead integer := coalesce(nullif(setting('dead_retention_days'), '')::numeric::integer, 30);
  n integer;
begin
  delete from plugin_jobs.jobs where (status in ('done', 'cancelled') and finished_at < now() - make_interval(days => keep))
                                  or (status = 'dead' and finished_at < now() - make_interval(days => keep_dead));
  get diagnostics n = row_count;
  return n;
end
$$;
