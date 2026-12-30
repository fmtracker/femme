-- name: MilestonesOf :many
-- Counted on the index alone, so only the plays that are milestones are read. Each is looked up by itself, as the
-- planner expects thousands and would read the plays of everyone.
with p as (select x.id, row_number() over (order by x.listened_at, x.id) as nth from scrobbles x where x.user_id = @user_id)
select p.nth::bigint as plays, s.listened_at, t.id as track_id, t.title, ar.id as artist_id, ar.name as artist, al.id as album_id, al.title as album
from p cross join lateral (select x.listened_at, x.track_id, x.album_id from scrobbles x where x.id = p.id limit 1) s join tracks t on t.id = s.track_id join artists ar on ar.id = t.artist_id left join albums al on al.id = s.album_id
where p.nth = any(@steps::bigint[]) or p.nth % @every::bigint = 0 order by p.nth desc;
