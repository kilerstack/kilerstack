-- kilerstack_template: objects every project DB needs besides the Supabase image defaults.

-- Supabase CLI compatible migration history (kilerstack db push writes here).
create schema if not exists supabase_migrations;
create table if not exists supabase_migrations.schema_migrations (
  version    text not null primary key,
  statements text[],
  name       text
);
grant usage on schema supabase_migrations to postgres;
grant all on all tables in schema supabase_migrations to postgres;

-- Project migrations run "alter publication supabase_realtime add table ...".
-- The publication starts empty.
do $$
begin
  if not exists (select 1 from pg_publication where pubname = 'supabase_realtime') then
    create publication supabase_realtime;
  end if;
end $$;
