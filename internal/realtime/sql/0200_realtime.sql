-- Realtime (v2, multi-tenant). Applied to kilerstack_template and to every project DB.
--
-- The Realtime container creates the `realtime` schema objects (subscription,
-- messages, apply_rls, list_changes, ...) itself when a project is registered
-- as a tenant. This migration only prepares what that step and the clients need.

-- Roles are cluster-wide. Create the owner role up front so two tenants that
-- register at the same moment do not race on CREATE ROLE.
do $$
begin
  if not exists (select 1 from pg_roles where rolname = 'supabase_realtime_admin') then
    create role supabase_realtime_admin noinherit;
  end if;
end $$;

create schema if not exists realtime;

grant usage on schema realtime to postgres, anon, authenticated, service_role;
grant all on schema realtime to supabase_realtime_admin;

-- Project migrations run "alter publication supabase_realtime add table ...".
-- Core creates the publication; keep this safe if the order ever changes.
do $$
begin
  if not exists (select 1 from pg_publication where pubname = 'supabase_realtime') then
    create publication supabase_realtime;
  end if;
end $$;
