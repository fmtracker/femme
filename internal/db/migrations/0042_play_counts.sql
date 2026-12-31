-- +goose NO TRANSACTION
-- +goose Up
-- They hold the user too, so that who played an item is counted from the index alone. They are built while plays
-- keep coming in. What a build that was cut short left behind goes first, so that this can run again.
drop index concurrently if exists scrobbles_track_user;
create index concurrently scrobbles_track_user on scrobbles (track_id, user_id);
drop index concurrently if exists scrobbles_track;
drop index concurrently if exists scrobbles_album_track;
create index concurrently scrobbles_album_track on scrobbles (album_id, track_id, user_id);
drop index concurrently if exists scrobbles_album;

-- Plays by public users, up to the scrobble that sync_state names. The worker recounts them. Neither table refers to
-- the catalog: a recount would then wait for whoever joins artists.
create table if not exists artist_plays (
  artist_id bigint primary key,
  plays bigint not null
);
create table if not exists genre_related (
  genre_id bigint,
  related_id bigint,
  score float8 not null,
  primary key (genre_id, related_id)
);
alter table sync_state add column if not exists through bigint;

-- A user who turns private or leaves is not counted from that moment on, without waiting for the worker. Only plays
-- that they deleted or renamed since the last count stay in it until the next.
-- +goose StatementBegin
create or replace function move_artist_plays() returns trigger language plpgsql as $$
begin
  -- The worker holds it while it counts.
  perform pg_advisory_xact_lock(72182);
  update artist_plays p set plays = greatest(0, p.plays + case when old.is_private then c.plays else -c.plays end)
  from (select t.artist_id, count(*) as plays from scrobbles s join tracks t on t.id = s.track_id
    where s.user_id = old.id and s.id <= (select through from sync_state where key = 'artist_plays') group by t.artist_id) c
  where p.artist_id = c.artist_id;
  return old;
end
$$;
-- +goose StatementEnd
-- As in 0041: whoever writes to users waits behind this while it waits for a long transaction.
-- +goose StatementBegin
do $$ begin
  loop
    begin
      set local lock_timeout = '1s';
      create or replace trigger users_privacy_changed after update of is_private on users for each row when (old.is_private <> new.is_private) execute function move_artist_plays();
      create or replace trigger users_deleted before delete on users for each row when (not old.is_private) execute function move_artist_plays();
      return;
    exception when lock_not_available then
      perform pg_sleep(1);
    end;
  end loop;
end $$;
-- +goose StatementEnd

-- The first count, so that no genre page has to add up every play until the worker comes to it. It only reads the plays.
-- +goose StatementBegin
do $$
begin
  perform pg_advisory_xact_lock(72182);
  with counted as (
    select t.artist_id, sum(p.plays)::bigint as plays from (
      select s.track_id, count(*) as plays from scrobbles s join users u on u.id = s.user_id and not u.is_private group by s.track_id) p
    join tracks t on t.id = p.track_id group by t.artist_id),
  stored as (
    insert into artist_plays (artist_id, plays) select a.id, coalesce(c.plays, 0) from artists a left join counted c on c.artist_id = a.id
    on conflict (artist_id) do update set plays = excluded.plays where artist_plays.plays <> excluded.plays)
  insert into sync_state (key, done_at, through) select 'artist_plays', now(), max(id) from scrobbles having max(id) is not null
  on conflict (key) do update set done_at = excluded.done_at, through = excluded.through;
end
$$;
-- +goose StatementEnd
