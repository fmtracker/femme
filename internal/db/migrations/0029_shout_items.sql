-- +goose Up
-- +goose StatementBegin
-- A shout can carry an album or a track, and then needs no text.
alter table shouts add column album_id bigint references albums on delete set null,
  add column track_id bigint references tracks on delete set null,
  add check (num_nonnulls(album_id, track_id) <= 1);
create index shouts_album on shouts (album_id) where album_id is not null;
create index shouts_track on shouts (track_id) where track_id is not null;
-- +goose StatementEnd
