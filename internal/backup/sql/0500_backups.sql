-- kilerstack meta DB: backup index. Files live under <data dir>/backups/<ref>/.
-- No foreign key to projects: backups of a deleted project stay restorable.
create table if not exists backups (
  id           bigserial primary key,
  ref          text not null,
  project_name text not null default '',
  path         text not null,              -- dump file, relative to the data dir
  size         bigint not null default 0,
  storage_path text,                       -- storage tar.gz, relative to the data dir
  storage_size bigint not null default 0,
  kind         text not null default 'manual',  -- manual | nightly
  created_at   timestamptz not null default now()
);
create index if not exists backups_ref_created_idx on backups (ref, created_at desc);
