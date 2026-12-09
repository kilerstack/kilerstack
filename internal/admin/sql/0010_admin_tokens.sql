-- Admin API tokens (CLI and scripts). Only the sha256 of a token is stored.
create table if not exists admin_tokens (
  id           bigint generated always as identity primary key,
  name         text not null,
  token_hash   text not null unique,
  created_at   timestamptz not null default now(),
  last_used_at timestamptz
);
