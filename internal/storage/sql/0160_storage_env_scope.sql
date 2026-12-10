-- project_env gets scope 'storage' (STORAGE_QUOTA_MB, the per-project quota).
alter table project_env drop constraint if exists project_env_scope_check;
alter table project_env add constraint project_env_scope_check
  check (scope in ('auth', 'rest', 'functions', 'storage'));
