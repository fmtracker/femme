-- name: PlaylistsOfUser :many
select p.id, p.title, p.description, p.is_private, u.username, u.display_name,
  (select '/v1/art/profiles/' || i.key from profile_images i where i.user_id = u.id and i.kind = 'avatar')::varchar as avatar,
  (select count(*) from playlist_tracks x where x.playlist_id = p.id) as tracks,
  array(select t.artist_id from playlist_tracks x join tracks t on t.id = x.track_id where x.playlist_id = p.id group by t.artist_id order by min(x.position) limit 4)::bigint[] as artists,
  extract(epoch from p.updated_at)::bigint as updated_at,
  exists(select 1 from playlist_tracks x where x.playlist_id = p.id and x.track_id = sqlc.narg('track')::bigint) as has
from playlists p join users u on u.id = p.owner_id
where (p.owner_id = sqlc.narg('viewer')::bigint or (not u.is_private and (not p.is_private or exists(select 1 from playlist_members m where m.playlist_id = p.id and m.user_id = sqlc.narg('viewer')::bigint))))
  and (p.owner_id = @user_id::bigint or exists(select 1 from playlist_members k where k.playlist_id = p.id and k.user_id = @user_id::bigint))
order by p.updated_at desc, p.id desc;

-- name: PlaylistsMine :many
select p.id, p.title, p.description, p.is_private, u.username, u.display_name,
  (select '/v1/art/profiles/' || i.key from profile_images i where i.user_id = u.id and i.kind = 'avatar')::varchar as avatar,
  (select count(*) from playlist_tracks x where x.playlist_id = p.id) as tracks,
  array(select t.artist_id from playlist_tracks x join tracks t on t.id = x.track_id where x.playlist_id = p.id group by t.artist_id order by min(x.position) limit 4)::bigint[] as artists,
  extract(epoch from p.updated_at)::bigint as updated_at,
  exists(select 1 from playlist_tracks x where x.playlist_id = p.id and x.track_id = sqlc.narg('track')::bigint) as has
from playlists p join users u on u.id = p.owner_id
where (p.owner_id = sqlc.narg('viewer')::bigint or (not u.is_private and (not p.is_private or exists(select 1 from playlist_members m where m.playlist_id = p.id and m.user_id = sqlc.narg('viewer')::bigint))))
  and (p.owner_id = @user_id::bigint or exists(select 1 from playlist_members k where k.playlist_id = p.id and k.user_id = @user_id::bigint))
  and (p.owner_id = @user_id::bigint or not (select me.is_private from users me where me.id = @user_id::bigint))
order by p.updated_at desc, p.id desc;

-- name: PlaylistsCreate :one
insert into playlists (owner_id, title, description, is_private) select @owner_id::bigint, @title::text, nullif(@description::text, ''), @is_private::boolean
where (select count(*) from playlists where owner_id = @owner_id::bigint) < @most::bigint returning id;

-- name: PlaylistsFind :one
select p.id, p.owner_id, p.title, p.description, p.is_private, u.username, u.display_name,
  (select '/v1/art/profiles/' || i.key from profile_images i where i.user_id = u.id and i.kind = 'avatar')::varchar as avatar,
  p.invite, extract(epoch from p.created_at)::bigint as created_at, extract(epoch from p.updated_at)::bigint as updated_at,
  exists(select 1 from playlist_members m where m.playlist_id = p.id and m.user_id = sqlc.narg('viewer')::bigint) as member
from playlists p join users u on u.id = p.owner_id
where p.id = @id and ((p.owner_id = sqlc.narg('viewer')::bigint or (not u.is_private and (not p.is_private or exists(select 1 from playlist_members m where m.playlist_id = p.id and m.user_id = sqlc.narg('viewer')::bigint))))
  or (not u.is_private and p.invite = sqlc.narg('invite')::text));

-- name: PlaylistsMembers :many
select u.username, u.display_name,
  (select '/v1/art/profiles/' || i.key from profile_images i where i.user_id = u.id and i.kind = 'avatar')::varchar as avatar
from playlist_members m join users u on u.id = m.user_id
where m.playlist_id = @playlist_id and (not u.is_private or u.id = sqlc.narg('viewer')::bigint) order by m.joined_at, u.id;

-- name: PlaylistsTracks :many
select t.id, t.title, t.duration_ms, a.id as artist_id, a.name as artist, extract(epoch from x.added_at)::bigint as added_at, u.username, u.display_name,
  (select '/v1/art/profiles/' || i.key from profile_images i where i.user_id = u.id and i.kind = 'avatar')::varchar as avatar
from playlist_tracks x join tracks t on t.id = x.track_id join artists a on a.id = t.artist_id
left join users u on u.id = x.added_by and (not u.is_private or u.id = sqlc.narg('viewer')::bigint)
where x.playlist_id = @playlist_id order by x.position, x.track_id;

-- name: PlaylistsLock :exec
select 1 from playlists where id = $1 for update;

-- name: PlaylistsCallerIsPrivate :one
select is_private from users where id = $1;

-- name: PlaylistsTouch :exec
update playlists set updated_at = now() where id = $1;

-- name: PlaylistsUpdate :exec
update playlists set title = coalesce(sqlc.narg('title')::text, title), is_private = coalesce(sqlc.narg('is_private')::boolean, is_private),
  description = case when sqlc.narg('description')::text is null then description else nullif(sqlc.narg('description')::text, '') end where id = @id;

-- name: PlaylistsDelete :exec
delete from playlists where id = $1;

-- name: PlaylistsTrackState :one
select coalesce(bool_or(track_id = @track_id), false)::boolean as has, count(*) as total from playlist_tracks where playlist_id = @playlist_id;

-- name: PlaylistsAddTrack :exec
insert into playlist_tracks (playlist_id, track_id, added_by, position)
select @playlist_id::bigint, @track_id::bigint, @added_by::bigint, coalesce(max(position), 0) + 1 from playlist_tracks where playlist_id = @playlist_id::bigint;

-- name: PlaylistsHoldTrack :execrows
update playlist_tracks set position = position where playlist_id = @playlist_id and track_id = @track_id;

-- name: PlaylistsMoveTrack :exec
with others as (select track_id, row_number() over (order by position, track_id) as n from playlist_tracks where playlist_id = @playlist_id::bigint and track_id <> @track_id::bigint),
places as (select track_id, case when n < @position::bigint then n else n + 1 end as n from others
  union all select @track_id::bigint, least(@position::bigint, (select count(*) + 1 from others)))
update playlist_tracks x set position = p.n from places p where x.playlist_id = @playlist_id::bigint and x.track_id = p.track_id and x.position <> p.n;

-- name: PlaylistsRemoveTrack :execrows
delete from playlist_tracks where playlist_id = @playlist_id and track_id = @track_id;

-- name: PlaylistsSetInvite :exec
update playlists set invite = sqlc.narg('invite') where id = @id;

-- name: PlaylistsJoinState :one
select is_private, (select count(*) from playlist_members where playlist_id = @playlist_id) as members from users where id = @user_id;

-- name: PlaylistsJoin :exec
insert into playlist_members (playlist_id, user_id) values (@playlist_id, @user_id);

-- name: PlaylistsMember :one
select u.id, u.is_private from playlist_members m join users u on u.id = m.user_id where m.playlist_id = @playlist_id and u.username_key = lower(@username::text);

-- name: PlaylistsRemoveMember :exec
delete from playlist_members where playlist_id = @playlist_id and user_id = @user_id;
