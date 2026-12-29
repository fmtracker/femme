-- name: PinsAlbums :many
select x.id, x.title, a.id as artist_id, a.name as artist, p.note
from pins p join albums x on x.id = p.album_id join artists a on a.id = x.artist_id
where p.user_id = @user_id order by p.position;

-- name: PinsTrack :one
select x.id, x.title, a.id as artist_id, a.name as artist, p.note,
  (select count(*) from scrobbles s where s.user_id = p.user_id and s.track_id = x.id) as plays,
  -- sqlc takes the null for what it is only like this.
  (select null::bigint where false union all select floor(extract(epoch from min(s.listened_at)))::bigint from scrobbles s where s.user_id = p.user_id and s.track_id = x.id) as first_at
from pins p join tracks x on x.id = p.track_id join artists a on a.id = x.artist_id
where p.user_id = @user_id;

-- name: PinsHoldTrack :execrows
-- A merge waits until the pin is there, and takes it along.
select 1 from tracks where id = @id for key share;

-- name: PinsHoldAlbums :execrows
-- A merge waits until the pins are there, and takes them along.
select 1 from albums where id = any(@ids::bigint[]) order by id for key share;

-- name: PinsClear :execrows
delete from pins where user_id = @user_id;

-- name: PinsAdd :exec
insert into pins (user_id, position, album_id, track_id, note) values (@user_id, @position, sqlc.narg('album_id'), sqlc.narg('track_id'), nullif(@note::text, ''));

-- name: PinsDropTwice :exec
-- An album that is there under several names keeps the first place. For one user, or for everyone.
delete from pins p using (select x.user_id, x.position, row_number() over (partition by x.user_id, coalesce(m.new, x.album_id) order by x.position) as n
  from pins x left join (select unnest(@old::bigint[]) as old, unnest(@new::bigint[]) as new) m on m.old = x.album_id
  where x.album_id = any(@old::bigint[] || @new::bigint[]) and (sqlc.narg('user_id')::bigint is null or x.user_id = sqlc.narg('user_id')::bigint)) twice
where p.user_id = twice.user_id and p.position = twice.position and twice.n > 1;

-- name: PinsMoveAlbums :exec
update pins p set album_id = m.new from (select unnest(@old::bigint[]) as old, unnest(@new::bigint[]) as new) m
where p.album_id = m.old and (sqlc.narg('user_id')::bigint is null or p.user_id = sqlc.narg('user_id')::bigint);

-- name: PinsMoveTracks :exec
update pins p set track_id = m.new from (select unnest(@old::bigint[]) as old, unnest(@new::bigint[]) as new) m
where p.track_id = m.old and (sqlc.narg('user_id')::bigint is null or p.user_id = sqlc.narg('user_id')::bigint);
