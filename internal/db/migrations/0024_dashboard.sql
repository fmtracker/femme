-- +goose Up
-- +goose StatementBegin
alter table users add column role text check (role in ('moderator', 'owner'));
update users set role = 'owner' where is_admin;
alter table users drop column is_admin;
create index users_staff on users (id) where role is not null;

-- A suspended account is hidden like a private one, and its tokens do not work until it is lifted.
alter table users add column suspended_at timestamptz;
alter table users add column suspended_reason text;
alter table users add column private_before boolean;
alter table users add constraint users_suspended_check check ((suspended_at is null) = (private_before is null));
create index users_suspended on users (id) where suspended_at is not null;

-- One link per user, which an admin hands over.
create table password_resets (
  user_id bigint primary key references users on delete cascade,
  token_hash bytea not null unique,
  expires_at timestamptz not null
);

-- Only what differs from the defaults, see settings.zig.
create table settings (
  key text primary key,
  value text not null
);

-- By name, so that it outlives accounts.
create table admin_log (
  id bigint generated always as identity primary key,
  at timestamptz not null default now(),
  admin text not null,
  action text not null,
  target text,
  detail text
);

-- Lookups leave alone what an admin has set. For artists and tracks that is the state 'fixed'.
alter table albums add column fixed boolean not null default false;

-- Titles that lead to an album or track since an admin renamed or merged it.
create table title_aliases (
  kind text not null check (kind in ('albums', 'tracks')),
  artist_id bigint not null references artists,
  title_key text not null,
  title text not null,
  item_id bigint not null,
  primary key (kind, artist_id, title_key)
);
create index title_aliases_item on title_aliases (kind, item_id);

-- Shown in place of what the art sources have.
create table item_pictures (
  kind text not null check (kind in ('artists', 'albums')),
  item_id bigint not null,
  image bytea not null,
  primary key (kind, item_id)
);
-- +goose StatementEnd
