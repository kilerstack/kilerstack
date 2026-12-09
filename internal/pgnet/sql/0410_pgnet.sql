-- kilerstack pg_net shim: the pg_net 0.20 API inside the project database.
--
-- pg_net installs in a project database but never sends a request (its
-- worker only serves the "postgres" database). kilerstack keeps the same
-- types, tables and functions and sends the queued requests itself
-- (internal/pgnet). Signatures match pg_net 0.20.4 from
-- ghcr.io/supabase/postgres:17.12.0.006.
--
-- Differences from pg_net:
--   * http_get/post/delete are SECURITY DEFINER: callers need no table grants;
--   * destinations in private networks are refused (error_msg in net._http_response);
--   * net._kilerstack_request_log keeps one row per request for the panel.

create schema if not exists net;
grant usage on schema net to public;

do $$
begin
  if not exists (select 1 from pg_type t join pg_namespace n on n.oid = t.typnamespace
                  where n.nspname = 'net' and t.typname = 'http_method') then
    create domain net.http_method as text
      check (value ilike 'get' or value ilike 'post' or value ilike 'delete');
  end if;
  if not exists (select 1 from pg_type t join pg_namespace n on n.oid = t.typnamespace
                  where n.nspname = 'net' and t.typname = 'request_status') then
    create type net.request_status as enum ('PENDING', 'SUCCESS', 'ERROR');
  end if;
  if not exists (select 1 from pg_type t join pg_namespace n on n.oid = t.typnamespace
                  where n.nspname = 'net' and t.typname = 'http_response') then
    create type net.http_response as (status_code integer, headers jsonb, body text);
  end if;
  if not exists (select 1 from pg_type t join pg_namespace n on n.oid = t.typnamespace
                  where n.nspname = 'net' and t.typname = 'http_response_result') then
    create type net.http_response_result as (status net.request_status, message text, response net.http_response);
  end if;
end
$$;

create sequence if not exists net.http_request_queue_id_seq;

create unlogged table if not exists net.http_request_queue (
  id                   bigint not null default nextval('net.http_request_queue_id_seq'),
  method               net.http_method not null,
  url                  text not null,
  headers              jsonb,
  body                 bytea,
  timeout_milliseconds integer not null
);
alter sequence net.http_request_queue_id_seq owned by net.http_request_queue.id;

create unlogged table if not exists net._http_response (
  id           bigint,
  status_code  integer,
  content_type text,
  headers      jsonb,
  content      text,
  timed_out    boolean,
  error_msg    text,
  created      timestamptz not null default now()
);
create index if not exists _http_response_created_idx on net._http_response (created);
create index if not exists _http_response_id_idx on net._http_response (id);

-- One row per request, written by kilerstack when it sends the request.
create table if not exists net._kilerstack_request_log (
  id           bigint not null,
  method       text not null,
  url          text not null,
  status_code  integer,
  timed_out    boolean not null default false,
  error_msg    text,
  duration_ms  integer,
  created      timestamptz not null default now()
);
create index if not exists _kilerstack_request_log_created_idx on net._kilerstack_request_log (created);
create index if not exists _kilerstack_request_log_id_idx on net._kilerstack_request_log (id);

revoke all on net.http_request_queue, net._http_response, net._kilerstack_request_log from public;
grant select on net._http_response to public;
grant select on net.http_request_queue, net._kilerstack_request_log to postgres, service_role;
grant usage, select on net.http_request_queue_id_seq to postgres;

-- Percent-encodes a query string part (RFC 3986 unreserved characters stay).
create or replace function net._urlencode_string(string character varying) returns text
language plpgsql immutable set search_path = pg_catalog as $$
declare
  bytes bytea := convert_to(string, 'UTF8');
  out text := '';
  b int;
  i int;
begin
  for i in 0 .. length(bytes) - 1 loop
    b := get_byte(bytes, i);
    if (b between 48 and 57) or (b between 65 and 90) or (b between 97 and 122) or b in (45, 46, 95, 126) then
      out := out || chr(b);
    else
      out := out || '%' || upper(lpad(to_hex(b), 2, '0'));
    end if;
  end loop;
  return out;
end
$$;

-- Appends "key=value" pairs (already encoded) to the query string of a URL.
create or replace function net._encode_url_with_params_array(url text, params_array text[]) returns text
language plpgsql immutable set search_path = pg_catalog as $$
declare
  frag text := '';
  base text := url;
  joined text;
begin
  if params_array is null or coalesce(array_length(params_array, 1), 0) = 0 then
    return url;
  end if;
  if position('#' in base) > 0 then
    frag := substr(base, position('#' in base));
    base := substr(base, 1, position('#' in base) - 1);
  end if;
  joined := array_to_string(params_array, '&');
  if position('?' in base) = 0 then
    base := base || '?' || joined;
  elsif right(base, 1) in ('?', '&') then
    base := base || joined;
  else
    base := base || '&' || joined;
  end if;
  return base || frag;
end
$$;

-- kilerstack listens on this channel; the notification arrives when the
-- transaction that queued the request commits.
create or replace function net.wake() returns void
language plpgsql set search_path = pg_catalog as $$ begin perform pg_notify('kilerstack_net', ''); end $$;

create or replace function net.check_worker_is_up() returns void
language plpgsql set search_path = pg_catalog as $$ begin null; end $$;

create or replace function net.wait_until_running() returns void
language plpgsql set search_path = pg_catalog as $$ begin null; end $$;

create or replace function net.worker_restart() returns boolean
language sql set search_path = pg_catalog as $$ select true $$;

create or replace function net.http_get(url text, params jsonb default '{}'::jsonb, headers jsonb default '{}'::jsonb,
                                        timeout_milliseconds integer default 5000)
returns bigint
language plpgsql security definer set search_path = pg_catalog as $$
declare
    request_id bigint;
    params_array text[];
begin
    select coalesce(array_agg(net._urlencode_string(key) || '=' || net._urlencode_string(value)), '{}')
    into params_array
    from jsonb_each_text(params);

    insert into net.http_request_queue(method, url, headers, timeout_milliseconds)
    values (
        'GET',
        net._encode_url_with_params_array(url, params_array),
        headers,
        timeout_milliseconds
    )
    returning id
    into request_id;

    perform net.wake();

    return request_id;
end
$$;

create or replace function net.http_post(url text, body jsonb default '{}'::jsonb, params jsonb default '{}'::jsonb,
                                         headers jsonb default '{"Content-Type": "application/json"}'::jsonb,
                                         timeout_milliseconds integer default 5000)
returns bigint
language plpgsql security definer set search_path = pg_catalog as $$
declare
    request_id bigint;
    params_array text[];
    content_type text;
begin
    select
        header_value into content_type
    from
        jsonb_each_text(coalesce(headers, '{}'::jsonb)) r(header_name, header_value)
    where
        lower(header_name) = 'content-type'
    limit
        1;

    if content_type is null then
        select headers || '{"Content-Type": "application/json"}'::jsonb into headers;
    end if;

    if content_type <> 'application/json' then
        raise exception 'Content-Type header must be "application/json"';
    end if;

    select
        coalesce(array_agg(net._urlencode_string(key) || '=' || net._urlencode_string(value)), '{}')
    into
        params_array
    from
        jsonb_each_text(params);

    insert into net.http_request_queue(method, url, headers, body, timeout_milliseconds)
    values (
        'POST',
        net._encode_url_with_params_array(url, params_array),
        headers,
        convert_to(body::text, 'UTF8'),
        timeout_milliseconds
    )
    returning id
    into request_id;

    perform net.wake();

    return request_id;
end
$$;

create or replace function net.http_delete(url text, params jsonb default '{}'::jsonb, headers jsonb default '{}'::jsonb,
                                           timeout_milliseconds integer default 5000, body jsonb default null)
returns bigint
language plpgsql security definer set search_path = pg_catalog as $$
declare
    request_id bigint;
    params_array text[];
begin
    select coalesce(array_agg(net._urlencode_string(key) || '=' || net._urlencode_string(value)), '{}')
    into params_array
    from jsonb_each_text(params);

    insert into net.http_request_queue(method, url, headers, body, timeout_milliseconds)
    values (
        'DELETE',
        net._encode_url_with_params_array(url, params_array),
        headers,
        convert_to(body::text, 'UTF8'),
        timeout_milliseconds
    )
    returning id
    into request_id;

    perform net.wake();

    return request_id;
end
$$;

create or replace function net._await_response(request_id bigint) returns boolean
language plpgsql set search_path = pg_catalog as $$
declare
    rec net._http_response;
begin
    while rec is null loop
        select *
        into rec
        from net._http_response
        where id = request_id;

        if rec is null then
            perform pg_sleep(0.05);
        end if;
    end loop;

    return true;
end
$$;

create or replace function net._http_collect_response(request_id bigint, async boolean default true)
returns net.http_response_result
language plpgsql set search_path = pg_catalog as $$
declare
    rec net._http_response;
    req_exists boolean;
begin

    if not async then
        perform net._await_response(request_id);
    end if;

    select *
    into rec
    from net._http_response
    where id = request_id;

    if rec is null or rec.error_msg is not null then
        return (
            'ERROR',
            coalesce(rec.error_msg, 'request matching request_id not found'),
            null
        )::net.http_response_result;

    end if;

    return (
        'SUCCESS',
        'ok',
        (
            rec.status_code,
            rec.headers,
            rec.content
        )::net.http_response
    )::net.http_response_result;
end;
$$;

create or replace function net.http_collect_response(request_id bigint, async boolean default true)
returns net.http_response_result
language plpgsql set search_path = pg_catalog as $$
begin
  raise notice 'The net.http_collect_response function is deprecated.';
  return net._http_collect_response(request_id, async);
end;
$$;
