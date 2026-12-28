-- +goose Up
-- +goose StatementBegin
-- Not checked against existing rows, which the old constraint covered.
alter table scrobbles drop constraint scrobbles_source_check;
alter table scrobbles add constraint scrobbles_source_check
  check (source in ('native', 'listenbrainz', 'lastfm', 'import')) not valid;

-- Names a user wants replaced in everything they play. An artist has an empty title.
create table corrections (
  id bigint generated always as identity primary key,
  user_id bigint not null references users on delete cascade,
  kind text not null check (kind in ('artists', 'albums', 'tracks')),
  from_artist text not null,
  from_title text not null,
  to_artist text not null,
  to_title text not null,
  created_at timestamptz not null default now()
);
create unique index corrections_from on corrections (user_id, kind, text_key(from_artist), text_key(from_title));
-- Goes up with every correction, so a play named by older ones is not stored.
alter table users add column corrections_version int not null default 0;

-- Uploaded files, cut into parts that the worker stores one by one and deletes.
create table imports (
  id bigint generated always as identity primary key,
  user_id bigint not null references users on delete cascade,
  created_at timestamptz not null default now(),
  finished_at timestamptz,
  total int not null,
  accepted int not null default 0,
  duplicates int not null default 0,
  ignored int not null
);
create index imports_user on imports (user_id, id desc);
create table import_parts (
  id bigint generated always as identity primary key,
  import_id bigint not null references imports on delete cascade,
  seq int not null,
  entries int not null,
  data bytea not null,
  attempts int not null default 0,
  due_at timestamptz not null default now()
);
create index import_parts_import on import_parts (import_id);
create index import_parts_order on import_parts (seq, id);
-- +goose StatementEnd
