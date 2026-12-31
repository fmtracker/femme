-- +goose NO TRANSACTION
-- +goose Up
-- A key without the accents of Latin letters, by which a name is found that was typed without them.
create or replace function plain_key(t text) returns text language sql immutable strict parallel safe as $$
  select regexp_replace(normalize(t, NFD) collate "pg_c_utf8", '[\u0300-\u036f]+', '', 'g')
$$;
-- Built while names keep coming in. What a build that was cut short left behind goes first, so that this can run again.
drop index concurrently if exists artists_plain;
create index concurrently artists_plain on artists (plain_key(name_key));
drop index concurrently if exists albums_plain;
create index concurrently albums_plain on albums (plain_key(title_key));
drop index concurrently if exists tracks_plain;
create index concurrently tracks_plain on tracks (plain_key(title_key));
-- Without this nothing is known of the new keys, and the planner does not use the indexes well.
analyze artists, albums, tracks;
-- The first tracks of a playlist, which stand for it in a list, and the end where the next one goes.
drop index concurrently if exists playlist_tracks_order;
create index concurrently playlist_tracks_order on playlist_tracks (playlist_id, position, track_id);
-- Whom someone follows, latest first. Without it the latest follows of everyone are read until enough are theirs.
drop index concurrently if exists follows_follower;
create index concurrently follows_follower on follows (follower_id, id desc);
-- Up to four artists of a playlist, in the order they come in it. They are found one after the other: joining every
-- track of a long playlist for them is slow.
create or replace function playlist_artists(playlist bigint) returns bigint[] language sql stable strict parallel safe as $$
  with recursive first as (
    (select t.artist_id, x.position, x.track_id, array[t.artist_id] as seen from playlist_tracks x join tracks t on t.id = x.track_id
      where x.playlist_id = playlist order by x.position, x.track_id limit 1)
    union all
    select n.artist_id, n.position, n.track_id, f.seen || n.artist_id from first f cross join lateral (
      select t.artist_id, x.position, x.track_id from playlist_tracks x join tracks t on t.id = x.track_id
      where x.playlist_id = playlist and (x.position, x.track_id) > (f.position, f.track_id) and t.artist_id <> all(f.seen)
      order by x.position, x.track_id limit 1) n
    where cardinality(f.seen) < 4)
  select coalesce((select seen from first order by cardinality(seen) desc limit 1), '{}')
$$;
