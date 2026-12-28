-- name: ArtPicture :one
select image from item_pictures where kind = @kind and item_id = @item_id;

-- name: ArtAlbum :one
select a.name as artist, al.title, al.mbid::varchar as mbid, al.spotify_images from albums al join artists a on a.id = al.artist_id where al.id = @id;

-- name: ArtArtist :one
select a.name from artists x join artists a on a.id = coalesce(x.redirect_id, x.id) where x.id = @id;

-- name: ArtCover :one
select key, image from covers where key = @key;

-- name: ArtProfileImage :one
select key, image from profile_images where key = @key;

-- name: ArtRemoveCover :exec
delete from covers where user_id = @user_id and track_id = @track_id;
