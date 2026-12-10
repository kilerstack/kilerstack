-- The bucket copy is encrypted (KILERSTACK_BACKUP_ENCRYPTION_KEY): its objects end in .enc.
alter table backups add column if not exists remote_encrypted boolean not null default false;
