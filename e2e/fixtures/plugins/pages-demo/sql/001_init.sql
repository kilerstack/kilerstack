create table items (id bigint primary key, label text not null, n int not null);
insert into items (id, label, n) values
  (1, '<script>alert(1)</script>', 10),
  (2, '"><img src=x onerror=alert(2)>', 20),
  (3, 'javascript:alert(3)', 30),
  (4, 'plain', 1234567);
