-- Listeners come first, so that one heavy listener cannot own the chart.

-- name: ChartsArtists :many
select a.id, a.name, null::varchar as artist, count(*) as plays, count(distinct s.user_id) as listeners
from scrobbles s join users u on u.id = s.user_id and not u.is_private join tracks t on t.id = s.track_id join artists a on a.id = t.artist_id
where s.listened_at >= now() - make_interval(days => sqlc.arg(days)::int)
group by a.id order by 5 desc, 4 desc, a.name_key, a.id limit sqlc.arg('limit')::bigint offset sqlc.arg('offset')::bigint;

-- name: ChartsAlbums :many
select al.id, al.title as name, a.name::varchar as artist, count(*) as plays, count(distinct s.user_id) as listeners
from scrobbles s join users u on u.id = s.user_id and not u.is_private join tracks t on t.id = s.track_id join albums al on al.id = s.album_id join artists a on a.id = al.artist_id
where s.listened_at >= now() - make_interval(days => sqlc.arg(days)::int)
group by al.id, a.id order by 5 desc, 4 desc, al.title_key, al.id limit sqlc.arg('limit')::bigint offset sqlc.arg('offset')::bigint;

-- name: ChartsTracks :many
select t.id, t.title as name, a.name::varchar as artist, count(*) as plays, count(distinct s.user_id) as listeners
from scrobbles s join users u on u.id = s.user_id and not u.is_private join tracks t on t.id = s.track_id join artists a on a.id = t.artist_id
where s.listened_at >= now() - make_interval(days => sqlc.arg(days)::int)
group by t.id, a.id order by 5 desc, 4 desc, t.title_key, t.id limit sqlc.arg('limit')::bigint offset sqlc.arg('offset')::bigint;
