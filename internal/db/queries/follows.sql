-- name: FollowsState :one
select coalesce(bool_or(followed_id = @followed_id), false)::boolean as known, count(*) as total from follows where follower_id = @follower_id;

-- name: FollowsAdd :exec
insert into follows (follower_id, followed_id) values (@follower_id, @followed_id) on conflict do nothing;

-- name: FollowsRemove :exec
delete from follows where follower_id = @follower_id and followed_id = (select id from users where username_key = lower(@username::text));

-- name: FollowsFollowers :many
select f.id, u.username, u.display_name,
  (select '/v1/art/profiles/' || i.key from profile_images i where i.user_id = u.id and i.kind = 'avatar')::varchar as avatar,
  extract(epoch from f.created_at)::bigint as followed_at
from follows f join users u on u.id = f.follower_id
where f.followed_id = @user_id and (not u.is_private or u.id = sqlc.narg('viewer')::bigint) and f.id < @before::bigint order by f.id desc limit @most::bigint;

-- name: FollowsFollowing :many
select f.id, u.username, u.display_name,
  (select '/v1/art/profiles/' || i.key from profile_images i where i.user_id = u.id and i.kind = 'avatar')::varchar as avatar,
  extract(epoch from f.created_at)::bigint as followed_at
from follows f join users u on u.id = f.followed_id
where f.follower_id = @user_id and (not u.is_private or u.id = sqlc.narg('viewer')::bigint) and f.id < @before::bigint order by f.id desc limit @most::bigint;

-- name: FollowsActivity :many
-- The page is cut before the names of what was played are read.
select u.id, u.username, u.display_name,
  (select '/v1/art/profiles/' || i.key from profile_images i where i.user_id = u.id and i.kind = 'avatar')::varchar as avatar,
  a.id as artist_id, a.name as artist, t.id as track_id, t.title, al.id as album_id, al.title as album,
  (select null::bigint where false union all select extract(epoch from u.listened_at)::bigint) as listened_at
from (select u.id, u.username, u.username_key, u.display_name, n.user_id is null as silent, coalesce(n.started_at, s.listened_at) as at, s.track_id, s.album_id, s.listened_at
  from follows f join users u on u.id = f.followed_id and not u.is_private
  left join now_playing n on n.user_id = u.id and n.expires_at > now() and not u.widget_hidden
  left join lateral (select x.track_id, x.album_id, x.listened_at from scrobbles x where x.user_id = u.id order by x.listened_at desc, x.id desc limit 1) s on true
  where f.follower_id = @user_id
  order by silent, at desc nulls last, u.username_key limit @most::bigint) u
left join tracks t on t.id = u.track_id left join artists a on a.id = t.artist_id left join albums al on al.id = u.album_id
order by u.silent, u.at desc nulls last, u.username_key;
