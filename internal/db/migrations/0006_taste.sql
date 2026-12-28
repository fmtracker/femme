-- +goose Up
-- +goose StatementBegin
-- Unit-length taste vectors over the last year of plays, and what is derived from them.
create table user_artist_taste (
  user_id bigint not null references users on delete cascade,
  artist_id bigint not null references artists on delete cascade,
  weight real not null,
  primary key (user_id, artist_id)
);
create index user_artist_taste_artist on user_artist_taste (artist_id);
create table user_genre_taste (
  user_id bigint not null references users on delete cascade,
  genre_id bigint not null references genres on delete cascade,
  weight real not null,
  primary key (user_id, genre_id)
);
create index user_genre_taste_genre on user_genre_taste (genre_id);
create table user_neighbours (
  user_id bigint not null references users on delete cascade,
  neighbour_id bigint not null references users on delete cascade,
  score real not null, -- shared taste, 0 to 100
  primary key (user_id, neighbour_id)
);
create table recommendations (
  user_id bigint not null references users on delete cascade,
  kind text not null check (kind in ('artists', 'tracks')),
  item_id bigint not null,
  score real not null,
  genre_ids bigint[] not null, -- why: the genres shared with the user
  primary key (user_id, kind, item_id)
);
-- +goose StatementEnd
