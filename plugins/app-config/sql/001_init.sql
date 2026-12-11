-- Runs as the plugin login with search_path = plugin_app_config.

create table if not exists config (
  key         text primary key check (key ~ '^[A-Za-z0-9_.-]{1,64}$'),
  value       jsonb not null,
  description text not null default '',
  updated_at  timestamptz not null default now()
);

create table if not exists flags (
  name            text primary key check (name ~ '^[A-Za-z0-9_.-]{1,64}$'),
  enabled         boolean not null default false,
  rollout_percent integer not null default 100 check (rollout_percent between 0 and 100),
  description     text not null default '',
  updated_at      timestamptz not null default now()
);
