-- Listening time of a play, ms, is never guessed when no source knows a duration. Everything that counts or
-- ranks over everyone leaves out private users: next to the list of public listeners, a larger total tells what
-- a private user plays, and when.

-- name: StatsTotals :one
with p as (
  select s.listened_at, s.track_id, s.album_id, t.artist_id, t.release_year, coalesce(s.played_ms, s.duration_ms, t.duration_ms) as ms
  from scrobbles s join tracks t on t.id = s.track_id
  where s.user_id = @user_id
    and s.listened_at >= coalesce(to_timestamp(sqlc.narg('from')::bigint), '-infinity')
    and s.listened_at < coalesce(to_timestamp(sqlc.narg('to')::bigint), 'infinity'))
select count(*) as plays, coalesce(sum(p.ms), 0)::bigint as listening_ms, count(*) filter (where p.ms is null) as unknown_duration_plays from p;

-- name: StatsCounts :one
with p as (
  select s.listened_at, s.track_id, s.album_id, t.artist_id, t.release_year, coalesce(s.played_ms, s.duration_ms, t.duration_ms) as ms
  from scrobbles s join tracks t on t.id = s.track_id
  where s.user_id = @user_id
    and s.listened_at >= coalesce(to_timestamp(sqlc.narg('from')::bigint), '-infinity')
    and s.listened_at < coalesce(to_timestamp(sqlc.narg('to')::bigint), 'infinity'))
select count(*) as plays, coalesce(sum(p.ms), 0)::bigint as listening_ms, count(*) filter (where p.ms is null) as unknown_duration_plays,
  count(distinct p.artist_id) as artists, count(distinct p.album_id) as albums, count(distinct p.track_id) as tracks,
  (select null::bigint where false union all select floor(extract(epoch from min(p.listened_at)))::bigint) as first_at,
  (select null::bigint where false union all select floor(extract(epoch from max(p.listened_at)))::bigint) as last_at
from p;

-- name: StatsStreaks :one
-- Consecutive days share the same date minus row number. A streak is current while it reaches yesterday.
with days as (
  select distinct (s.listened_at at time zone @tz::text)::date as d from scrobbles s
  where s.user_id = @user_id
    and s.listened_at >= coalesce(to_timestamp(sqlc.narg('from')::bigint), '-infinity')
    and s.listened_at < coalesce(to_timestamp(sqlc.narg('to')::bigint), 'infinity')),
runs as (select count(*) as length, max(d) as last from (select d, d - row_number() over (order by d)::int as run from days) numbered group by run)
select coalesce(max(length), 0)::bigint as longest,
  coalesce(max(length) filter (where last >= (now() at time zone @tz::text)::date - 1), 0)::bigint as current
from runs;

-- name: StatsTopArtists :many
with p as (
  select s.listened_at, s.track_id, s.album_id, t.artist_id, t.release_year, coalesce(s.played_ms, s.duration_ms, t.duration_ms) as ms
  from scrobbles s join tracks t on t.id = s.track_id
  where s.user_id = @user_id
    and s.listened_at >= coalesce(to_timestamp(sqlc.narg('from')::bigint), '-infinity')
    and s.listened_at < coalesce(to_timestamp(sqlc.narg('to')::bigint), 'infinity'))
select a.id, a.name, null::varchar as artist,
  count(*) as plays, coalesce(sum(p.ms), 0)::bigint as listening_ms, count(*) filter (where p.ms is null) as unknown_duration_plays
from p join artists a on a.id = p.artist_id
group by a.id order by count(*) desc, a.name_key, a.id limit sqlc.arg('limit')::bigint offset sqlc.arg('offset')::bigint;

-- name: StatsTopAlbums :many
with p as (
  select s.listened_at, s.track_id, s.album_id, t.artist_id, t.release_year, coalesce(s.played_ms, s.duration_ms, t.duration_ms) as ms
  from scrobbles s join tracks t on t.id = s.track_id
  where s.user_id = @user_id
    and s.listened_at >= coalesce(to_timestamp(sqlc.narg('from')::bigint), '-infinity')
    and s.listened_at < coalesce(to_timestamp(sqlc.narg('to')::bigint), 'infinity'))
select al.id, al.title as name, a.name::varchar as artist,
  count(*) as plays, coalesce(sum(p.ms), 0)::bigint as listening_ms, count(*) filter (where p.ms is null) as unknown_duration_plays
from p join albums al on al.id = p.album_id join artists a on a.id = al.artist_id
group by al.id, a.id order by count(*) desc, al.title_key, al.id limit sqlc.arg('limit')::bigint offset sqlc.arg('offset')::bigint;

-- name: StatsTopTracks :many
with p as (
  select s.listened_at, s.track_id, s.album_id, t.artist_id, t.release_year, coalesce(s.played_ms, s.duration_ms, t.duration_ms) as ms
  from scrobbles s join tracks t on t.id = s.track_id
  where s.user_id = @user_id
    and s.listened_at >= coalesce(to_timestamp(sqlc.narg('from')::bigint), '-infinity')
    and s.listened_at < coalesce(to_timestamp(sqlc.narg('to')::bigint), 'infinity')
    and (sqlc.narg('artist')::bigint is null or t.artist_id = sqlc.narg('artist')::bigint))
select t.id, t.title as name, a.name::varchar as artist,
  count(*) as plays, coalesce(sum(p.ms), 0)::bigint as listening_ms, count(*) filter (where p.ms is null) as unknown_duration_plays
from p join tracks t on t.id = p.track_id join artists a on a.id = t.artist_id
group by t.id, a.id order by count(*) desc, t.title_key, t.id limit sqlc.arg('limit')::bigint offset sqlc.arg('offset')::bigint;

-- name: StatsTopGenres :many
-- A play counts once for each genre of its track.
with p as (
  select s.listened_at, s.track_id, s.album_id, t.artist_id, t.release_year, coalesce(s.played_ms, s.duration_ms, t.duration_ms) as ms
  from scrobbles s join tracks t on t.id = s.track_id
  where s.user_id = @user_id
    and s.listened_at >= coalesce(to_timestamp(sqlc.narg('from')::bigint), '-infinity')
    and s.listened_at < coalesce(to_timestamp(sqlc.narg('to')::bigint), 'infinity'))
select g.id, g.name, null::varchar as artist,
  count(*) as plays, coalesce(sum(p.ms), 0)::bigint as listening_ms, count(*) filter (where p.ms is null) as unknown_duration_plays
from p join track_genres tg on tg.track_id = p.track_id join genres g on g.id = tg.genre_id
group by g.id order by count(*) desc, g.name, g.id limit sqlc.arg('limit')::bigint offset sqlc.arg('offset')::bigint;

-- name: StatsTopCountries :many
with p as (
  select s.listened_at, s.track_id, s.album_id, t.artist_id, t.release_year, coalesce(s.played_ms, s.duration_ms, t.duration_ms) as ms
  from scrobbles s join tracks t on t.id = s.track_id
  where s.user_id = @user_id
    and s.listened_at >= coalesce(to_timestamp(sqlc.narg('from')::bigint), '-infinity')
    and s.listened_at < coalesce(to_timestamp(sqlc.narg('to')::bigint), 'infinity'))
select a.country::text as name,
  count(*) as plays, coalesce(sum(p.ms), 0)::bigint as listening_ms, count(*) filter (where p.ms is null) as unknown_duration_plays
from p join artists a on a.id = p.artist_id and a.country is not null
group by a.country order by count(*) desc, a.country limit sqlc.arg('limit')::bigint offset sqlc.arg('offset')::bigint;

-- name: StatsTopYears :many
with p as (
  select s.listened_at, s.track_id, s.album_id, t.artist_id, t.release_year, coalesce(s.played_ms, s.duration_ms, t.duration_ms) as ms
  from scrobbles s join tracks t on t.id = s.track_id
  where s.user_id = @user_id
    and s.listened_at >= coalesce(to_timestamp(sqlc.narg('from')::bigint), '-infinity')
    and s.listened_at < coalesce(to_timestamp(sqlc.narg('to')::bigint), 'infinity'))
select p.release_year::bigint as id, p.release_year::text as name, null::varchar as artist,
  count(*) as plays, coalesce(sum(p.ms), 0)::bigint as listening_ms, count(*) filter (where p.ms is null) as unknown_duration_plays
from p where p.release_year is not null
group by p.release_year order by count(*) desc, p.release_year limit sqlc.arg('limit')::bigint offset sqlc.arg('offset')::bigint;

-- name: StatsActivityDay :many
-- Labels are zero-padded or single digits, so text order is calendar order.
with p as (
  select s.listened_at, s.track_id, s.album_id, t.artist_id, t.release_year, coalesce(s.played_ms, s.duration_ms, t.duration_ms) as ms
  from scrobbles s join tracks t on t.id = s.track_id
  where s.user_id = @user_id
    and s.listened_at >= coalesce(to_timestamp(sqlc.narg('from')::bigint), '-infinity')
    and s.listened_at < coalesce(to_timestamp(sqlc.narg('to')::bigint), 'infinity'))
select to_char(local, 'YYYY-MM-DD') as bucket, count(*) as plays, coalesce(sum(p.ms), 0)::bigint as listening_ms, count(*) filter (where p.ms is null) as unknown_duration_plays
from (select p.ms, p.listened_at at time zone @tz::text as local from p) p group by 1 order by 1;

-- name: StatsActivityWeek :many
with p as (
  select s.listened_at, s.track_id, s.album_id, t.artist_id, t.release_year, coalesce(s.played_ms, s.duration_ms, t.duration_ms) as ms
  from scrobbles s join tracks t on t.id = s.track_id
  where s.user_id = @user_id
    and s.listened_at >= coalesce(to_timestamp(sqlc.narg('from')::bigint), '-infinity')
    and s.listened_at < coalesce(to_timestamp(sqlc.narg('to')::bigint), 'infinity'))
select to_char(date_trunc('week', local), 'YYYY-MM-DD') as bucket, count(*) as plays, coalesce(sum(p.ms), 0)::bigint as listening_ms, count(*) filter (where p.ms is null) as unknown_duration_plays
from (select p.ms, p.listened_at at time zone @tz::text as local from p) p group by 1 order by 1;

-- name: StatsActivityMonth :many
with p as (
  select s.listened_at, s.track_id, s.album_id, t.artist_id, t.release_year, coalesce(s.played_ms, s.duration_ms, t.duration_ms) as ms
  from scrobbles s join tracks t on t.id = s.track_id
  where s.user_id = @user_id
    and s.listened_at >= coalesce(to_timestamp(sqlc.narg('from')::bigint), '-infinity')
    and s.listened_at < coalesce(to_timestamp(sqlc.narg('to')::bigint), 'infinity'))
select to_char(local, 'YYYY-MM') as bucket, count(*) as plays, coalesce(sum(p.ms), 0)::bigint as listening_ms, count(*) filter (where p.ms is null) as unknown_duration_plays
from (select p.ms, p.listened_at at time zone @tz::text as local from p) p group by 1 order by 1;

-- name: StatsActivityHourOfDay :many
with p as (
  select s.listened_at, s.track_id, s.album_id, t.artist_id, t.release_year, coalesce(s.played_ms, s.duration_ms, t.duration_ms) as ms
  from scrobbles s join tracks t on t.id = s.track_id
  where s.user_id = @user_id
    and s.listened_at >= coalesce(to_timestamp(sqlc.narg('from')::bigint), '-infinity')
    and s.listened_at < coalesce(to_timestamp(sqlc.narg('to')::bigint), 'infinity'))
select to_char(local, 'HH24') as bucket, count(*) as plays, coalesce(sum(p.ms), 0)::bigint as listening_ms, count(*) filter (where p.ms is null) as unknown_duration_plays
from (select p.ms, p.listened_at at time zone @tz::text as local from p) p group by 1 order by 1;

-- name: StatsActivityWeekday :many
with p as (
  select s.listened_at, s.track_id, s.album_id, t.artist_id, t.release_year, coalesce(s.played_ms, s.duration_ms, t.duration_ms) as ms
  from scrobbles s join tracks t on t.id = s.track_id
  where s.user_id = @user_id
    and s.listened_at >= coalesce(to_timestamp(sqlc.narg('from')::bigint), '-infinity')
    and s.listened_at < coalesce(to_timestamp(sqlc.narg('to')::bigint), 'infinity'))
select to_char(local, 'ID') as bucket, count(*) as plays, coalesce(sum(p.ms), 0)::bigint as listening_ms, count(*) filter (where p.ms is null) as unknown_duration_plays
from (select p.ms, p.listened_at at time zone @tz::text as local from p) p group by 1 order by 1;
