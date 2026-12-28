-- name: ConnectionsPaused :execrows
select 1 from service_pauses where service = @service and client_id = @client_id and ends_at > now();

-- name: ConnectionsForgetPauses :exec
delete from service_pauses where ends_at < now();

-- name: ConnectionsPause :exec
insert into service_pauses (service, client_id, ends_at) values (@service, @client_id, now() + make_interval(secs => sqlc.arg(seconds)::int))
on conflict (service, client_id) do update set ends_at = greatest(service_pauses.ends_at, excluded.ends_at);

-- name: ConnectionsForgetRequests :exec
delete from connection_requests where expires_at < now();

-- name: ConnectionsStart :exec
insert into connection_requests (state_hash, user_id, service, client_id, verifier, expires_at)
values (@state_hash, @user_id, @service, @client_id, @verifier, now() + make_interval(secs => sqlc.arg(seconds)::int));

-- name: ConnectionsTakeRequest :one
delete from connection_requests where state_hash = @state_hash and user_id = @user_id and service = @service and expires_at > now()
returning client_id, verifier;

-- name: ConnectionsStore :exec
insert into connections (user_id, service, account_id, account_name, account_url, client_id, scrobbles, tokens, access_expires_at, read_through)
values (@user_id, @service, @account_id, @account_name, @account_url, @client_id, @scrobbles, @tokens, now() + make_interval(secs => sqlc.narg(expires_in)::int), @read_through)
on conflict (user_id, service) do update set account_id = excluded.account_id, account_name = excluded.account_name, account_url = excluded.account_url,
  shown = connections.shown and connections.account_id = excluded.account_id,
  client_id = excluded.client_id, tokens = excluded.tokens, access_expires_at = excluded.access_expires_at, expired = false,
  next_check_at = now(), read_through = case when connections.account_id = excluded.account_id then connections.read_through else excluded.read_through end;

-- name: ConnectionsDue :one
update connections set next_check_at = now() + interval '5 minutes' where connections.id = (select c.id from connections c
  where c.service = @service and c.scrobbles and not c.expired and c.next_check_at <= now()
    and not exists (select 1 from users u where u.id = c.user_id and u.suspended_at is not null)
    and not exists (select 1 from service_pauses p where p.service = c.service and p.client_id = c.client_id and p.ends_at > now())
  order by c.next_check_at limit 1 for update skip locked)
returning id, user_id, client_id, tokens, coalesce(access_expires_at > now() + interval '1 minute', true)::boolean as fresh, read_through, last_ended;

-- name: ConnectionsRead :exec
update connections set read_through = greatest(read_through, @read_through::bigint), last_ended = greatest(last_ended, sqlc.narg(last_ended)::bigint),
  checked_at = now(), next_check_at = now() + make_interval(secs => sqlc.arg(wait)::int) where id = @id;

-- name: ConnectionsSpotifyImages :exec
update albums set spotify_images = @images::text[] where id = @id and spotify_images is distinct from @images::text[];

-- name: ConnectionsRenew :execrows
update connections set tokens = @new, access_expires_at = now() + make_interval(secs => sqlc.narg(expires_in)::int)
where id = @id and tokens = @old;

-- name: ConnectionsExpire :execrows
update connections set expired = true, tokens = null where id = @id and tokens = @tokens;

-- name: ConnectionsList :many
select service, account_name, account_url, client_id, shown, scrobbles, expired,
  (select null::bigint where false union all select extract(epoch from checked_at)::bigint) as checked_at,
  extract(epoch from created_at)::bigint as created_at
from connections where user_id = @user_id;

-- name: ConnectionsChange :execrows
update connections set shown = coalesce(sqlc.narg(shown)::boolean, shown), scrobbles = coalesce(sqlc.narg(scrobbles)::boolean, scrobbles),
  read_through = case when sqlc.narg(scrobbles)::boolean and not scrobbles then @now::bigint else read_through end
where user_id = @user_id and service = @service;

-- name: ConnectionsDelete :exec
delete from connections where user_id = @user_id and service = @service;
