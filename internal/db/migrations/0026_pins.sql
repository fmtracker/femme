-- +goose Up
-- +goose StatementBegin
-- What someone puts on their profile: albums in an order from 1, and one track, which has the position 0.
create table pins (
  user_id bigint not null references users on delete cascade,
  position smallint not null,
  album_id bigint references albums on delete cascade,
  track_id bigint references tracks on delete cascade,
  note text,
  primary key (user_id, position),
  check (num_nonnulls(album_id, track_id) = 1),
  check ((position = 0) = (track_id is not null))
);
create index pins_album on pins (album_id);
create index pins_track on pins (track_id);
-- +goose StatementEnd
