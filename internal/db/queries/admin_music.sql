-- name: AdminMusicTitles :many
select title from title_aliases where kind = $1 and item_id = $2 order by title;

-- name: AdminMusicArtist :one
select a.id, a.name, a.mbid::varchar as mbid, a.country::text::varchar as country, a.enrich_state as state,
  (select count(*) from scrobbles s join tracks t on t.id = s.track_id join users u on u.id = s.user_id and not u.is_private where t.artist_id = a.id)::bigint as plays,
  exists(select 1 from item_pictures where kind = 'artists' and item_id = a.id) as has_picture
from artists a where a.id = $1;

-- name: AdminMusicArtistNames :many
select id, name from artists where redirect_id = @id::bigint order by name_key;

-- name: AdminMusicAlbum :one
select x.id, x.title, a.id as artist_id, a.name as artist, x.mbid::varchar as mbid, x.release_year, x.fixed,
  (select count(*) from scrobbles s join users u on u.id = s.user_id and not u.is_private where s.album_id = x.id)::bigint as plays,
  exists(select 1 from item_pictures where kind = 'albums' and item_id = x.id) as has_picture
from albums x join artists a on a.id = x.artist_id where x.id = $1;

-- name: AdminMusicTrack :one
select x.id, x.title, a.id as artist_id, a.name as artist, x.mbid::varchar as mbid, x.release_year, x.duration_ms, x.enrich_state as state,
  (select count(*) from scrobbles s join users u on u.id = s.user_id and not u.is_private where s.track_id = x.id)::bigint as plays
from tracks x join artists a on a.id = x.artist_id where x.id = $1;

-- name: AdminMusicTrackAlbums :many
select x.id, x.title from (
  select s.album_id, count(*) as plays from scrobbles s join users u on u.id = s.user_id and not u.is_private
  where s.track_id = @track_id and s.album_id is not null group by s.album_id order by plays desc, s.album_id limit 10) p
join albums x on x.id = p.album_id order by p.plays desc, x.id;

-- name: AdminMusicArtistName :one
select name from artists where id = $1;

-- name: AdminMusicAlbumTitle :one
select title from albums where id = $1;

-- name: AdminMusicTrackTitle :one
select title from tracks where id = $1;

-- name: AdminMusicSetArtistPicture :execrows
insert into item_pictures (kind, item_id, image) select 'artists', id, @image::bytea from artists where id = @id
on conflict (kind, item_id) do update set image = excluded.image;

-- name: AdminMusicSetAlbumPicture :execrows
insert into item_pictures (kind, item_id, image) select 'albums', id, @image::bytea from albums where id = @id
on conflict (kind, item_id) do update set image = excluded.image;

-- name: AdminMusicRemovePicture :execrows
delete from item_pictures where kind = $1 and item_id = $2;
