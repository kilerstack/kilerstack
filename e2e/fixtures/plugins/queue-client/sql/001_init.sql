create table if not exists received (
  id       bigint generated always as identity primary key,
  job_id   bigint not null,
  attempt  integer not null,
  payload  jsonb not null,
  at       timestamptz not null default now()
);
