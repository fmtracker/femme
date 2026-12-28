-- name: OauthAppExists :execrows
select 1 from apps where client_id = @client_id;

-- name: OauthFindApp :one
select a.id, a.name, u.username as owner, a.redirect_uris from apps a join users u on u.id = a.owner_id
where a.client_id = @client_id;

-- name: OauthLockUser :exec
select 1 from users where id = @id for update;

-- name: OauthCreateApp :one
insert into apps (owner_id, name, client_id, redirect_uris)
select @owner_id::bigint, @name::text, @client_id::text, @redirect_uris::text
where (select count(*) from apps x where x.owner_id = @owner_id::bigint) < @most::int
returning apps.id, extract(epoch from apps.created_at)::bigint as created_at;

-- name: OauthApps :many
select id, client_id, name, redirect_uris, extract(epoch from created_at)::bigint as created_at from apps where owner_id = @owner_id order by id;

-- name: OauthDeleteApp :execrows
delete from apps where id = @id and owner_id = @owner_id;

-- name: OauthForgetCodes :exec
delete from oauth_codes where expires_at < now();

-- name: OauthCreateCode :exec
insert into oauth_codes (code_hash, app_id, user_id, redirect_uri, code_challenge, scope, expires_at)
values (@code_hash, @app_id, @user_id, @redirect_uri, @code_challenge, @scope, now() + make_interval(secs => sqlc.arg(seconds)::int));

-- name: OauthForgetDevices :exec
delete from oauth_devices where expires_at < now() - interval '1 hour';

-- name: OauthCreateDevice :exec
insert into oauth_devices (device_code_hash, user_code, app_id, scope, expires_at)
values (@device_code_hash, @user_code, @app_id, @scope, now() + make_interval(secs => sqlc.arg(seconds)::int));

-- name: OauthShowDevice :one
select a.name, u.username as owner, d.scope from oauth_devices d
join apps a on a.id = d.app_id join users u on u.id = a.owner_id
where d.user_code = @user_code and d.user_id is null and not d.denied and d.expires_at > now();

-- name: OauthDecideDevice :execrows
update oauth_devices set user_id = case when @approve::boolean then @user_id::bigint end, denied = not @approve::boolean
where user_code = @user_code and user_id is null and not denied and expires_at > now();

-- name: OauthTakeCode :one
delete from oauth_codes c
where c.code_hash = @code_hash and c.expires_at > now()
returning c.app_id, c.user_id, (select a.client_id from apps a where a.id = c.app_id)::text as client_id, c.redirect_uri, c.code_challenge, c.scope;

-- name: OauthLockDevice :one
select d.app_id, a.client_id, d.scope, d.user_id, d.denied, (d.expires_at <= now())::boolean as expired,
  coalesce(d.polled_at > now() - make_interval(secs => sqlc.arg(seconds)::int), false)::boolean as too_soon
from oauth_devices d join apps a on a.id = d.app_id where d.device_code_hash = @device_code_hash for update of d;

-- name: OauthDevicePolled :exec
update oauth_devices set polled_at = now() where device_code_hash = @device_code_hash;

-- name: OauthDeleteDevice :exec
delete from oauth_devices where device_code_hash = @device_code_hash;

-- name: OauthRevoke :exec
delete from tokens where token_hash = @token_hash and kind = 'app';

-- name: OauthAuthorizations :many
select a.client_id, a.name, u.username as owner, string_agg(t.scope, ' ')::text as scopes, extract(epoch from min(t.created_at))::bigint as created_at
from tokens t join apps a on a.id = t.app_id join users u on u.id = a.owner_id
where t.user_id = @user_id group by a.id, u.username order by a.id;

-- name: OauthRevokeCodes :execrows
delete from oauth_codes where app_id = @app_id and user_id = @user_id;

-- name: OauthRevokeDevices :execrows
delete from oauth_devices where app_id = @app_id and user_id = @user_id::bigint;

-- name: OauthRevokeTokens :execrows
delete from tokens where app_id = @app_id::bigint and user_id = @user_id;
