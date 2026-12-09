-- Per-project Realtime tenant settings that the panel changes (Realtime > Settings).
-- kilerstack applies them on top of its defaults every time it registers the tenant.
create table if not exists realtime_settings (
  ref        text not null references projects(ref) on delete cascade,
  key        text not null,
  value      jsonb not null,
  updated_at timestamptz not null default now(),
  primary key (ref, key)
);
