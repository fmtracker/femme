-- name: UsersSearch :many
select users.username, users.display_name,
  (select '/v1/art/profiles/' || i.key from profile_images i where i.user_id = users.id and i.kind = 'avatar')::varchar as avatar,
  extract(epoch from users.created_at)::bigint as created_at
from users
where not is_private and starts_with(username_key, lower(@q::text)) order by length(username_key), username_key limit @most::bigint;

-- name: UsersFindVisible :one
select id, username, is_private, extract(epoch from created_at)::bigint as created_at from users where username_key = lower(@username::text);
