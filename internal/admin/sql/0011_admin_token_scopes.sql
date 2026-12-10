-- Scopes of an admin token. read_only: only reads (and SQL that runs read-only on
-- the server). projects: the refs the token may reach; null means every project.
alter table admin_tokens add column if not exists read_only boolean not null default false;
alter table admin_tokens add column if not exists projects text[];
