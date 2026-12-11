-- Plugins (docs/plugins.md): two guards in every project database that keep a
-- plugin login inside the permissions of its manifest.

-- 1. pg_net. The shim gave the net schema to PUBLIC, so any login could send
--    HTTP requests from SQL, around the net: list of a plugin. Supabase grants
--    it to named roles only; so does kilerstack now. A plugin login is not one
--    of them.
do $$
begin
  if exists (select from pg_namespace where nspname = 'net') then
    revoke usage on schema net from public;
    grant usage on schema net to postgres, anon, authenticated, service_role;
    if exists (select from pg_roles where rolname = 'supabase_functions_admin') then
      grant usage on schema net to supabase_functions_admin;
    end if;
  end if;
end
$$;

-- 2. Trigger functions. kilerstack creates the triggers a manifest lists
--    (plugin_<_id>__<n>) on tables outside the plugin. They fire for any
--    caller: GoTrue, PostgREST roles, postgres. A SECURITY INVOKER function
--    written by the plugin would run with the caller's rights. Install checks
--    that each function is SECURITY DEFINER and owned by the plugin login;
--    this event trigger keeps it so when the plugin replaces the function later.
create or replace function extensions.plugin_trigger_guard() returns event_trigger
language plpgsql security invoker set search_path = pg_catalog as $$
declare
  bad text;
begin
  select t.tgname || ' on ' || t.tgrelid::regclass::text into bad
    from pg_trigger t
    join pg_proc p on p.oid = t.tgfoid
    join pg_namespace n on n.oid = p.pronamespace
   where not t.tgisinternal
     and t.tgname ~ '^plugin_[a-z0-9_]+__[0-9]+$'
     and n.nspname like 'plugin\_%'
     and (not p.prosecdef or p.proowner <> n.nspowner)
   limit 1;
  if bad is not null then
    raise exception 'plugin trigger % must call a SECURITY DEFINER function owned by the plugin login', bad
      using hint = 'The trigger fires for every caller; the function must run with the rights of the plugin, not of the caller.';
  end if;
end
$$;
revoke all on function extensions.plugin_trigger_guard() from public;

drop event trigger if exists plugin_trigger_guard;
create event trigger plugin_trigger_guard on ddl_command_end
  when tag in ('CREATE FUNCTION', 'ALTER FUNCTION', 'CREATE PROCEDURE', 'ALTER PROCEDURE', 'ALTER ROUTINE', 'CREATE TRIGGER')
  execute function extensions.plugin_trigger_guard();
