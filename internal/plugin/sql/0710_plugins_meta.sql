-- Installed plugins per project (internal/plugin). The package of the
-- installed version lives in <data dir>/plugins/<ref>/<id>/.
--   status         installed | needs-setup (a required secret is missing) |
--                  disabled | error | orphaned (uninstalled, data kept)
--   data_orphaned  uninstall kept the schema; a new install continues from it
create table if not exists plugins (
  ref           text not null references projects(ref) on delete cascade,
  id            text not null,
  version       text not null,
  status        text not null default 'installed'
                check (status in ('installed', 'needs-setup', 'disabled', 'error', 'orphaned')),
  disabled      boolean not null default false,
  data_orphaned boolean not null default false,
  error         text not null default '',
  manifest      jsonb not null,
  health_ok     boolean,
  health_error  text not null default '',
  health_at     timestamptz,
  installed_at  timestamptz not null default now(),
  updated_at    timestamptz not null default now(),
  primary key (ref, id)
);

-- Migration files applied per plugin. A recorded file never runs again.
create table if not exists plugin_migrations (
  ref        text not null,
  id         text not null,
  file       text not null,
  checksum   text not null,
  applied_at timestamptz not null default now(),
  primary key (ref, id, file),
  foreign key (ref, id) references plugins (ref, id) on delete cascade
);

-- Setting values (JSON) set by the user; defaults come from the manifest.
create table if not exists plugin_settings (
  ref   text not null,
  id    text not null,
  key   text not null,
  value jsonb not null,
  primary key (ref, id, key),
  foreign key (ref, id) references plugins (ref, id) on delete cascade
);
