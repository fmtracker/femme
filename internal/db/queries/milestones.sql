-- name: MilestonesNext :one
-- The play that comes after another one and so many more, found on the index alone.
select s.id, s.listened_at, t.id as track_id, t.title, ar.id as artist_id, ar.name as artist, al.id as album_id, al.title as album
from (select x.id, x.listened_at, x.track_id, x.album_id from scrobbles x
    where x.user_id = @user_id and (sqlc.narg('after')::timestamptz is null or (x.listened_at, x.id) > (sqlc.narg('after')::timestamptz, @after_id::bigint))
    order by x.listened_at, x.id offset @more::bigint limit 1) s
  join tracks t on t.id = s.track_id join artists ar on ar.id = t.artist_id left join albums al on al.id = s.album_id;
