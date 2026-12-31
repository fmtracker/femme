-- +goose NO TRANSACTION
-- +goose Up
-- The unique index of the plays also holds what the statistics add up, so that they read a history already sorted
-- by track, from this index alone. The new one takes the place of the old one in one step, so there is always one
-- that refuses the same play twice, also when this was cut short and runs again.
drop index concurrently if exists scrobbles_unique_covering;
create unique index concurrently scrobbles_unique_covering on scrobbles (user_id, track_id, listened_at)
  include (album_id, duration_ms, played_ms);
-- The swap takes a moment, but whoever writes waits behind it while it waits for a long transaction. So it gives up
-- after a second and tries again.
-- +goose StatementBegin
do $$ begin
  loop
    begin
      set local lock_timeout = '1s';
      alter table scrobbles drop constraint scrobbles_user_id_track_id_listened_at_key,
        add constraint scrobbles_user_id_track_id_listened_at_key unique using index scrobbles_unique_covering;
      return;
    exception when lock_not_available then
      perform pg_sleep(1);
    end;
  end loop;
end $$;
-- +goose StatementEnd
