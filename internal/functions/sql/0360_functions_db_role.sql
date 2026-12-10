-- functions_db: the group of every project's functions login (<db>_fn, made
-- by internal/functions/dbrole.go). It has no login and no CONNECT on any
-- database. The logins are members of it and of service_role, so a function
-- that uses SUPABASE_DB_URL has the table rights of service_role plus the auth
-- schema, in its own project database only.
--
-- The role is cluster-wide; this file runs on the template and on every project
-- database, so the grants exist in each of them. Grants go to this shared role
-- and not to a per-project login, so a dump restores into any project.
do $$
begin
  if not exists (select from pg_roles where rolname = 'functions_db') then
    create role functions_db nologin noinherit;
  end if;
exception when duplicate_object then
  null; -- created by a parallel run
end
$$;

-- Functions often read auth.users through SUPABASE_DB_URL (Supabase gives them postgres).
grant usage on schema auth to functions_db;
grant all on all tables in schema auth to functions_db;
grant all on all sequences in schema auth to functions_db;
alter default privileges for role supabase_auth_admin in schema auth grant all on tables to functions_db;
alter default privileges for role supabase_auth_admin in schema auth grant all on sequences to functions_db;
