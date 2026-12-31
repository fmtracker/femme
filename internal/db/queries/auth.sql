-- name: AuthLogin :one
select id, username, is_private, extract(epoch from created_at)::bigint as created_at, display_name,
  (select '/v1/art/profiles/' || i.key from profile_images i where i.user_id = users.id and i.kind = 'avatar')::varchar as avatar,
  (select '/v1/art/profiles/' || i.key from profile_images i where i.user_id = users.id and i.kind = 'banner')::varchar as banner,
  (select '/v1/art/profiles/' || i.key from profile_images i where i.user_id = users.id and i.kind = 'background')::varchar as background, background_blur,
  accent, (select i.color from profile_images i where i.user_id = users.id and i.kind = 'banner') as banner_color,
  country, role, widget_hidden, coalesce(widget_color, 'cover') as widget_color, widget_visualizer, widget_background, widget_cover, widget_client,
  password_hash, (case when suspended_at is not null then coalesce(suspended_reason, '') end)::varchar as suspended
from users where username_key = $1;

-- name: AuthForgive :exec
update rate_limits set count = count - 1 where bucket = @address or bucket = @name;

-- name: AuthHitWindow :one
-- A request that waited for the row can be older than the window it lands in.
insert into rate_limits as r (bucket, window_start, count) values (@bucket, now(), 1)
on conflict (bucket) do update set
  window_start = case when r.window_start < now() - make_interval(secs => sqlc.arg(seconds)::int) then now() else r.window_start end,
  count = case when r.window_start < now() - make_interval(secs => sqlc.arg(seconds)::int) then 1 else r.count + 1 end
returning count, least(sqlc.arg(seconds)::int, greatest(1, ceil(sqlc.arg(seconds)::int - extract(epoch from now() - window_start))))::int as reset_in;

-- name: AuthForgetWindows :exec
delete from rate_limits where window_start < now() - interval '1 day';

-- name: AuthCreateToken :one
insert into tokens (user_id, kind, name, token_hash, expires_at)
values (@user_id, @kind, sqlc.narg('name'), @token_hash, case when @kind::text = 'session' then now() + interval '30 days' end)
returning tokens.id, extract(epoch from tokens.created_at)::bigint as created_at;

-- name: AuthHoldUser :exec
select 1 from users where id = $1 for share;

-- name: AuthTokenWorks :execrows
select 1 from tokens where id = $1;

-- name: AuthCreateLoginToken :one
insert into tokens (user_id, kind, token_hash, expires_at)
select u.id, @kind::text, @token_hash, case when @kind::text = 'session' then now() + interval '30 days' end
from (select x.id from users x where x.id = @user_id and x.password_hash = @password_hash and x.suspended_at is null for share) u
returning tokens.id, extract(epoch from tokens.created_at)::bigint as created_at;

-- name: AuthCreateAppToken :exec
insert into tokens (user_id, kind, token_hash, app_id, scope) values (@user_id, 'app', @token_hash, @app_id, @scope);

-- name: AuthAuthenticate :one
select u.id as user_id, t.id as token_id, t.kind, u.username, t.scope from tokens t join users u on u.id = t.user_id
where t.token_hash = $1 and (t.expires_at is null or t.expires_at > now()) and u.suspended_at is null;
