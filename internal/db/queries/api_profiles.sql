-- name: ProfilesRemovePicture :exec
delete from profile_images where user_id = @user_id and kind = @kind;

-- name: ProfilesShouts :many
select s.id, u.username, u.display_name,
  (select '/v1/art/profiles/' || i.key from profile_images i where i.user_id = u.id and i.kind = 'avatar')::varchar as avatar,
  s.body, extract(epoch from s.created_at)::bigint as created_at, s.album_id, s.track_id,
  coalesce(t.title, al.title)::varchar as item_title, ar.id as item_artist_id, ar.name as item_artist
from shouts s join users u on u.id = s.author_id
  left join tracks t on t.id = s.track_id left join albums al on al.id = s.album_id left join artists ar on ar.id = coalesce(t.artist_id, al.artist_id)
where s.profile_id = @profile_id and (not u.is_private or u.id = sqlc.narg('viewer')::bigint) and s.id < @before::bigint order by s.id desc limit @most::bigint;

-- name: ProfilesShout :one
with s as (insert into shouts (profile_id, author_id, body, album_id, track_id)
  select @profile_id::bigint, id, @body::text, sqlc.narg('album_id')::bigint, sqlc.narg('track_id')::bigint from users where id = @author_id::bigint and (not is_private or id = @profile_id::bigint) returning *)
select s.id, u.username, u.display_name,
  (select '/v1/art/profiles/' || i.key from profile_images i where i.user_id = u.id and i.kind = 'avatar')::varchar as avatar,
  s.body, extract(epoch from s.created_at)::bigint as created_at, s.album_id, s.track_id,
  coalesce(t.title, al.title)::varchar as item_title, ar.id as item_artist_id, ar.name as item_artist
from s join users u on u.id = s.author_id
  left join tracks t on t.id = s.track_id left join albums al on al.id = s.album_id left join artists ar on ar.id = coalesce(t.artist_id, al.artist_id);

-- name: ProfilesDeleteShout :execrows
delete from shouts where id = @id and (author_id = @user_id or profile_id = @user_id);

-- name: ProfilesMoveShoutAlbums :exec
update shouts s set album_id = m.new from (select unnest(@old::bigint[]) as old, unnest(@new::bigint[]) as new) m where s.album_id = m.old;

-- name: ProfilesMoveShoutTracks :exec
update shouts s set track_id = m.new from (select unnest(@old::bigint[]) as old, unnest(@new::bigint[]) as new) m where s.track_id = m.old;
