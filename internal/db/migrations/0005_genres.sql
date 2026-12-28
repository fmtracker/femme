-- +goose Up
-- +goose StatementBegin
create table genres (
  id bigint generated always as identity primary key,
  name text not null unique,
  mbid uuid unique,
  seeded_at timestamptz -- when artists of this genre were last imported
);
create table artist_genres (
  artist_id bigint not null references artists on delete cascade,
  genre_id bigint not null references genres on delete cascade,
  votes int not null,
  primary key (artist_id, genre_id)
);
create index artist_genres_genre on artist_genres (genre_id);
create table track_genres (
  track_id bigint not null references tracks on delete cascade,
  genre_id bigint not null references genres on delete cascade,
  votes int not null,
  primary key (track_id, genre_id)
);
create index track_genres_genre on track_genres (genre_id);
create table sync_state (
  key text primary key,
  done_at timestamptz not null
);
-- +goose StatementEnd
