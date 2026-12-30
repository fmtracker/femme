-- +goose NO TRANSACTION
-- +goose Up
-- Holds what the statistics add up too, so that they read a history from the index alone. It is built while
-- plays keep coming in. What a build that was cut short left behind goes first, so that this can run again.
drop index concurrently if exists scrobbles_user_plays;
create index concurrently scrobbles_user_plays on scrobbles (user_id, listened_at desc, id desc)
  include (track_id, album_id, duration_ms, played_ms);
drop index concurrently if exists scrobbles_user_time;
