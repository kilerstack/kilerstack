-- kilerstack cron shim: the pg_cron 1.6 API inside the project database.
--
-- pg_cron cannot be installed in a project database (it works only in the
-- "postgres" database), so kilerstack keeps the same tables and functions and
-- runs the jobs itself (internal/cron). Tables and function signatures match
-- pg_cron 1.6.4 from ghcr.io/supabase/postgres:17.12.0.006.
--
-- Differences from pg_cron:
--   * jobs always run as the "postgres" role (username is always 'postgres');
--   * time zone is UTC;
--   * a job that is still running when it is due again is skipped;
--   * the cron.job trigger sends NOTIFY kilerstack_cron so kilerstack notices changes.

create schema if not exists cron;
grant usage on schema cron to postgres with grant option;

create sequence if not exists cron.jobid_seq;
create sequence if not exists cron.runid_seq;

create table if not exists cron.job (
  jobid    bigint  not null default nextval('cron.jobid_seq'),
  schedule text    not null,
  command  text    not null,
  nodename text    not null default 'localhost',
  nodeport integer not null default coalesce(inet_server_port(), 5432),
  database text    not null default current_database(),
  username text    not null default current_user,
  active   boolean not null default true,
  jobname  text,
  constraint job_pkey primary key (jobid),
  constraint jobname_username_uniq unique (jobname, username)
);
alter sequence cron.jobid_seq owned by cron.job.jobid;

create table if not exists cron.job_run_details (
  jobid          bigint,
  runid          bigint not null default nextval('cron.runid_seq'),
  job_pid        integer,
  database       text,
  username       text,
  command        text,
  status         text,
  return_message text,
  start_time     timestamptz,
  end_time       timestamptz,
  constraint job_run_details_pkey primary key (runid)
);
alter sequence cron.runid_seq owned by cron.job_run_details.runid;
create index if not exists job_run_details_start_time_idx on cron.job_run_details (start_time);

alter table cron.job enable row level security;
alter table cron.job_run_details enable row level security;
drop policy if exists cron_job_policy on cron.job;
create policy cron_job_policy on cron.job using (username = current_user);
drop policy if exists cron_job_run_details_policy on cron.job_run_details;
create policy cron_job_run_details_policy on cron.job_run_details using (username = current_user);

grant select on cron.job to postgres with grant option;
grant all on cron.job_run_details to postgres with grant option;
grant usage, select on all sequences in schema cron to postgres;

-- kilerstack reads this notification instead of polling.
create or replace function cron.job_cache_invalidate() returns trigger
language plpgsql as $$
begin
  perform pg_notify('kilerstack_cron', '');
  return null;
end
$$;

drop trigger if exists cron_job_cache_invalidate on cron.job;
create trigger cron_job_cache_invalidate
  after insert or delete or update or truncate on cron.job
  for each statement execute function cron.job_cache_invalidate();

-- Checks one cron field. lo/hi are the allowed numbers. Names (jan, mon, ...)
-- are replaced by numbers before the call.
create or replace function cron._valid_field(f text, lo int, hi int, allow_last boolean default false)
returns boolean language plpgsql immutable set search_path = pg_catalog as $$
declare
  part text;
  base text;
  stp  text;
  a int;
  b int;
begin
  if f is null or f = '' then return false; end if;
  foreach part in array string_to_array(f, ',') loop
    if part = '' then return false; end if;
    base := split_part(part, '/', 1);
    stp := null;
    if position('/' in part) > 0 then
      stp := split_part(part, '/', 2);
      if split_part(part, '/', 3) <> '' or stp !~ '^[0-9]{1,4}$' or stp::int < 1 then return false; end if;
    end if;
    if base = '*' then
      continue;
    elsif allow_last and base = '$' and stp is null then
      continue;
    elsif base ~ '^[0-9]{1,3}(-[0-9]{1,3})?$' then
      a := split_part(base, '-', 1)::int;
      b := coalesce(nullif(split_part(base, '-', 2), ''), case when stp is not null and position('-' in base) = 0 then hi::text else a::text end)::int;
      if a < lo or b > hi or a > b then return false; end if;
    else
      return false;
    end if;
  end loop;
  return true;
end
$$;

-- True for a valid pg_cron schedule: 5 cron fields or "[1-59] seconds".
create or replace function cron._valid_schedule(sched text) returns boolean
language plpgsql immutable set search_path = pg_catalog as $$
declare
  f text[];
  mon text;
  dw  text;
  names text[];
  i int;
begin
  if sched is null then return false; end if;
  f := regexp_split_to_array(btrim(sched), '\s+');
  if array_length(f, 1) = 2 and lower(f[2]) in ('second', 'seconds') then
    return f[1] ~ '^[0-9]{1,2}$' and f[1]::int between 1 and 59;
  end if;
  if array_length(f, 1) <> 5 then return false; end if;
  mon := lower(f[4]);
  names := array['jan','feb','mar','apr','may','jun','jul','aug','sep','oct','nov','dec'];
  for i in 1..12 loop
    mon := replace(mon, names[i], i::text);
  end loop;
  dw := lower(f[5]);
  names := array['sun','mon','tue','wed','thu','fri','sat'];
  for i in 1..7 loop
    dw := replace(dw, names[i], (i - 1)::text);
  end loop;
  return cron._valid_field(f[1], 0, 59)
     and cron._valid_field(f[2], 0, 23)
     and cron._valid_field(f[3], 1, 31, true)
     and cron._valid_field(mon, 1, 12)
     and cron._valid_field(dw, 0, 7);
end
$$;

create or replace function cron._check_job(sched text, cmd text, db text, usr text) returns void
language plpgsql set search_path = pg_catalog as $$
begin
  if sched is null or not cron._valid_schedule(sched) then
    raise exception 'invalid schedule: %', coalesce(sched, 'NULL')
      using hint = 'Use cron format (see https://crontab.guru/), or interval format ''[1-59] seconds''.';
  end if;
  if cmd is null or btrim(cmd) = '' then
    raise exception 'command can not be NULL or empty';
  end if;
  if db is not null and db not in (current_database(), 'postgres') then
    raise exception 'kilerstack runs cron jobs in the project database only (%)', current_database();
  end if;
  if usr is not null and usr <> 'postgres' then
    raise exception 'kilerstack runs cron jobs as the postgres role only';
  end if;
end
$$;

create or replace function cron.schedule(job_name text, schedule text, command text) returns bigint
language plpgsql security definer set search_path = pg_catalog as $$
declare
  id bigint;
begin
  perform cron._check_job(schedule, command, null, null);
  insert into cron.job (schedule, command, jobname, database, username)
  values (schedule, command, job_name, current_database(), 'postgres')
  on conflict on constraint jobname_username_uniq do update
    set schedule = excluded.schedule, command = excluded.command, database = excluded.database, active = true
  returning jobid into id;
  return id;
end
$$;

create or replace function cron.schedule(schedule text, command text) returns bigint
language plpgsql security definer set search_path = pg_catalog as $$
declare
  id bigint;
begin
  perform cron._check_job(schedule, command, null, null);
  insert into cron.job (schedule, command, database, username)
  values (schedule, command, current_database(), 'postgres')
  returning jobid into id;
  return id;
end
$$;

create or replace function cron.schedule_in_database(job_name text, schedule text, command text, database text,
                                                     username text default null, active boolean default true)
returns bigint
language plpgsql security definer set search_path = pg_catalog as $$
declare
  id bigint;
begin
  perform cron._check_job(schedule, command, database, username);
  insert into cron.job (schedule, command, jobname, database, username, active)
  values (schedule, command, job_name, current_database(), 'postgres', coalesce(active, true))
  on conflict on constraint jobname_username_uniq do update
    set schedule = excluded.schedule, command = excluded.command, database = excluded.database,
        active = excluded.active
  returning jobid into id;
  return id;
end
$$;

create or replace function cron.unschedule(job_id bigint) returns boolean
language plpgsql strict security definer set search_path = pg_catalog as $$
begin
  delete from cron.job where jobid = job_id;
  if not found then
    raise exception 'could not find valid entry for job %', job_id;
  end if;
  return true;
end
$$;

create or replace function cron.unschedule(job_name text) returns boolean
language plpgsql strict security definer set search_path = pg_catalog as $$
begin
  delete from cron.job where jobname = job_name;
  if not found then
    raise exception 'could not find valid entry for job ''%''', job_name;
  end if;
  return true;
end
$$;

create or replace function cron.alter_job(job_id bigint, schedule text default null, command text default null,
                                          database text default null, username text default null,
                                          active boolean default null)
returns void
language plpgsql security definer set search_path = pg_catalog as $$
begin
  if schedule is not null or command is not null or database is not null or username is not null then
    perform cron._check_job(coalesce(schedule, '* * * * *'), coalesce(command, 'select 1'), database, username);
  end if;
  update cron.job j
     set schedule = coalesce(alter_job.schedule, j.schedule),
         command  = coalesce(alter_job.command, j.command),
         active   = coalesce(alter_job.active, j.active)
   where j.jobid = job_id;
  if not found then
    raise exception 'could not find valid entry for job %', job_id;
  end if;
end
$$;

-- pg_cron grants: only postgres reaches the schema (usage above). The
-- functions themselves are open to PUBLIC like in pg_cron; the schema usage
-- limits who can call them. schedule_in_database and alter_job are restricted.
revoke all on function cron.schedule_in_database(text, text, text, text, text, boolean) from public;
revoke all on function cron.alter_job(bigint, text, text, text, text, boolean) from public;
grant execute on function cron.schedule_in_database(text, text, text, text, text, boolean) to postgres with grant option;
grant execute on function cron.alter_job(bigint, text, text, text, text, boolean) to postgres with grant option;
