-- +goose Up
-- +goose StatementBegin
create table follows (
  id bigint generated always as identity primary key,
  follower_id bigint not null references users on delete cascade,
  followed_id bigint not null references users on delete cascade,
  created_at timestamptz not null default now(),
  unique (follower_id, followed_id),
  check (follower_id <> followed_id)
);
create index follows_followed on follows (followed_id, id desc);

create table playlists (
  id bigint generated always as identity primary key,
  owner_id bigint not null references users on delete cascade,
  title text not null,
  description text,
  is_private boolean not null default false,
  -- Whoever has it can join. Null while nobody can.
  invite text,
  created_at timestamptz not null default now(),
  updated_at timestamptz not null default now()
);
create index playlists_owner on playlists (owner_id);

-- Who may change a playlist besides its owner.
create table playlist_members (
  playlist_id bigint not null references playlists on delete cascade,
  user_id bigint not null references users on delete cascade,
  joined_at timestamptz not null default now(),
  primary key (playlist_id, user_id)
);
create index playlist_members_user on playlist_members (user_id);

create table playlist_tracks (
  playlist_id bigint not null references playlists on delete cascade,
  track_id bigint not null references tracks,
  added_by bigint references users on delete set null,
  added_at timestamptz not null default now(),
  -- Only the order counts; removed tracks leave gaps.
  position bigint not null,
  primary key (playlist_id, track_id)
);
create index playlist_tracks_track on playlist_tracks (track_id);
create index playlist_tracks_user on playlist_tracks (added_by);
-- +goose StatementEnd
