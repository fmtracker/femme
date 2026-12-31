-- Listeners come first, so that one heavy listener cannot own the chart.
-- Plays are counted before the names are joined, which would be sorted along otherwise. Only the ties at the end of the
-- page need their names, to order them.

-- name: ChartsArtists :many
with counted as (
  select t.artist_id as id, count(*) as plays, count(distinct s.user_id) as listeners
  from scrobbles s join users u on u.id = s.user_id and not u.is_private join tracks t on t.id = s.track_id
  where s.listened_at >= now() - make_interval(days => sqlc.arg(days)::int)
  group by t.artist_id order by 3 desc, 2 desc fetch first (sqlc.arg('limit')::bigint + sqlc.arg('offset')::bigint) rows with ties)
select a.id, a.name, null::varchar as artist, c.plays, c.listeners
from counted c join artists a on a.id = c.id
order by c.listeners desc, c.plays desc, a.name_key, a.id limit sqlc.arg('limit')::bigint offset sqlc.arg('offset')::bigint;

-- name: ChartsAlbums :many
with counted as (
  select s.album_id as id, count(*) as plays, count(distinct s.user_id) as listeners
  from scrobbles s join users u on u.id = s.user_id and not u.is_private
  where s.listened_at >= now() - make_interval(days => sqlc.arg(days)::int) and s.album_id is not null
  group by s.album_id order by 3 desc, 2 desc fetch first (sqlc.arg('limit')::bigint + sqlc.arg('offset')::bigint) rows with ties)
select al.id, al.title as name, a.name::varchar as artist, c.plays, c.listeners
from counted c join albums al on al.id = c.id join artists a on a.id = al.artist_id
order by c.listeners desc, c.plays desc, al.title_key, al.id limit sqlc.arg('limit')::bigint offset sqlc.arg('offset')::bigint;

-- name: ChartsTracks :many
with counted as (
  select s.track_id as id, count(*) as plays, count(distinct s.user_id) as listeners
  from scrobbles s join users u on u.id = s.user_id and not u.is_private
  where s.listened_at >= now() - make_interval(days => sqlc.arg(days)::int)
  group by s.track_id order by 3 desc, 2 desc fetch first (sqlc.arg('limit')::bigint + sqlc.arg('offset')::bigint) rows with ties)
select t.id, t.title as name, a.name::varchar as artist, c.plays, c.listeners
from counted c join tracks t on t.id = c.id join artists a on a.id = t.artist_id
order by c.listeners desc, c.plays desc, t.title_key, t.id limit sqlc.arg('limit')::bigint offset sqlc.arg('offset')::bigint;
