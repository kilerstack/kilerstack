-- Deployed edge functions per project. The files live in
-- $KILERSTACK_DATA_DIR/functions/<ref>/<slug>/. Secrets live in project_env, scope 'functions'.
create table if not exists functions (
  ref         text not null references projects(ref) on delete cascade,
  slug        text not null,
  verify_jwt  boolean not null default true,
  -- counts deploys of this slug
  version     integer not null default 1,
  deployed_at timestamptz not null default now(),
  primary key (ref, slug)
);
