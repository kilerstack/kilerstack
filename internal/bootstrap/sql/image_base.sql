-- kilerstack base layer: roles, schemas, grants and event triggers that every
-- project database inherits from the "postgres" database.
--
-- The Supabase Postgres image creates all of this at init time. A kilerstack
-- Postgres image (images/postgres) and a plain Postgres 17 with the extensions
-- need it from us. kilerstack applies this file to the "postgres" database,
-- as a superuser, when the roles are missing (internal/bootstrap), and the
-- kilerstack image runs the same file at init (images/postgres/init).
--
-- It must be idempotent: every statement can run twice.
--
-- Derived from the init scripts and migrations of supabase/postgres
-- (tag 17.12.0.006), PostgreSQL License, Copyright (c) 2020, Supabase.
-- See third_party/README.md. The end state was checked against that image
-- (roles, grants, default privileges, schemas, event triggers).
-- Left out on purpose: supautils, pgsodium, supabase_vault, pgbouncer, pg_cron
-- and pg_net event triggers (kilerstack provides its own cron and net shims).

-- ---------------------------------------------------------------- roles ----

do $$
begin
  -- The Supabase image demotes postgres after its init. We create it demoted.
  if not exists (select from pg_roles where rolname = 'postgres') then
    create role postgres login createdb createrole replication bypassrls;
  end if;
  if not exists (select from pg_roles where rolname = 'supabase_admin') then
    create role supabase_admin login superuser createdb createrole replication bypassrls;
  end if;
  if not exists (select from pg_roles where rolname = 'supabase_replication_admin') then
    create role supabase_replication_admin login replication;
  end if;
  if not exists (select from pg_roles where rolname = 'supabase_etl_admin') then
    create role supabase_etl_admin login replication bypassrls;
  end if;
  if not exists (select from pg_roles where rolname = 'supabase_read_only_user') then
    create role supabase_read_only_user login bypassrls;
  end if;
  if not exists (select from pg_roles where rolname = 'dashboard_user') then
    create role dashboard_user nosuperuser createdb createrole replication;
  end if;
  if not exists (select from pg_roles where rolname = 'supabase_privileged_role') then
    create role supabase_privileged_role;
  end if;
  if not exists (select from pg_roles where rolname = 'anon') then
    create role anon nologin noinherit;
  end if;
  if not exists (select from pg_roles where rolname = 'authenticated') then
    create role authenticated nologin noinherit;
  end if;
  if not exists (select from pg_roles where rolname = 'service_role') then
    create role service_role nologin noinherit bypassrls;
  end if;
  if not exists (select from pg_roles where rolname = 'authenticator') then
    create role authenticator login noinherit;
  end if;
  if not exists (select from pg_roles where rolname = 'supabase_auth_admin') then
    create role supabase_auth_admin noinherit createrole login noreplication;
  end if;
  if not exists (select from pg_roles where rolname = 'supabase_storage_admin') then
    create role supabase_storage_admin noinherit createrole login noreplication;
  end if;
  if not exists (select from pg_roles where rolname = 'supabase_realtime_admin') then
    create role supabase_realtime_admin noinherit;
  end if;
end $$;

-- Attributes in their final state (a no-op when the role was just created).
alter role supabase_admin with superuser createdb createrole replication bypassrls;
alter role postgres with nosuperuser createdb createrole login replication bypassrls;
alter role anon inherit;
alter role authenticated inherit;
alter role service_role inherit;

grant pg_read_all_data to supabase_etl_admin, supabase_read_only_user;
grant pg_monitor to supabase_etl_admin, supabase_read_only_user;
grant supabase_privileged_role to postgres, supabase_etl_admin;

grant anon, authenticated, service_role to authenticator;
-- The API roles are members of postgres so that "set role" from postgres and the
-- panel's role switch work. PG16+ syntax keeps the admin option.
grant anon, authenticated, service_role, authenticator, pg_monitor, pg_read_all_data, pg_signal_backend
  to postgres with admin option;
grant pg_create_subscription to postgres with admin option;
grant authenticator to supabase_storage_admin;
-- postgres manages auth and storage objects through supabase_admin, not by role membership
-- (migration 20250421084701_revoke_admin_roles_from_postgres).

-- Per-role settings.
-- pg-safeupdate (when the library is installed) makes PostgREST refuse UPDATE and DELETE without WHERE.
do $$
begin
  if exists (select 1 from pg_ls_dir((select setting from pg_config() where name = 'PKGLIBDIR')) f where f = 'safeupdate.so') then
    alter role authenticator set session_preload_libraries = 'safeupdate';
  end if;
end $$;
alter role anon set statement_timeout = '3s';
alter role authenticated set statement_timeout = '8s';
alter role authenticator set statement_timeout = '8s';
alter role authenticator set lock_timeout = '8s';
-- supabase_admin and postgres search paths include extensions.
alter role supabase_admin set search_path to "$user", public, auth, extensions;
alter role postgres set search_path to "$user", public, extensions;
alter role supabase_auth_admin set search_path = "auth";
alter role supabase_auth_admin set idle_in_transaction_session_timeout to 60000;
alter role supabase_storage_admin set search_path = "storage";
alter role supabase_read_only_user set default_transaction_read_only = on;
alter role supabase_admin set log_statement = none;
alter role supabase_auth_admin set log_statement = none;
alter role supabase_storage_admin set log_statement = none;

alter database postgres owner to postgres;
grant all on database postgres to postgres;
grant all on database postgres to dashboard_user;
grant create on database postgres to supabase_etl_admin;
grant create on database postgres to supabase_storage_admin;

-- -------------------------------------------------------------- realtime ----

do $$
begin
  if not exists (select from pg_publication where pubname = 'supabase_realtime') then
    create publication supabase_realtime;
  end if;
end $$;

-- ----------------------------------------------------------- extensions ----

create schema if not exists extensions authorization postgres;
grant usage on schema extensions to postgres, anon, authenticated, service_role;
grant all on schema extensions to postgres, dashboard_user;

create extension if not exists "uuid-ossp" with schema extensions;
create extension if not exists pgcrypto with schema extensions;
create extension if not exists pg_stat_statements with schema extensions;

-- ------------------------------------------------------- public schema ----

grant usage on schema public to postgres, anon, authenticated, service_role;
alter default privileges for role postgres in schema public grant all on tables to postgres, anon, authenticated, service_role;
alter default privileges for role postgres in schema public grant all on functions to postgres, anon, authenticated, service_role;
alter default privileges for role postgres in schema public grant all on sequences to postgres, anon, authenticated, service_role;
alter default privileges for role supabase_admin in schema public grant all on tables to postgres, anon, authenticated, service_role;
alter default privileges for role supabase_admin in schema public grant all on functions to postgres, anon, authenticated, service_role;
alter default privileges for role supabase_admin in schema public grant all on sequences to postgres, anon, authenticated, service_role;

-- ------------------------------------------------------------------ auth ----
-- The first GoTrue migrations expect these tables (the version rows below make
-- GoTrue skip them). Same shape as the Supabase image.

create schema if not exists auth authorization supabase_admin;

create table if not exists auth.users (
    instance_id uuid null,
    id uuid not null unique,
    aud varchar(255) null,
    "role" varchar(255) null,
    email varchar(255) null unique,
    encrypted_password varchar(255) null,
    confirmed_at timestamptz null,
    invited_at timestamptz null,
    confirmation_token varchar(255) null,
    confirmation_sent_at timestamptz null,
    recovery_token varchar(255) null,
    recovery_sent_at timestamptz null,
    email_change_token varchar(255) null,
    email_change varchar(255) null,
    email_change_sent_at timestamptz null,
    last_sign_in_at timestamptz null,
    raw_app_meta_data jsonb null,
    raw_user_meta_data jsonb null,
    is_super_admin bool null,
    created_at timestamptz null,
    updated_at timestamptz null,
    constraint users_pkey primary key (id)
);
create index if not exists users_instance_id_email_idx on auth.users using btree (instance_id, email);
create index if not exists users_instance_id_idx on auth.users using btree (instance_id);
comment on table auth.users is 'Auth: Stores user login data within a secure schema.';

create table if not exists auth.refresh_tokens (
    instance_id uuid null,
    id bigserial not null,
    "token" varchar(255) null,
    user_id varchar(255) null,
    revoked bool null,
    created_at timestamptz null,
    updated_at timestamptz null,
    constraint refresh_tokens_pkey primary key (id)
);
create index if not exists refresh_tokens_instance_id_idx on auth.refresh_tokens using btree (instance_id);
create index if not exists refresh_tokens_instance_id_user_id_idx on auth.refresh_tokens using btree (instance_id, user_id);
create index if not exists refresh_tokens_token_idx on auth.refresh_tokens using btree (token);
comment on table auth.refresh_tokens is 'Auth: Store of tokens used to refresh JWT tokens once they expire.';

create table if not exists auth.instances (
    id uuid not null,
    uuid uuid null,
    raw_base_config text null,
    created_at timestamptz null,
    updated_at timestamptz null,
    constraint instances_pkey primary key (id)
);
comment on table auth.instances is 'Auth: Manages users across multiple sites.';

create table if not exists auth.audit_log_entries (
    instance_id uuid null,
    id uuid not null,
    payload json null,
    created_at timestamptz null,
    constraint audit_log_entries_pkey primary key (id)
);
create index if not exists audit_logs_instance_id_idx on auth.audit_log_entries using btree (instance_id);
comment on table auth.audit_log_entries is 'Auth: Audit trail for user actions.';

create table if not exists auth.schema_migrations (
    "version" varchar(255) not null,
    constraint schema_migrations_pkey primary key ("version")
);
comment on table auth.schema_migrations is 'Auth: Manages updates to the auth system.';

insert into auth.schema_migrations (version)
values ('20171026211738'), ('20171026211808'), ('20171026211834'), ('20180103212743'),
       ('20180108183307'), ('20180119214651'), ('20180125194653')
on conflict do nothing;

create or replace function auth.uid() returns uuid as $$
  select nullif(current_setting('request.jwt.claim.sub', true), '')::uuid;
$$ language sql stable;

create or replace function auth.role() returns text as $$
  select nullif(current_setting('request.jwt.claim.role', true), '')::text;
$$ language sql stable;

create or replace function auth.email() returns text as $$
  select nullif(current_setting('request.jwt.claim.email', true), '')::text;
$$ language sql stable;

grant usage on schema auth to anon, authenticated, service_role;
grant all privileges on schema auth to supabase_auth_admin;
grant all privileges on all tables in schema auth to supabase_auth_admin;
grant all privileges on all sequences in schema auth to supabase_auth_admin;
alter table auth.users owner to supabase_auth_admin;
alter table auth.refresh_tokens owner to supabase_auth_admin;
alter table auth.audit_log_entries owner to supabase_auth_admin;
alter table auth.instances owner to supabase_auth_admin;
alter table auth.schema_migrations owner to supabase_auth_admin;
alter sequence auth.refresh_tokens_id_seq owner to supabase_auth_admin;
alter function auth.uid() owner to supabase_auth_admin;
alter function auth.role() owner to supabase_auth_admin;
alter function auth.email() owner to supabase_auth_admin;

grant usage on schema auth to postgres;
grant all on schema auth to dashboard_user;
grant all on all tables in schema auth to postgres, dashboard_user;
grant all on all sequences in schema auth to postgres, dashboard_user;
grant all on all routines in schema auth to dashboard_user;
revoke all on function auth.uid(), auth.role(), auth.email() from postgres;
revoke all on auth.schema_migrations from dashboard_user, postgres;
alter default privileges for role supabase_auth_admin in schema auth grant all on tables to postgres, dashboard_user;
alter default privileges for role supabase_auth_admin in schema auth grant all on sequences to postgres, dashboard_user;
alter default privileges for role supabase_auth_admin in schema auth grant all on routines to postgres, dashboard_user;

-- --------------------------------------------------------------- storage ----

create schema if not exists storage authorization supabase_admin;
grant usage on schema storage to postgres, anon, authenticated, service_role;
grant usage on schema storage to postgres with grant option;
grant all on schema storage to supabase_storage_admin with grant option;
grant all on schema storage to dashboard_user;
alter default privileges for role postgres in schema storage grant all on tables to postgres, anon, authenticated, service_role;
alter default privileges for role postgres in schema storage grant all on functions to postgres, anon, authenticated, service_role;
alter default privileges for role postgres in schema storage grant all on sequences to postgres, anon, authenticated, service_role;

-- -------------------------------------------------------------- realtime ----
-- Schema "realtime": the Realtime server creates its tables here.

create schema if not exists realtime authorization supabase_admin;
grant usage on schema realtime to postgres;
alter default privileges for role supabase_admin in schema realtime grant all on tables to postgres, dashboard_user;
alter default privileges for role supabase_admin in schema realtime grant all on sequences to postgres, dashboard_user;
alter default privileges for role supabase_admin in schema realtime grant all on routines to postgres, dashboard_user;

-- ------------------------------------------------ extensions schema (cont) ----

grant all privileges on all tables in schema extensions to postgres with grant option;
grant all privileges on all routines in schema extensions to postgres with grant option;
grant all privileges on all sequences in schema extensions to postgres with grant option;
alter default privileges for role supabase_admin in schema extensions grant all on tables to postgres with grant option;
alter default privileges for role supabase_admin in schema extensions grant all on routines to postgres with grant option;
alter default privileges for role supabase_admin in schema extensions grant all on sequences to postgres with grant option;
grant all on all tables in schema extensions to dashboard_user;
grant all on all sequences in schema extensions to dashboard_user;
grant all on all routines in schema extensions to dashboard_user;

-- pg_reload_conf for postgres (migration 20251105172723).
grant execute on function pg_catalog.pg_reload_conf() to postgres with grant option;

-- Large object file access stays with the superuser (migration 20240124080435).
alter function pg_catalog.lo_export owner to supabase_admin;
alter function pg_catalog.lo_import(text) owner to supabase_admin;
alter function pg_catalog.lo_import(text, oid) owner to supabase_admin;

-- ------------------------------------------------- PostgREST schema cache ----
-- A DDL change sends NOTIFY pgrst. PostgREST reloads its schema cache.

create or replace function extensions.pgrst_ddl_watch() returns event_trigger
    language plpgsql
    set search_path to pg_catalog, pg_temp
    as $$
declare
  cmd record;
  obj_schema text;
begin
  for cmd in select * from pg_event_trigger_ddl_commands()
  loop
    -- triggers and rules have no schema of their own (schema_name is NULL),
    -- so use the schema of the table they belong to
    obj_schema := case
      when cmd.object_type in ('trigger', 'rule')
        then (pg_identify_object_as_address(cmd.classid, cmd.objid, cmd.objsubid)).object_names[1]
      else cmd.schema_name
    end;
    if cmd.command_tag in (
      'CREATE SCHEMA', 'ALTER SCHEMA'
    , 'CREATE TABLE', 'CREATE TABLE AS', 'SELECT INTO', 'ALTER TABLE'
    , 'CREATE FOREIGN TABLE', 'ALTER FOREIGN TABLE'
    , 'CREATE VIEW', 'ALTER VIEW'
    , 'CREATE MATERIALIZED VIEW', 'ALTER MATERIALIZED VIEW'
    , 'CREATE FUNCTION', 'ALTER FUNCTION'
    , 'CREATE TRIGGER'
    , 'CREATE TYPE', 'ALTER TYPE'
    , 'CREATE RULE'
    , 'COMMENT'
    )
    -- don't notify in case of CREATE TEMP table or other objects created on pg_temp
    -- also exclude any objects inside Supabase schemas
    and coalesce(obj_schema, '') not in ('pg_temp', 'auth', 'realtime', '_realtime', 'storage')
    then
      notify pgrst, 'reload schema';
    end if;
  end loop;
end; $$;

create or replace function extensions.pgrst_drop_watch() returns event_trigger
    language plpgsql
    set search_path to pg_catalog, pg_temp
    as $$
declare
  obj record;
  obj_schema text;
begin
  for obj in select * from pg_event_trigger_dropped_objects()
  loop
    obj_schema := case
      when obj.object_type in ('trigger', 'rule') then obj.address_names[1]
      else obj.schema_name
    end;
    if obj.object_type in (
      'schema'
    , 'table'
    , 'foreign table'
    , 'view'
    , 'materialized view'
    , 'function'
    , 'trigger'
    , 'type'
    , 'rule'
    )
    and obj.is_temporary is false
    and coalesce(obj_schema, '') not in ('pg_temp', 'auth', 'realtime', '_realtime', 'storage')
    then
      notify pgrst, 'reload schema';
    end if;
  end loop;
end; $$;

alter function extensions.pgrst_ddl_watch() owner to supabase_admin;
alter function extensions.pgrst_drop_watch() owner to supabase_admin;

drop event trigger if exists pgrst_ddl_watch;
create event trigger pgrst_ddl_watch on ddl_command_end execute procedure extensions.pgrst_ddl_watch();
drop event trigger if exists pgrst_drop_watch;
create event trigger pgrst_drop_watch on sql_drop execute procedure extensions.pgrst_drop_watch();
alter event trigger pgrst_ddl_watch owner to supabase_admin;
alter event trigger pgrst_drop_watch owner to supabase_admin;

-- ---------------------------------------------------------- pg_graphql ----
-- pg_graphql is off by default. The placeholder answers "not enabled" until
-- the extension is created; the event triggers wire it up and back.

create schema if not exists graphql authorization supabase_admin;
create schema if not exists graphql_public authorization supabase_admin;
grant usage on schema graphql_public to postgres with grant option;
grant usage on schema graphql_public to anon, authenticated, service_role;
alter default privileges for role supabase_admin in schema graphql_public grant all on sequences to postgres, anon, authenticated, service_role;
alter default privileges for role supabase_admin in schema graphql_public grant all on tables to postgres, anon, authenticated, service_role;
alter default privileges for role supabase_admin in schema graphql_public grant all on functions to postgres, anon, authenticated, service_role;
grant usage on schema graphql to postgres with grant option;
grant usage on schema graphql to anon, authenticated, service_role;
-- The event trigger functions below write ACLs for the schema "graphql" too.
alter default privileges for role supabase_admin in schema graphql grant all on sequences to postgres, anon, authenticated, service_role;
alter default privileges for role supabase_admin in schema graphql grant all on tables to postgres, anon, authenticated, service_role;
alter default privileges for role supabase_admin in schema graphql grant all on functions to postgres, anon, authenticated, service_role;

create or replace function graphql_public.graphql(
    "operationName" text default null,
    query text default null,
    variables jsonb default null,
    extensions jsonb default null
)
    returns jsonb
    language plpgsql
as $$
    declare
        server_version float;
    begin
        server_version = (select (split_part((select version()), ' ', 2))::float);
        if server_version >= 14 then
            return jsonb_build_object(
                'errors', jsonb_build_array(
                    jsonb_build_object(
                        'message', 'pg_graphql extension is not enabled.'
                    )
                )
            );
        else
            return jsonb_build_object(
                'errors', jsonb_build_array(
                    jsonb_build_object(
                        'message', 'pg_graphql is only available on projects running Postgres 14 onwards.'
                    )
                )
            );
        end if;
    end;
$$;
alter function graphql_public.graphql(text, text, jsonb, jsonb) owner to supabase_admin;

create or replace function extensions.grant_pg_graphql_access()
    returns event_trigger
    language plpgsql
    set search_path to pg_catalog, pg_temp
as $func$
begin
    if not exists (
        select 1
        from pg_catalog.pg_event_trigger_ddl_commands() ev
        join pg_catalog.pg_extension e on ev.objid = e.oid
        where e.extname = 'pg_graphql'
    ) then
        return;
    end if;
    drop function if exists graphql_public.graphql;
    create or replace function graphql_public.graphql(
        "operationName" text default null,
        query text default null,
        variables jsonb default null,
        extensions jsonb default null
    )
        returns jsonb
        language sql
    as $$
        select graphql.resolve(
            query := query,
            variables := coalesce(variables, '{}'),
            "operationName" := "operationName",
            extensions := extensions
        );
    $$;
    -- Attach the wrapper to the extension so DROP EXTENSION cascades to it,
    -- which in turn triggers set_graphql_placeholder to reinstall the "not enabled" stub.
    alter extension pg_graphql add function graphql_public.graphql(text, text, jsonb, jsonb);
    grant usage on schema graphql to postgres, anon, authenticated, service_role;
    grant execute on function graphql.resolve to postgres, anon, authenticated, service_role;
    grant usage on schema graphql to postgres with grant option;
    grant usage on schema graphql_public to postgres with grant option;
end;
$func$;
comment on function extensions.grant_pg_graphql_access is 'Grants access to pg_graphql';

create or replace function extensions.set_graphql_placeholder() returns event_trigger
    language plpgsql
    set search_path to pg_catalog, pg_temp
as $_$
    declare
    graphql_is_dropped bool;
    begin
    graphql_is_dropped = (
        select ev.schema_name = 'graphql_public'
        from pg_event_trigger_dropped_objects() as ev
        where ev.schema_name = 'graphql_public'
    );
    if graphql_is_dropped
    then
        create or replace function graphql_public.graphql(
            "operationName" text default null,
            query text default null,
            variables jsonb default null,
            extensions jsonb default null
        )
            returns jsonb
            language plpgsql
        as $$
            declare
                server_version float;
            begin
                server_version = (select (split_part((select version()), ' ', 2))::float);
                if server_version >= 14 then
                    return jsonb_build_object(
                        'errors', jsonb_build_array(
                            jsonb_build_object(
                                'message', 'pg_graphql extension is not enabled.'
                            )
                        )
                    );
                else
                    return jsonb_build_object(
                        'errors', jsonb_build_array(
                            jsonb_build_object(
                                'message', 'pg_graphql is only available on projects running Postgres 14 onwards.'
                            )
                        )
                    );
                end if;
            end;
        $$;
    end if;
    end;
$_$;
comment on function extensions.set_graphql_placeholder is 'Reintroduces placeholder function for graphql_public.graphql';

alter function extensions.grant_pg_graphql_access() owner to supabase_admin;
alter function extensions.set_graphql_placeholder() owner to supabase_admin;

drop event trigger if exists issue_pg_graphql_access;
create event trigger issue_pg_graphql_access on ddl_command_end when tag in ('CREATE EXTENSION')
    execute procedure extensions.grant_pg_graphql_access();
drop event trigger if exists issue_graphql_placeholder;
create event trigger issue_graphql_placeholder on sql_drop when tag in ('DROP EXTENSION')
    execute procedure extensions.set_graphql_placeholder();
alter event trigger issue_pg_graphql_access owner to supabase_admin;
alter event trigger issue_graphql_placeholder owner to supabase_admin;
