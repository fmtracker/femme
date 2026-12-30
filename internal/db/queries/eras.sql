-- name: ErasOf :many
select e.id, e.title, e.note, to_char(e.from_day, 'YYYY-MM-DD')::text as from_day, to_char(e.to_day, 'YYYY-MM-DD')::varchar as to_day, e.color,
  (select '/v1/art/profiles/' || i.key from profile_images i where i.user_id = e.user_id and i.kind = 'era-' || e.id)::varchar as banner,
  (select count(*) from scrobbles s where s.user_id = e.user_id and s.listened_at >= timezone(@tz::text, e.from_day::timestamp)
    and s.listened_at < coalesce(timezone(@tz::text, (e.to_day + 1)::timestamp), 'infinity')) as plays
from eras e where e.user_id = @user_id order by e.from_day desc, e.id desc;

-- name: ErasAlbums :many
-- The three albums played most in each era.
select e.id as era_id, al.id, al.title, ar.id as artist_id, ar.name as artist
from eras e
cross join lateral (select s.album_id, count(*) as plays from scrobbles s where s.user_id = e.user_id and s.album_id is not null
  and s.listened_at >= timezone(@tz::text, e.from_day::timestamp) and s.listened_at < coalesce(timezone(@tz::text, (e.to_day + 1)::timestamp), 'infinity')
  group by 1 order by 2 desc, 1 limit 3) top
join albums al on al.id = top.album_id join artists ar on ar.id = al.artist_id
where e.user_id = @user_id order by e.id, top.plays desc, al.id;

-- name: ErasAdd :one
insert into eras (user_id, title, note, from_day, to_day, color)
select @user_id::bigint, @title::text, sqlc.narg('note')::text, to_date(@from_day::text, 'YYYY-MM-DD'), to_date(sqlc.narg('to_day')::text, 'YYYY-MM-DD'), sqlc.narg('color')::text
where (select count(*) from eras where user_id = @user_id::bigint) < @most::bigint returning id;

-- name: ErasChange :execrows
update eras set title = @title, note = sqlc.narg('note'), from_day = to_date(@from_day::text, 'YYYY-MM-DD'), to_day = to_date(sqlc.narg('to_day')::text, 'YYYY-MM-DD'), color = sqlc.narg('color')
where id = @id and user_id = @user_id;

-- name: ErasDelete :execrows
delete from eras where id = @id and user_id = @user_id;

-- name: ErasClear :execrows
delete from eras where user_id = @user_id;

-- name: ErasOwns :one
select exists(select 1 from eras where id = @id and user_id = @user_id);
