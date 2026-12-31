-- name: APIStatsZones :many
select name::text from pg_catalog.pg_timezone_names;

-- name: APIStatsLook :one
select display_name, (select '/v1/art/profiles/' || i.key from profile_images i where i.user_id = users.id and i.kind = 'avatar')::varchar as avatar,
  (select '/v1/art/profiles/' || i.key from profile_images i where i.user_id = users.id and i.kind = 'banner')::varchar as banner,
  (select '/v1/art/profiles/' || i.key from profile_images i where i.user_id = users.id and i.kind = 'background')::varchar as background, background_blur,
  about, (case accent when 'banner' then (select i.color from profile_images i where i.user_id = users.id and i.kind = 'banner') when 'cover' then null when 'week' then null else accent end)::varchar as accent_color,
  (case when accent in ('cover', 'week') then accent end)::varchar as accent_from,
  country, coalesce(widget_color, 'cover') as widget_color, widget_visualizer, widget_background, widget_cover, widget_client, layout,
  theme, (select o.username from users o where o.id = users.theme_by and not o.is_private)::varchar as theme_by,
  (select null::bigint where false union all (select floor(extract(epoch from s.listened_at))::bigint from scrobbles s where s.user_id = users.id order by s.listened_at limit 1)) as first_play_at
from users where users.id = @user_id;

-- name: APIStatsConnections :many
select service, account_name, account_url from connections where user_id = @user_id and shown order by id;

-- name: APIStatsCircle :one
select (select count(*) from follows f join users u on u.id = f.follower_id and not u.is_private where f.followed_id = @user_id) as followers,
  (select count(*) from follows f join users u on u.id = f.followed_id and not u.is_private where f.follower_id = @user_id) as following,
  exists(select 1 from follows where follower_id = sqlc.narg('viewer')::bigint and followed_id = @user_id) as follows,
  exists(select 1 from follows where follower_id = @user_id and followed_id = sqlc.narg('viewer')::bigint) as followed_by;
