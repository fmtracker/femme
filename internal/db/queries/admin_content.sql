-- Nothing of someone who chose to be private. Of someone suspended it would show again later.

-- name: AdminContentShouts :many
select s.id, a.username as a_username, a.display_name as a_name,
  (select '/v1/art/profiles/' || i.key from profile_images i where i.user_id = a.id and i.kind = 'avatar')::varchar as a_avatar,
  p.username as p_username, p.display_name as p_name,
  (select '/v1/art/profiles/' || i.key from profile_images i where i.user_id = p.id and i.kind = 'avatar')::varchar as p_avatar,
  s.body, extract(epoch from s.created_at)::bigint as created_at, s.album_id, s.track_id,
  coalesce(t.title, al.title)::varchar as item_title, ar.id as item_artist_id, ar.name as item_artist
from shouts s join users a on a.id = s.author_id join users p on p.id = s.profile_id
  left join tracks t on t.id = s.track_id left join albums al on al.id = s.album_id left join artists ar on ar.id = coalesce(t.artist_id, al.artist_id)
where s.id < @before and not coalesce(a.private_before, a.is_private) and not coalesce(p.private_before, p.is_private)
  and (strpos(lower(s.body), lower(@q::text)) > 0 or (select id from users where username_key = lower(@q::text)) in (s.author_id, s.profile_id))
order by s.id desc limit sqlc.arg(most)::bigint;

-- name: AdminContentDeleteShout :one
delete from shouts s using users a, users p where s.id = @id and a.id = s.author_id and p.id = s.profile_id
  and not coalesce(a.private_before, a.is_private) and not coalesce(p.private_before, p.is_private)
returning (select x.username from users x where x.id = s.author_id)::text as target, s.body as detail;

-- name: AdminContentPlaylists :many
select p.id, p.title, p.description, u.username, u.display_name,
  (select '/v1/art/profiles/' || i.key from profile_images i where i.user_id = u.id and i.kind = 'avatar')::varchar as avatar,
  (select count(*) from playlist_tracks where playlist_id = p.id)::bigint as tracks, extract(epoch from p.created_at)::bigint as created_at
from playlists p join users u on u.id = p.owner_id
where p.id < @before and not p.is_private and not coalesce(u.private_before, u.is_private)
  and (strpos(lower(p.title || ' ' || coalesce(p.description, '')), lower(@q::text)) > 0 or u.username_key = lower(@q::text))
order by p.id desc limit sqlc.arg(most)::bigint;

-- name: AdminContentEditPlaylist :execrows
update playlists p set title = coalesce(sqlc.narg('title')::text, p.title),
  description = case when sqlc.narg('description')::text is null then p.description else nullif(sqlc.narg('description')::text, '') end, updated_at = now()
from users u where p.id = @id and u.id = p.owner_id and not p.is_private and not coalesce(u.private_before, u.is_private);

-- name: AdminContentDeletePlaylist :one
delete from playlists p using users u where p.id = @id and u.id = p.owner_id and not p.is_private and not coalesce(u.private_before, u.is_private)
returning p.id::text as target, (p.title || ' by ' || (select x.username from users x where x.id = p.owner_id))::text as detail;

-- name: AdminContentApps :many
select p.id, p.name, u.username, u.display_name,
  (select '/v1/art/profiles/' || i.key from profile_images i where i.user_id = u.id and i.kind = 'avatar')::varchar as avatar,
  (select count(distinct t.user_id) from tokens t where t.app_id = p.id)::bigint as users, extract(epoch from p.created_at)::bigint as created_at
from apps p join users u on u.id = p.owner_id where p.id < @before and (strpos(lower(p.name), lower(@q::text)) > 0 or u.username_key = lower(@q::text))
order by p.id desc limit sqlc.arg(most)::bigint;

-- name: AdminContentDeleteApp :one
delete from apps p using users u where p.id = @id and u.id = p.owner_id returning p.name as target, ('by ' || (select x.username from users x where x.id = p.owner_id))::text as detail;
