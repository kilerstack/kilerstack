-- Per-function settings (docs/plugins.md, Phase 0). Deploy makes a row with the
-- defaults; it goes away with the function row.
--   isolated   the function gets SUPABASE_URL, SUPABASE_ANON_KEY and the secrets
--              that name it, nothing else (no service key, no SUPABASE_DB_URL)
--   net_allow  hosts the function may connect to (builtin runtime only):
--              null = any host, '{}' = no network
create table if not exists function_settings (
  ref       text not null,
  slug      text not null,
  isolated  boolean not null default false,
  net_allow text[],
  primary key (ref, slug),
  foreign key (ref, slug) references functions (ref, slug) on delete cascade
);
insert into function_settings (ref, slug) select ref, slug from functions on conflict do nothing;

-- A function secret can name the functions that see it. null keeps the old
-- meaning: every function that is not isolated sees it.
alter table project_env add column if not exists functions text[];
