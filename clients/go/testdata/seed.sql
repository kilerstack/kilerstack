create table public.todos (
  id bigint generated always as identity primary key,
  user_id uuid default auth.uid(),
  title text not null,
  done boolean not null default false,
  tags text[] not null default '{}',
  meta jsonb not null default '{}',
  created_at timestamptz not null default now()
);
alter table public.todos enable row level security;
create policy todos_select on public.todos for select to authenticated using (user_id = auth.uid());
create policy todos_insert on public.todos for insert to authenticated with check (user_id = auth.uid());
create policy todos_update on public.todos for update to authenticated using (user_id = auth.uid());
create policy todos_delete on public.todos for delete to authenticated using (user_id = auth.uid());

create table public.items (
  id int primary key,
  name text not null,
  qty int,
  note text
);
alter table public.items enable row level security;
create policy items_read on public.items for select to anon, authenticated using (true);
create policy items_write on public.items for all to service_role using (true) with check (true);
alter publication supabase_realtime add table public.items;

create schema private_data;
create table private_data.secrets (id int primary key, v text);
insert into private_data.secrets values (1, 'one');

create function public.add_numbers(a int, b int) returns int language sql immutable as 'select a + b';
create function public.item_count() returns bigint language sql stable as 'select count(*) from public.items';

grant usage on schema public to anon, authenticated, service_role;
grant all on all tables in schema public to anon, authenticated, service_role;
grant all on all sequences in schema public to anon, authenticated, service_role;
grant execute on all functions in schema public to anon, authenticated, service_role;
notify pgrst, 'reload schema';
