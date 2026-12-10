-- Schema for the integration tests of the Kotlin client. Applied by scripts/it.sh with `kilerstack db push`.

create table public.todos (
  id bigint generated always as identity primary key,
  title text not null,
  done boolean not null default false,
  owner uuid default auth.uid(),
  tags text[] not null default '{}',
  created_at timestamptz not null default now()
);
alter table public.todos enable row level security;
create policy todos_read on public.todos for select to anon, authenticated using (true);
create policy todos_insert on public.todos for insert to authenticated with check (true);
create policy todos_update on public.todos for update to authenticated using (true) with check (true);
create policy todos_delete on public.todos for delete to authenticated using (true);
grant select on public.todos to anon;
grant all on public.todos to authenticated, service_role;
grant usage, select on all sequences in schema public to authenticated, service_role;

create table public.authors (id int primary key, name text not null);
create table public.books (id int primary key, author_id int not null references public.authors(id), title text not null);
grant select on public.authors, public.books to anon, authenticated;
grant all on public.authors, public.books to service_role;

create table public.notes (id int primary key, body text, owner uuid default auth.uid());
alter table public.notes replica identity full;
alter table public.notes enable row level security;
create policy notes_all on public.notes for all to anon, authenticated using (true) with check (true);
grant all on public.notes to anon, authenticated, service_role;
alter publication supabase_realtime add table public.notes;

create function public.add_numbers(a int, b int) returns int language sql immutable as $$ select a + b $$;
create function public.whoami() returns uuid language sql stable as $$ select auth.uid() $$;
grant execute on function public.add_numbers(int, int), public.whoami() to anon, authenticated, service_role;

-- Signed-in users may use the bucket "kt-user".
create policy kt_user_all on storage.objects for all to authenticated
  using (bucket_id = 'kt-user') with check (bucket_id = 'kt-user');

notify pgrst, 'reload schema';
