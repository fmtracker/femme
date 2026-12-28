-- name: AdminRole :one
select role from users where id = $1;

-- name: AdminRecord :exec
insert into admin_log (admin, action, target, detail) values (@admin, @action, sqlc.narg('target'), sqlc.narg('detail'));

-- name: AdminOverview :one
-- The worker holds its lock for as long as it runs, see worker.go. An import takes minutes, not days.
select (select count(*) from users)::bigint as users, (select count(*) from users where created_at > now() - interval '7 days')::bigint as new_users,
  (select count(*) from users where suspended_at is not null)::bigint as suspended,
  week.listeners as active_users, (select count(*) from now_playing where expires_at > now())::bigint as listening_now, week.day as plays_day, week.plays as plays_week,
  (select count(*) from tracks where enrich_state = 'pending' and enrich_after <= now())::bigint as lookups_waiting,
  (select count(*) from imports where finished_at is null)::bigint as imports_waiting,
  (select count(*) from imports where finished_at is null and created_at < now() - interval '1 day')::bigint as imports_failed,
  (select count(*) from connections)::bigint as connections, (select count(*) from connections where expired)::bigint as connections_failing,
  pg_database_size(current_database())::bigint as database_bytes,
  exists(select 1 from pg_catalog.pg_locks where locktype = 'advisory' and classid = 0 and objid = 72178 and granted
    and database = (select oid from pg_catalog.pg_database where datname = current_database())) as worker_running
from (select count(*) as plays, count(*) filter (where listened_at > now() - interval '1 day') as day, count(distinct user_id) as listeners
  from scrobbles where listened_at > now() - interval '7 days') week;

-- name: AdminList :many
select u.username, u.display_name, (select '/v1/art/profiles/' || i.key from profile_images i where i.user_id = u.id and i.kind = 'avatar')::varchar as avatar, u.role
from users u where u.role is not null order by u.username_key;

-- name: AdminHoldAll :many
-- Every admin is locked, so two who remove each other cannot leave none.
select id, username, role, (suspended_at is not null)::boolean as suspended, (username_key = lower(@username::text))::boolean as wanted from users
where role is not null or username_key = lower(@username::text) order by id for no key update;

-- name: AdminSetRole :execrows
update users set role = sqlc.narg('role')::text where id = @id and role is distinct from sqlc.narg('role')::text;

-- name: AdminLockSettings :exec
-- In one order, so two of these at once cannot deadlock.
lock table settings in share row exclusive mode;

-- name: AdminStoreSetting :execrows
insert into settings (key, value) values (@key, @value) on conflict (key) do update set value = excluded.value where settings.value <> excluded.value;

-- name: AdminResetSetting :execrows
delete from settings where key = $1;

-- name: AdminLog :many
select id, extract(epoch from at)::bigint as at, admin, action, target, detail from admin_log where id < @before order by id desc limit sqlc.arg(most)::bigint;
