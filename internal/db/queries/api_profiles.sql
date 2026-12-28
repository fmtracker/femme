-- name: ProfilesRemovePicture :exec
delete from profile_images where user_id = @user_id and kind = @kind;

-- name: ProfilesShouts :many
select s.id, u.username, u.display_name,
  (select '/v1/art/profiles/' || i.key from profile_images i where i.user_id = u.id and i.kind = 'avatar')::varchar as avatar,
  s.body, extract(epoch from s.created_at)::bigint as created_at
from shouts s join users u on u.id = s.author_id
where s.profile_id = @profile_id and (not u.is_private or u.id = sqlc.narg('viewer')::bigint) and s.id < @before::bigint order by s.id desc limit @most::bigint;

-- name: ProfilesShout :one
with s as (insert into shouts (profile_id, author_id, body)
  select @profile_id::bigint, id, @body::text from users where id = @author_id::bigint and (not is_private or id = @profile_id::bigint) returning *)
select s.id, u.username, u.display_name,
  (select '/v1/art/profiles/' || i.key from profile_images i where i.user_id = u.id and i.kind = 'avatar')::varchar as avatar,
  s.body, extract(epoch from s.created_at)::bigint as created_at
from s join users u on u.id = s.author_id;

-- name: ProfilesDeleteShout :execrows
delete from shouts where id = @id and (author_id = @user_id or profile_id = @user_id);
