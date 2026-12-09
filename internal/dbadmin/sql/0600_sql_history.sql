-- kilerstack meta DB: SQL editor history of the panel (last 50 per project are kept).
create table if not exists sql_history (
  id     bigserial primary key,
  ref    text not null,
  sql    text not null,
  ran_at timestamptz not null default now(),
  ok     boolean not null,
  ms     integer not null default 0
);
create index if not exists sql_history_ref_idx on sql_history (ref, id desc);
