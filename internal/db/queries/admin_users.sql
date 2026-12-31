-- name: AdminUsersList :many
select u.id, u.username, u.display_name, (select '/v1/art/profiles/' || i.key from profile_images i where i.user_id = u.id and i.kind = 'avatar')::varchar as avatar,
  u.role, coalesce(u.private_before, u.is_private)::boolean as is_private,
  (select null::bigint where false union all select extract(epoch from u.suspended_at)::bigint) as suspended_at, extract(epoch from u.created_at)::bigint as created_at
from users u where u.id < @before and (starts_with(u.username_key, lower(@q::text)) or strpos(lower(u.display_name), lower(@q::text)) > 0)
  and (@filter::text = 'all' or (@filter::text = 'suspended' and u.suspended_at is not null) or (@filter::text = 'staff' and u.role is not null))
order by u.id desc limit sqlc.arg(most)::bigint;

-- name: AdminUsersShow :one
select u.id, u.username, u.display_name, (select '/v1/art/profiles/' || i.key from profile_images i where i.user_id = u.id and i.kind = 'avatar')::varchar as avatar,
  (select '/v1/art/profiles/' || i.key from profile_images i where i.user_id = u.id and i.kind = 'banner')::varchar as banner,
  (select '/v1/art/profiles/' || i.key from profile_images i where i.user_id = u.id and i.kind = 'background')::varchar as background, u.about, u.accent, u.country, u.role,
  coalesce(u.private_before, u.is_private)::boolean as is_private,
  (select null::bigint where false union all select extract(epoch from u.suspended_at)::bigint) as suspended_at, u.suspended_reason,
  extract(epoch from u.created_at)::bigint as created_at,
  (select null::bigint where false union all select extract(epoch from max(s.listened_at))::bigint from scrobbles s where s.user_id = u.id) as last_play_at,
  (select count(*) from scrobbles s where s.user_id = u.id)::bigint as plays, (select count(*) from shouts where author_id = u.id)::bigint as shouts,
  (select count(*) from playlists where owner_id = u.id)::bigint as playlists, (select count(*) from follows where followed_id = u.id)::bigint as followers,
  (select count(*) from follows where follower_id = u.id)::bigint as following,
  (select count(*) from tokens t where t.user_id = u.id and t.kind in ('api', 'lastfm'))::bigint as players,
  (select count(*) from tokens t where t.user_id = u.id and t.kind = 'session' and t.expires_at > now())::bigint as sessions,
  (select count(distinct t.app_id) from tokens t where t.user_id = u.id and t.kind = 'app')::bigint as apps,
  (select count(*) from connections c where c.user_id = u.id)::bigint as connections
from users u where u.username_key = lower(@username::text);

-- name: AdminUsersFind :one
select id, username, role, (suspended_at is not null)::boolean as is_suspended, private_before, is_private from users where username_key = lower(@username::text);

-- name: AdminUsersFindByID :one
select id, username, role, (suspended_at is not null)::boolean as is_suspended, private_before, is_private from users where id = $1;

-- name: AdminUsersRemovePicture :execrows
delete from profile_images where user_id = $1 and kind = $2;

-- name: AdminUsersStillAdmin :execrows
select 1 from users where id = @id and role = @role::text and suspended_at is null;

-- name: AdminUsersSuspend :exec
update users set suspended_at = coalesce(suspended_at, now()), private_before = coalesce(private_before, @is_private::boolean), suspended_reason = nullif(@reason::text, '') where id = @id;

-- name: AdminUsersStopPlaying :exec
delete from now_playing where user_id = $1;

-- name: AdminUsersUnsuspend :exec
update users set suspended_at = null, private_before = null, suspended_reason = null where id = $1;

-- name: AdminUsersHold :exec
select 1 from users where id = $1 for no key update;

-- name: AdminUsersMakeReset :one
insert into password_resets (user_id, token_hash, expires_at) values (@user_id, @token_hash, now() + interval '24 hours')
on conflict (user_id) do update set token_hash = excluded.token_hash, expires_at = excluded.expires_at
returning extract(epoch from expires_at)::bigint as expires_at;

-- name: AdminUsersDelete :execrows
delete from users where id = $1 and role is null;
