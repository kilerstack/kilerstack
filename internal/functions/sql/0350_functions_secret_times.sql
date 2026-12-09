-- When each function secret was last set (project_env has no time column).
create table if not exists functions_secret_times (
  ref        text not null references projects(ref) on delete cascade,
  name       text not null,
  updated_at timestamptz not null default now(),
  primary key (ref, name)
);
