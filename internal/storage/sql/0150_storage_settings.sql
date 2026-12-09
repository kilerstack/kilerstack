-- Panel settings of the Storage feature (meta database).
create table if not exists storage_settings (
  key        text primary key,
  value      text not null,
  updated_at timestamptz not null default now()
);
