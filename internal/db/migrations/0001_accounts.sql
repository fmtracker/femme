-- +goose Up
-- +goose StatementBegin
create table users (
  id bigint generated always as identity primary key,
  username text not null,
  username_key text not null unique,
  password_hash text not null,
  is_private boolean not null default false,
  taste_dirty boolean not null default false,
  taste_refreshed_at timestamptz,
  created_at timestamptz not null default now()
);

create table tokens (
  id bigint generated always as identity primary key,
  user_id bigint not null references users on delete cascade,
  kind text not null check (kind in ('session', 'api', 'lastfm')),
  name text,
  token_hash bytea not null unique,
  created_at timestamptz not null default now(),
  expires_at timestamptz
);
create index tokens_user on tokens (user_id);

create table rate_limits (
  bucket text primary key,
  window_start timestamptz not null,
  count int not null
);
-- +goose StatementEnd
