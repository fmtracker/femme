-- name: UsersSearch :many
select users.username, users.display_name,
  (select '/v1/art/profiles/' || i.key from profile_images i where i.user_id = users.id and i.kind = 'avatar')::varchar as avatar,
  extract(epoch from users.created_at)::bigint as created_at
from users
where not is_private and starts_with(username_key, lower(@q::text)) order by length(username_key), username_key limit @most::bigint;

-- name: UsersFindVisible :one
select id, username, is_private, extract(epoch from created_at)::bigint as created_at from users where username_key = lower(@username::text);

-- name: UsersHides :one
select coalesce(layout @> jsonb_build_array(jsonb_build_object('type', @block::text, 'visibility', 'me')), false)::bool as hides from users where id = @id;

-- name: UsersHasPlays :one
-- The order makes it use the index: for someone with many plays the planner would read the table until it meets one.
select exists(select 1 from (select 1 from scrobbles where user_id = @user_id order by listened_at desc, id desc limit 1) last);
