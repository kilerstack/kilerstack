-- Plugin exports (docs/plugins.md): a plugin may offer SQL functions of its
-- schema to the roles of the app (manifest key exports), for example
-- is_premium(uuid) that the app's own RLS policies call. Such a function runs
-- for any caller, so it must run with the plugin's rights only.

-- 1. Why a function of a plugin schema may not be offered to the app's roles,
--    or null when it may: a plain function, SECURITY DEFINER, owned by the
--    plugin login (the schema owner), with search_path pinned to the plugin
--    schema, pg_catalog, extensions and pg_temp only.
create or replace function extensions.plugin_export_problem(fn oid) returns text
language plpgsql stable security invoker set search_path = pg_catalog as $$
declare
  f record;
  sp text;
  part text;
begin
  select p.prokind, p.prosecdef, p.proowner, p.prorettype, p.proconfig, n.nspname, n.nspowner
    into f from pg_proc p join pg_namespace n on n.oid = p.pronamespace where p.oid = fn;
  if not found then
    return 'does not exist';
  end if;
  if f.prokind <> 'f' then
    return 'must be a plain function (not a procedure or aggregate)';
  end if;
  if f.prorettype in ('trigger'::regtype, 'event_trigger'::regtype) then
    return 'is a trigger function';
  end if;
  if not f.prosecdef then
    return 'must be SECURITY DEFINER';
  end if;
  if f.proowner <> f.nspowner then
    return 'must be owned by the plugin login';
  end if;
  select substr(c, 13) into sp from unnest(f.proconfig) c where c like 'search\_path=%';
  if sp is null then
    return 'must pin search_path (set search_path = ... in its definition)';
  end if;
  foreach part in array string_to_array(sp, ',') loop
    part := btrim(btrim(part), '"');
    if part not in (f.nspname, 'pg_catalog', 'pg_temp', 'extensions', '') then
      return format('may set search_path to %s, pg_catalog, extensions and pg_temp only, not %s', f.nspname, part);
    end if;
  end loop;
  return null;
end
$$;
revoke all on function extensions.plugin_export_problem(oid) from public;

-- 2. Functions of plugin schemas were executable by PUBLIC (the Postgres
--    default). Roles that get USAGE on a plugin schema for triggers or exports
--    must reach only the functions granted to them by name.
do $$
declare
  s record;
begin
  for s in select nspname, nspowner::regrole::text as owner from pg_namespace where nspname like 'plugin\_%' loop
    execute format('revoke execute on all routines in schema %I from public', s.nspname);
    execute format('alter default privileges for role %s in schema %I revoke execute on functions from public', s.owner, s.nspname);
  end loop;
end
$$;

-- 3. The guard of 0700 also keeps exports safe. A function of a plugin schema
--    that anon, authenticated or service_role can call (USAGE on the schema
--    and EXECUTE) must pass plugin_export_problem. It runs after function DDL
--    and after GRANT, so a plugin cannot replace an export with an invoker
--    function, unpin its search_path, or grant another function to the app.
--    SECURITY DEFINER: the plugin login has no right on extensions.
create or replace function extensions.plugin_trigger_guard() returns event_trigger
language plpgsql security definer set search_path = pg_catalog as $$
declare
  bad text;
  why text;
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

  select p.oid::regprocedure::text, extensions.plugin_export_problem(p.oid) into bad, why
    from pg_proc p
    join pg_namespace n on n.oid = p.pronamespace
   where n.nspname like 'plugin\_%'
     and p.prorettype <> 'trigger'::regtype
     and exists (select from pg_roles r
                  where r.rolname in ('anon', 'authenticated', 'service_role')
                    and has_schema_privilege(r.oid, n.oid, 'USAGE')
                    and has_function_privilege(r.oid, p.oid, 'EXECUTE'))
     and extensions.plugin_export_problem(p.oid) is not null
   limit 1;
  if bad is not null then
    raise exception 'plugin function % is callable by the app''s roles and %', bad, why
      using hint = 'An exported function must be SECURITY DEFINER, owned by the plugin login, with set search_path = <plugin schema>, pg_temp.';
  end if;
end
$$;
revoke all on function extensions.plugin_trigger_guard() from public;

drop event trigger if exists plugin_trigger_guard;
create event trigger plugin_trigger_guard on ddl_command_end
  when tag in ('CREATE FUNCTION', 'ALTER FUNCTION', 'CREATE PROCEDURE', 'ALTER PROCEDURE', 'ALTER ROUTINE', 'CREATE TRIGGER', 'GRANT')
  execute function extensions.plugin_trigger_guard();
