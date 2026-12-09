-- Off-server copy: when the dump (and storage archive) reached the S3 bucket.
alter table backups add column if not exists remote_at timestamptz;
