-- +goose Up
-- +goose StatementBegin
-- Shown in place of the username, which stays unique and names the profile in addresses.
alter table users add column display_name text;
-- Markdown as its writer typed it. Whoever shows it makes it safe.
alter table users add column about text;

create table profile_images (
  user_id bigint not null references users on delete cascade,
  kind text not null check (kind in ('avatar', 'banner')),
  -- Names the image in its address: random, so a private user's pictures cannot be guessed.
  key text not null unique,
  image bytea not null,
  primary key (user_id, kind)
);
-- Images are compressed already.
alter table profile_images alter column image set storage external;

create table shouts (
  id bigint generated always as identity primary key,
  profile_id bigint not null references users on delete cascade,
  author_id bigint not null references users on delete cascade,
  body text not null,
  created_at timestamptz not null default now()
);
create index shouts_profile on shouts (profile_id, id desc);
create index shouts_author on shouts (author_id, id);
-- +goose StatementEnd
