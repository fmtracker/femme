-- name: AccountsRegister :one
insert into users (username, username_key, password_hash) values (@username, @username_key, @password_hash)
on conflict (username_key) do nothing
returning id, username, is_private, extract(epoch from created_at)::bigint as created_at, display_name,
  (select '/v1/art/profiles/' || i.key from profile_images i where i.user_id = users.id and i.kind = 'avatar')::varchar as avatar,
  (select '/v1/art/profiles/' || i.key from profile_images i where i.user_id = users.id and i.kind = 'banner')::varchar as banner,
  (select '/v1/art/profiles/' || i.key from profile_images i where i.user_id = users.id and i.kind = 'background')::varchar as background, background_blur,
  accent, (select i.color from profile_images i where i.user_id = users.id and i.kind = 'banner') as banner_color,
  country, role, widget_hidden, coalesce(widget_color, 'cover') as widget_color, widget_visualizer, widget_background, widget_cover, widget_client,
  password_hash, (case when suspended_at is not null then coalesce(suspended_reason, '') end)::varchar as suspended;

-- name: AccountsLogout :exec
delete from tokens where id = $1;

-- name: AccountsGet :one
select id, username, is_private, extract(epoch from created_at)::bigint as created_at, display_name,
  (select '/v1/art/profiles/' || i.key from profile_images i where i.user_id = users.id and i.kind = 'avatar')::varchar as avatar,
  (select '/v1/art/profiles/' || i.key from profile_images i where i.user_id = users.id and i.kind = 'banner')::varchar as banner,
  (select '/v1/art/profiles/' || i.key from profile_images i where i.user_id = users.id and i.kind = 'background')::varchar as background, background_blur,
  accent, (select i.color from profile_images i where i.user_id = users.id and i.kind = 'banner') as banner_color,
  country, role, widget_hidden, coalesce(widget_color, 'cover') as widget_color, widget_visualizer, widget_background, widget_cover, widget_client,
  password_hash, (case when suspended_at is not null then coalesce(suspended_reason, '') end)::varchar as suspended
from users where id = $1;

-- name: AccountsSetBannerColor :exec
update profile_images set color = @color::text where user_id = @user_id and kind = 'banner';

-- name: AccountsSetBackgroundBlur :exec
update users set background_blur = @blur where id = @id;

-- name: AccountsSetWidget :exec
update users set widget_color = nullif(coalesce(sqlc.narg('color')::text, widget_color, 'cover'), 'cover'),
  widget_visualizer = coalesce(sqlc.narg('visualizer')::text, widget_visualizer),
  widget_background = coalesce(sqlc.narg('background')::text, widget_background), widget_cover = coalesce(sqlc.narg('cover')::boolean, widget_cover),
  widget_client = coalesce(sqlc.narg('client')::boolean, widget_client),
  widget_hidden = coalesce(sqlc.narg('hidden')::boolean, widget_hidden) where id = @id;

-- name: AccountsWriteProfile :exec
update users set display_name = case when sqlc.narg('display_name')::text is null then display_name else nullif(sqlc.narg('display_name')::text, '') end,
  about = case when sqlc.narg('about')::text is null then about else nullif(sqlc.narg('about')::text, '') end,
  accent = case when sqlc.narg('accent')::text is null then accent else nullif(sqlc.narg('accent')::text, '') end,
  country = case when sqlc.narg('country')::text is null then country else nullif(sqlc.narg('country')::text, '') end where id = @id;

-- name: AccountsRename :execrows
update users set username = @username::text, username_key = @username_key::text where id = @id and username <> @username::text;

-- name: AccountsSetPrivacyBefore :execrows
update users set private_before = @is_private::boolean where id = @id and suspended_at is not null;

-- name: AccountsLockPrivacy :exec
select pg_advisory_xact_lock(72179);

-- name: AccountsHoldForPrivacy :exec
with held as (select id from users where id in (select @user_id::bigint union select user_id from user_neighbours where neighbour_id = @user_id::bigint) order by id for no key update)
select id from held;

-- name: AccountsSetPrivacy :exec
update users set is_private = @is_private where id = @id;

-- name: AccountsWithdraw :exec
with affected as (delete from user_neighbours where neighbour_id = $1 returning user_id),
stale as (delete from recommendations r using affected a where r.user_id = a.user_id)
update users set taste_dirty = true, taste_refreshed_at = null where id in (select user_id from affected);

-- name: AccountsEndCodes :exec
delete from oauth_codes where user_id = $1;

-- name: AccountsEndDevices :exec
delete from oauth_devices where user_id = $1;

-- name: AccountsEndRequests :exec
delete from lastfm_requests where user_id = $1;

-- name: AccountsEndResets :exec
delete from password_resets where user_id = $1;

-- name: AccountsEndTokens :exec
delete from tokens where user_id = @user_id and id <> @keep;

-- name: AccountsResetWorks :execrows
select 1 from password_resets where token_hash = $1 and expires_at > now();

-- name: AccountsReset :one
update users u set password_hash = @password_hash from password_resets r where r.token_hash = @token_hash and r.expires_at > now() and u.id = r.user_id returning u.id;

-- name: AccountsUseReset :execrows
delete from password_resets where token_hash = $1;

-- name: AccountsChangePassword :execrows
update users set password_hash = @new_hash::text where id = @id and password_hash = @old_hash::text;

-- name: AccountsHoldAdmins :many
select id, (role = 'owner' and suspended_at is null)::boolean as active from users where role is not null order by id for no key update;

-- name: AccountsDelete :exec
delete from users where id = $1;

-- name: AccountsTokens :many
select id, kind, name, extract(epoch from created_at)::bigint as created_at from tokens where user_id = $1 and kind in ('api', 'lastfm') order by id;

-- name: AccountsDeleteToken :execrows
delete from tokens where id = @id and user_id = @user_id and kind in ('api', 'lastfm');

-- name: AccountsSetTheme :exec
update users set theme = sqlc.narg('theme')::jsonb, theme_by = case when theme is not distinct from sqlc.narg('theme')::jsonb then theme_by end where id = @id;

-- name: AccountsCopyTheme :execrows
-- The accent comes along. One from a banner comes as its colour now, as the banner stays behind.
update users u set theme = o.theme, theme_by = nullif(coalesce(o.theme_by, o.id), u.id),
  accent = case o.accent when 'banner' then (select i.color from profile_images i where i.user_id = o.id and i.kind = 'banner') else o.accent end
from users o where o.id = @other_id and u.id = @id and o.id <> u.id and o.theme is not null;

-- name: AccountsSetLayout :exec
update users set layout = sqlc.narg('layout')::jsonb where id = @id;
