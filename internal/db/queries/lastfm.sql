-- name: LastfmForgetRequests :exec
delete from lastfm_requests where expires_at < now() - interval '1 day';

-- name: LastfmStartRequest :exec
insert into lastfm_requests (token_hash, api_key, expires_at) values (@token_hash, @api_key, now() + interval '60 minutes');

-- name: LastfmTakeRequest :one
-- The foreign key says that the user exists.
delete from lastfm_requests r
where r.token_hash = @token_hash and r.user_id is not null and r.expires_at > now()
returning r.user_id::bigint as id, (select u.username from users u where u.id = r.user_id)::text as username, r.api_key;

-- name: LastfmRequestExpired :one
select (expires_at <= now())::boolean as expired from lastfm_requests where token_hash = @token_hash;

-- name: LastfmAuthorize :exec
insert into lastfm_requests (token_hash, api_key, user_id, expires_at) values (@token_hash, @api_key, @user_id::bigint, now() + interval '2 minutes');

-- name: LastfmApprove :execrows
update lastfm_requests set user_id = @user_id::bigint where token_hash = @token_hash and user_id is null and expires_at > now();
