-- supabase_read_only_user runs the SQL of read-only admin tokens (sql_readonly.go):
-- a login with no superuser rights, reads through pg_read_all_data, and every
-- transaction read-only. This runs in every project DB and grants CONNECT on it.
-- New projects get the grant in project.Manager.create.
grant pg_read_all_data to supabase_read_only_user;
alter role supabase_read_only_user set default_transaction_read_only = on;
do $$
begin
  execute format('grant connect on database %I to supabase_read_only_user', current_database());
end
$$;
