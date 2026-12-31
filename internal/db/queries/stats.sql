-- Listening time of a play, ms, is never guessed when no source knows a duration. Everything that counts or
-- ranks over everyone leaves out private users: next to the list of public listeners, a larger total tells what
-- a private user plays, and when.
-- Where the order in time does not matter, plays are counted per track before anything is joined: a long history
-- has far more plays than tracks. Top lists join names only to what can be on the page: `with ties`, as names then order
-- what was played equally often.

-- name: StatsTotals :one
with p as (
  select s.listened_at, s.track_id, s.album_id, t.artist_id, t.release_year, coalesce(s.played_ms, s.duration_ms, t.duration_ms) as ms
  from scrobbles s join tracks t on t.id = s.track_id
  where s.user_id = @user_id
    and s.listened_at >= coalesce(to_timestamp(sqlc.narg('from')::bigint), '-infinity')
    and s.listened_at < coalesce(to_timestamp(sqlc.narg('to')::bigint), 'infinity'))
select count(*) as plays, coalesce(sum(p.ms), 0)::bigint as listening_ms, count(*) filter (where p.ms is null) as unknown_duration_plays from p;

-- name: StatsCounts :one
with counted as (
  select s.track_id, count(*) as plays,
    coalesce(sum(coalesce(s.played_ms, s.duration_ms)), 0) as ms, count(*) filter (where coalesce(s.played_ms, s.duration_ms) is null) as unknown
  from scrobbles s
  where s.user_id = @user_id
    and s.listened_at >= coalesce(to_timestamp(sqlc.narg('from')::bigint), '-infinity')
    and s.listened_at < coalesce(to_timestamp(sqlc.narg('to')::bigint), 'infinity')
  group by s.track_id)
select coalesce(sum(c.plays), 0)::bigint as plays, coalesce(sum(c.ms + c.unknown * coalesce(t.duration_ms, 0)), 0)::bigint as listening_ms, coalesce(sum(case when t.duration_ms is null then c.unknown else 0 end), 0)::bigint as unknown_duration_plays,
  count(distinct t.artist_id) as artists, (select count(*) from (select distinct s.album_id from scrobbles s where s.user_id = @user_id and s.album_id is not null
    and s.listened_at >= coalesce(to_timestamp(sqlc.narg('from')::bigint), '-infinity')
    and s.listened_at < coalesce(to_timestamp(sqlc.narg('to')::bigint), 'infinity')) x) as albums, count(*) as tracks,
  (select null::bigint where false union all select floor(extract(epoch from (select s.listened_at from scrobbles s where s.user_id = @user_id
    and s.listened_at >= coalesce(to_timestamp(sqlc.narg('from')::bigint), '-infinity')
    and s.listened_at < coalesce(to_timestamp(sqlc.narg('to')::bigint), 'infinity')
    order by s.listened_at limit 1)))::bigint) as first_at,
  (select null::bigint where false union all select floor(extract(epoch from (select s.listened_at from scrobbles s where s.user_id = @user_id
    and s.listened_at >= coalesce(to_timestamp(sqlc.narg('from')::bigint), '-infinity')
    and s.listened_at < coalesce(to_timestamp(sqlc.narg('to')::bigint), 'infinity')
    order by s.listened_at desc limit 1)))::bigint) as last_at
from counted c join tracks t on t.id = c.track_id;

-- name: StatsStreaks :one
-- Goes from each day with plays to the next one, as a long history has far more plays than days. No day is shorter
-- than 21 hours, also when the clocks change.
-- Consecutive days share the same date minus row number. A streak is current while it reaches yesterday.
with recursive days as (
  (select (s.listened_at at time zone @tz::text)::date as d from scrobbles s where s.user_id = @user_id
    and s.listened_at >= coalesce(to_timestamp(sqlc.narg('from')::bigint), '-infinity')
    and s.listened_at < coalesce(to_timestamp(sqlc.narg('to')::bigint), 'infinity')
    order by s.listened_at limit 1)
  union all
  select (select (s.listened_at at time zone @tz::text)::date from scrobbles s where s.user_id = @user_id
    and s.listened_at >= (days.d::timestamp at time zone @tz::text) + interval '21 hours' and (s.listened_at at time zone @tz::text)::date > days.d
    and s.listened_at < coalesce(to_timestamp(sqlc.narg('to')::bigint), 'infinity')
    order by s.listened_at limit 1)
  from days where days.d is not null),
runs as (select count(*) as length, max(d) as last from (select d, d - row_number() over (order by d)::int as run from days where d is not null) numbered group by run)
select coalesce(max(length), 0)::bigint as longest,
  coalesce(max(length) filter (where last >= (now() at time zone @tz::text)::date - 1), 0)::bigint as current
from runs;

-- name: StatsTopArtists :many
with counted as (
  select s.track_id, count(*) as plays,
    coalesce(sum(coalesce(s.played_ms, s.duration_ms)), 0) as ms, count(*) filter (where coalesce(s.played_ms, s.duration_ms) is null) as unknown
  from scrobbles s
  where s.user_id = @user_id
    and s.listened_at >= coalesce(to_timestamp(sqlc.narg('from')::bigint), '-infinity')
    and s.listened_at < coalesce(to_timestamp(sqlc.narg('to')::bigint), 'infinity')
  group by s.track_id),
top as (
  select t.artist_id, sum(c.plays)::bigint as plays, sum(c.ms + c.unknown * coalesce(t.duration_ms, 0))::bigint as ms, sum(case when t.duration_ms is null then c.unknown else 0 end)::bigint as unknown
  from counted c join tracks t on t.id = c.track_id
  group by t.artist_id order by 2 desc fetch first (sqlc.arg('limit')::bigint + sqlc.arg('offset')::bigint) rows with ties)
select a.id, a.name, null::varchar as artist, top.plays, top.ms as listening_ms, top.unknown as unknown_duration_plays
from top join artists a on a.id = top.artist_id
order by top.plays desc, a.name_key, a.id limit sqlc.arg('limit')::bigint offset sqlc.arg('offset')::bigint;

-- name: StatsTopAlbums :many
with counted as (
  select s.track_id, s.album_id, count(*) as plays,
    coalesce(sum(coalesce(s.played_ms, s.duration_ms)), 0) as ms, count(*) filter (where coalesce(s.played_ms, s.duration_ms) is null) as unknown
  from scrobbles s
  where s.user_id = @user_id and s.album_id is not null
    and s.listened_at >= coalesce(to_timestamp(sqlc.narg('from')::bigint), '-infinity')
    and s.listened_at < coalesce(to_timestamp(sqlc.narg('to')::bigint), 'infinity')
  group by s.track_id, s.album_id),
top as (
  select c.album_id, sum(c.plays)::bigint as plays, sum(c.ms + c.unknown * coalesce(t.duration_ms, 0))::bigint as ms, sum(case when t.duration_ms is null then c.unknown else 0 end)::bigint as unknown
  from counted c join tracks t on t.id = c.track_id
  group by c.album_id order by 2 desc fetch first (sqlc.arg('limit')::bigint + sqlc.arg('offset')::bigint) rows with ties)
select al.id, al.title as name, a.name::varchar as artist, top.plays, top.ms as listening_ms, top.unknown as unknown_duration_plays
from top join albums al on al.id = top.album_id join artists a on a.id = al.artist_id
order by top.plays desc, al.title_key, al.id limit sqlc.arg('limit')::bigint offset sqlc.arg('offset')::bigint;

-- name: StatsTopTracks :many
with counted as (
  select s.track_id, count(*) as plays,
    coalesce(sum(coalesce(s.played_ms, s.duration_ms)), 0) as ms, count(*) filter (where coalesce(s.played_ms, s.duration_ms) is null) as unknown
  from scrobbles s
  where s.user_id = @user_id
    and s.listened_at >= coalesce(to_timestamp(sqlc.narg('from')::bigint), '-infinity')
    and s.listened_at < coalesce(to_timestamp(sqlc.narg('to')::bigint), 'infinity')
    and (sqlc.narg('artist')::bigint is null or s.track_id = any(array(select id from tracks where artist_id = sqlc.narg('artist')::bigint)))
  group by s.track_id),
top as (select * from counted order by plays desc fetch first (sqlc.arg('limit')::bigint + sqlc.arg('offset')::bigint) rows with ties)
select t.id, t.title as name, a.name::varchar as artist,
  c.plays, (c.ms + c.unknown * coalesce(t.duration_ms, 0))::bigint as listening_ms, (case when t.duration_ms is null then c.unknown else 0 end)::bigint as unknown_duration_plays
from top c join tracks t on t.id = c.track_id join artists a on a.id = t.artist_id
order by c.plays desc, t.title_key, t.id limit sqlc.arg('limit')::bigint offset sqlc.arg('offset')::bigint;

-- name: StatsTopGenres :many
-- A play counts once for each genre of its track.
with counted as (
  select s.track_id, count(*) as plays,
    coalesce(sum(coalesce(s.played_ms, s.duration_ms)), 0) as ms, count(*) filter (where coalesce(s.played_ms, s.duration_ms) is null) as unknown
  from scrobbles s
  where s.user_id = @user_id
    and s.listened_at >= coalesce(to_timestamp(sqlc.narg('from')::bigint), '-infinity')
    and s.listened_at < coalesce(to_timestamp(sqlc.narg('to')::bigint), 'infinity')
  group by s.track_id),
p as (
  select c.track_id, c.plays, c.ms + c.unknown * coalesce(t.duration_ms, 0) as ms, case when t.duration_ms is null then c.unknown else 0 end as unknown
  from counted c join tracks t on t.id = c.track_id)
select g.id, g.name, null::varchar as artist,
  sum(p.plays)::bigint as plays, sum(p.ms)::bigint as listening_ms, sum(p.unknown)::bigint as unknown_duration_plays
from p join track_genres tg on tg.track_id = p.track_id join genres g on g.id = tg.genre_id
group by g.id order by sum(p.plays) desc, g.name, g.id limit sqlc.arg('limit')::bigint offset sqlc.arg('offset')::bigint;

-- name: StatsTopCountries :many
with counted as (
  select s.track_id, count(*) as plays,
    coalesce(sum(coalesce(s.played_ms, s.duration_ms)), 0) as ms, count(*) filter (where coalesce(s.played_ms, s.duration_ms) is null) as unknown
  from scrobbles s
  where s.user_id = @user_id
    and s.listened_at >= coalesce(to_timestamp(sqlc.narg('from')::bigint), '-infinity')
    and s.listened_at < coalesce(to_timestamp(sqlc.narg('to')::bigint), 'infinity')
  group by s.track_id),
p as (
  select t.artist_id, c.plays, c.ms + c.unknown * coalesce(t.duration_ms, 0) as ms, case when t.duration_ms is null then c.unknown else 0 end as unknown
  from counted c join tracks t on t.id = c.track_id)
select a.country::text as name,
  sum(p.plays)::bigint as plays, sum(p.ms)::bigint as listening_ms, sum(p.unknown)::bigint as unknown_duration_plays
from p join artists a on a.id = p.artist_id and a.country is not null
group by a.country order by sum(p.plays) desc, a.country limit sqlc.arg('limit')::bigint offset sqlc.arg('offset')::bigint;

-- name: StatsTopYears :many
with counted as (
  select s.track_id, count(*) as plays,
    coalesce(sum(coalesce(s.played_ms, s.duration_ms)), 0) as ms, count(*) filter (where coalesce(s.played_ms, s.duration_ms) is null) as unknown
  from scrobbles s
  where s.user_id = @user_id
    and s.listened_at >= coalesce(to_timestamp(sqlc.narg('from')::bigint), '-infinity')
    and s.listened_at < coalesce(to_timestamp(sqlc.narg('to')::bigint), 'infinity')
  group by s.track_id),
p as (
  select t.release_year, c.plays, c.ms + c.unknown * coalesce(t.duration_ms, 0) as ms, case when t.duration_ms is null then c.unknown else 0 end as unknown
  from counted c join tracks t on t.id = c.track_id)
select p.release_year::bigint as id, p.release_year::text as name, null::varchar as artist,
  sum(p.plays)::bigint as plays, sum(p.ms)::bigint as listening_ms, sum(p.unknown)::bigint as unknown_duration_plays
from p where p.release_year is not null
group by p.release_year order by sum(p.plays) desc, p.release_year limit sqlc.arg('limit')::bigint offset sqlc.arg('offset')::bigint;

-- name: StatsActivityDay :many
-- Labels are zero-padded or single digits, so text order is calendar order. They are made after counting, as
-- writing one for every play took longer than the rest.
with p as (
  select (s.listened_at at time zone @tz::text)::date as day, count(*) as plays, sum(coalesce(s.played_ms, s.duration_ms, t.duration_ms)) as ms,
    count(*) filter (where coalesce(s.played_ms, s.duration_ms, t.duration_ms) is null) as unknown
  from scrobbles s join tracks t on t.id = s.track_id
  where s.user_id = @user_id
    and s.listened_at >= coalesce(to_timestamp(sqlc.narg('from')::bigint), '-infinity')
    and s.listened_at < coalesce(to_timestamp(sqlc.narg('to')::bigint), 'infinity')
  group by 1)
select to_char(p.day::timestamp, 'YYYY-MM-DD') as bucket, sum(p.plays)::bigint as plays, coalesce(sum(p.ms), 0)::bigint as listening_ms, sum(p.unknown)::bigint as unknown_duration_plays
from p group by 1 order by 1;

-- name: StatsActivityWeek :many
with p as (
  select (s.listened_at at time zone @tz::text)::date as day, count(*) as plays, sum(coalesce(s.played_ms, s.duration_ms, t.duration_ms)) as ms,
    count(*) filter (where coalesce(s.played_ms, s.duration_ms, t.duration_ms) is null) as unknown
  from scrobbles s join tracks t on t.id = s.track_id
  where s.user_id = @user_id
    and s.listened_at >= coalesce(to_timestamp(sqlc.narg('from')::bigint), '-infinity')
    and s.listened_at < coalesce(to_timestamp(sqlc.narg('to')::bigint), 'infinity')
  group by 1)
select to_char(date_trunc('week', p.day::timestamp), 'YYYY-MM-DD') as bucket, sum(p.plays)::bigint as plays, coalesce(sum(p.ms), 0)::bigint as listening_ms, sum(p.unknown)::bigint as unknown_duration_plays
from p group by 1 order by 1;

-- name: StatsActivityMonth :many
with p as (
  select (s.listened_at at time zone @tz::text)::date as day, count(*) as plays, sum(coalesce(s.played_ms, s.duration_ms, t.duration_ms)) as ms,
    count(*) filter (where coalesce(s.played_ms, s.duration_ms, t.duration_ms) is null) as unknown
  from scrobbles s join tracks t on t.id = s.track_id
  where s.user_id = @user_id
    and s.listened_at >= coalesce(to_timestamp(sqlc.narg('from')::bigint), '-infinity')
    and s.listened_at < coalesce(to_timestamp(sqlc.narg('to')::bigint), 'infinity')
  group by 1)
select to_char(p.day::timestamp, 'YYYY-MM') as bucket, sum(p.plays)::bigint as plays, coalesce(sum(p.ms), 0)::bigint as listening_ms, sum(p.unknown)::bigint as unknown_duration_plays
from p group by 1 order by 1;

-- name: StatsActivityHourOfDay :many
with p as (
  select date_part('hour', s.listened_at at time zone @tz::text) as hour, count(*) as plays, sum(coalesce(s.played_ms, s.duration_ms, t.duration_ms)) as ms,
    count(*) filter (where coalesce(s.played_ms, s.duration_ms, t.duration_ms) is null) as unknown
  from scrobbles s join tracks t on t.id = s.track_id
  where s.user_id = @user_id
    and s.listened_at >= coalesce(to_timestamp(sqlc.narg('from')::bigint), '-infinity')
    and s.listened_at < coalesce(to_timestamp(sqlc.narg('to')::bigint), 'infinity')
  group by 1)
select to_char(p.hour, 'FM00') as bucket, p.plays, coalesce(p.ms, 0)::bigint as listening_ms, p.unknown as unknown_duration_plays
from p order by 1;

-- name: StatsActivityWeekday :many
with p as (
  select (s.listened_at at time zone @tz::text)::date as day, count(*) as plays, sum(coalesce(s.played_ms, s.duration_ms, t.duration_ms)) as ms,
    count(*) filter (where coalesce(s.played_ms, s.duration_ms, t.duration_ms) is null) as unknown
  from scrobbles s join tracks t on t.id = s.track_id
  where s.user_id = @user_id
    and s.listened_at >= coalesce(to_timestamp(sqlc.narg('from')::bigint), '-infinity')
    and s.listened_at < coalesce(to_timestamp(sqlc.narg('to')::bigint), 'infinity')
  group by 1)
select to_char(p.day::timestamp, 'ID') as bucket, sum(p.plays)::bigint as plays, coalesce(sum(p.ms), 0)::bigint as listening_ms, sum(p.unknown)::bigint as unknown_duration_plays
from p group by 1 order by 1;
