-- kilerstack meta DB: saved SQL editor queries of the panel (per project).
create table if not exists sql_snippets (
  id         bigserial primary key,
  ref        text not null,
  name       text not null,
  sql        text not null default '',
  favorite   boolean not null default false,
  created_at timestamptz not null default now(),
  updated_at timestamptz not null default now()
);
create index if not exists sql_snippets_ref_idx on sql_snippets (ref, updated_at desc);
