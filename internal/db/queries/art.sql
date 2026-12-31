-- name: ArtPicture :one
select image from item_pictures where kind = @kind and item_id = @item_id;

-- name: ArtAlbum :one
-- other_names are of the artist. Each can cost a search, so they are few.
select a.name as artist, al.title, al.mbid::varchar as mbid, al.spotify_images,
  array(select name from artists where redirect_id = a.id order by id limit 3)::text[] as other_names
from albums al join artists a on a.id = al.artist_id where al.id = @id;

-- name: ArtArtist :one
select a.name, array(select name from artists where redirect_id = a.id order by id limit 3)::text[] as other_names from artists x join artists a on a.id = coalesce(x.redirect_id, x.id) where x.id = @id;

-- name: ArtCover :one
select key, image from covers where key = @key;

-- name: ArtProfileImage :one
select key, image from profile_images where key = @key;

-- name: ArtRemoveCover :exec
delete from covers where user_id = @user_id and track_id = @track_id;

-- name: ArtTrack :one
-- A track has no album of its own: this is the one it was played from most. The subquery compares with @id and
-- not t.id, which tells the planner how often this track was played.
select t.artist_id, (select p.album_id from (
    select s.album_id, s.user_id, count(*) as plays from scrobbles s
    where s.track_id = @id and s.album_id is not null group by s.album_id, s.user_id
  ) p join users u on u.id = p.user_id and not u.is_private
  group by p.album_id order by sum(p.plays) desc, p.album_id limit 1) as album_id
from tracks t where t.id = @id;
