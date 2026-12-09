-- kilerstack meta DB: project registry and per-project settings.
create table if not exists projects (
  ref         text primary key,
  name        text not null,
  db_name     text not null unique,
  jwt_secret  text not null,
  anon_key    text not null,
  service_key text not null,
  rest_port   integer not null unique,
  auth_port   integer not null unique,
  -- desired state: creating | running | stopped | error
  status      text not null default 'creating',
  created_at  timestamptz not null default now()
);

-- scope auth: GoTrue env (GOTRUE_SMTP_*, GOTRUE_EXTERNAL_*, GOTRUE_MAILER_AUTOCONFIRM, ...)
-- scope rest: PostgREST env (PGRST_*)
-- scope functions: edge function secrets (read by the functions package)
create table if not exists project_env (
  ref   text not null references projects(ref) on delete cascade,
  scope text not null check (scope in ('auth', 'rest', 'functions')),
  key   text not null,
  value text not null,
  primary key (ref, scope, key)
);
