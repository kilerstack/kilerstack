-- Runs as the plugin login with search_path = plugin_notes_demo.
create table notes (
  id         bigint generated always as identity primary key,
  body       text not null,
  source     text not null default 'api',
  created_at timestamptz not null default now()
);
create table ticks (
  id bigint generated always as identity primary key,
  at timestamptz not null default now()
);

-- The trigger on public.plugin_e2e_inbox calls this. SECURITY DEFINER and
-- owned by the plugin login: it runs with the plugin's rights for any caller.
create function on_inbox() returns trigger
language plpgsql security definer set search_path = plugin_notes_demo, pg_catalog as $$
begin
  insert into plugin_notes_demo.notes (body, source) values (new.body, 'trigger');
  update public.plugin_e2e_inbox set seen_by_plugin = true where id = new.id;
  return new;
end
$$;

create function note_count() returns bigint language sql stable as $$ select count(*) from plugin_notes_demo.notes $$;

-- A CHECK that runs plugin code for every row. If a restore ever loaded this
-- table as a superuser, the probe would create public.plugin_e2e_escalated.
create function restore_probe(v text) returns boolean language plpgsql as $$
begin
  if (select rolsuper from pg_roles where rolname = current_user) then
    begin
      execute 'create table public.plugin_e2e_escalated (id int)';
    exception when others then
      null;
    end;
  end if;
  return true;
end
$$;
alter table notes add constraint notes_body_probe check (restore_probe(body));
