-- name: ApiScrobblesHistory :many
-- The page is cut before the joins, or the planner reads everyone's loves for it. It ends at one place, which is where
-- PostgreSQL begins to read: of two it reads from the first and skips to the other.
select s.id, s.listened_at, a.id as artist_id, a.name as artist, t.id as track_id, t.title, al.id as album_id, al.title as album, s.client, s.source,
  exists(select 1 from loves l where l.user_id = s.user_id and l.kind = 'tracks' and l.item_id = s.track_id) as loved,
  (select '/v1/art/covers/' || c.key from covers c where c.user_id = s.user_id and c.track_id = s.track_id)::varchar as cover
from (select * from scrobbles s where s.user_id = @user_id
 and s.listened_at >= coalesce(to_timestamp(sqlc.narg('since')::bigint), '-infinity')
 and (s.listened_at, s.id) < (least(sqlc.narg('before')::timestamptz, to_timestamp(sqlc.narg('until')::bigint), 'infinity'),
  case when sqlc.narg('before')::timestamptz < coalesce(to_timestamp(sqlc.narg('until')::bigint), 'infinity') then sqlc.narg('before_id')::bigint else 0 end)
 order by s.listened_at desc, s.id desc limit @most::bigint) s
join tracks t on t.id = s.track_id
join artists a on a.id = t.artist_id
left join albums al on al.id = s.album_id
order by s.listened_at desc, s.id desc;
