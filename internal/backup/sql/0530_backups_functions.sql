-- Edge Functions archive of a backup: the files of <data dir>/functions/<ref>/
-- and the function rows and settings (the project dump does not hold them).
alter table backups add column if not exists functions_path text;
alter table backups add column if not exists functions_size bigint not null default 0;
