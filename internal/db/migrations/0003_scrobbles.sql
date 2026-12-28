-- +goose Up
-- +goose StatementBegin
create table scrobbles (
  id bigint generated always as identity primary key,
  user_id bigint not null references users on delete cascade,
  track_id bigint not null references tracks,
  album_id bigint references albums,
  listened_at timestamptz not null,
  duration_ms int,
  played_ms int,
  client text,
  source text not null check (source in ('native', 'listenbrainz', 'lastfm')),
  created_at timestamptz not null default now(),
  unique (user_id, track_id, listened_at)
);
create index scrobbles_user_time on scrobbles (user_id, listened_at desc, id desc);
create index scrobbles_track on scrobbles (track_id);

create table now_playing (
  user_id bigint primary key references users on delete cascade,
  track_id bigint not null references tracks,
  album_id bigint references albums,
  client text,
  started_at timestamptz not null,
  expires_at timestamptz not null
);
-- +goose StatementEnd
