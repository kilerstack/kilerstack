create table if not exists plugin_ui_demo.items (
  id serial primary key,
  title text not null,
  n int not null default 0,
  on_air boolean not null default false,
  created_at timestamptz not null default now()
);
insert into plugin_ui_demo.items (id, title, n, on_air) values
  (1, 'one', 1, true), (2, '<script>alert(1)</script>', 2, false), (3, 'three', 3, false), (4, 'four', 4, true), (5, 'five', 5, false)
on conflict (id) do nothing;
select setval(pg_get_serial_sequence('plugin_ui_demo.items', 'id'), 100);
