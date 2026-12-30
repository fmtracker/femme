-- name: BadgesClear :exec
delete from badges where user_id = @user_id;

-- name: BadgesStore :exec
-- Days are those of UTC. Early is having played an artist when fewer than 100 others here had, of whom there are at
-- least 100 now. The order plays arrived in decides, as an import can claim any time.
-- shortcut: early reads every play of the 50 top artists of the user, keep a count of listeners when a refresh takes seconds
with p as materialized (
  select s.id, s.listened_at, t.artist_id from scrobbles s join tracks t on t.id = s.track_id where s.user_id = @user_id::bigint),
by_artist as (select artist_id, count(*) as plays, min(id) as first from p group by artist_id),
runs as (
  select count(*) as days from (
    select d - row_number() over (order by d)::int as run from (select distinct (listened_at at time zone 'UTC')::date as d from p) days) numbered
  group by run),
early as (
  select mine.artist_id, mine.plays from (select * from by_artist where plays >= 10 order by plays desc, artist_id limit 50) mine
  cross join lateral (
    select count(*) as listeners, count(*) filter (where o.first < mine.first) as before from (
      select min(s.id) as first from tracks t join scrobbles s on s.track_id = t.id join users u on u.id = s.user_id and not u.is_private
      where t.artist_id = mine.artist_id and s.user_id <> @user_id::bigint group by s.user_id) o) others
  where others.listeners >= 100 and others.before < 100),
top as (select artist_id, plays from by_artist order by plays desc, artist_id limit 1),
reached (kind, amount, artist_id) as (
  select 'streak', max(days), null::bigint from runs
  union all select 'devoted', plays, artist_id from top
  union all select 'plays', count(*), null from p
  union all select 'artists', count(*), null from by_artist
  union all select 'countries', count(distinct a.country), null from by_artist b join artists a on a.id = b.artist_id),
steps (kind, step) as (values
  ('streak', 30), ('streak', 100), ('streak', 365), ('streak', 1000),
  ('devoted', 500), ('devoted', 1000), ('devoted', 5000),
  ('plays', 10000), ('plays', 50000), ('plays', 100000), ('plays', 250000),
  ('artists', 1000), ('artists', 2500), ('artists', 5000), ('artists', 10000),
  ('countries', 25), ('countries', 50), ('countries', 100))
insert into badges (user_id, kind, value, artist_id)
select @user_id::bigint, r.kind, max(s.step), r.artist_id from reached r join steps s on s.kind = r.kind and s.step <= r.amount group by r.kind, r.artist_id
union all
select @user_id::bigint, 'early', count(*), (array_agg(artist_id order by plays desc, artist_id))[1] from early having count(*) > 0;

-- name: BadgesOf :many
-- Developer and beta come from the account, so they need no plays and no refresh. Days are those of UTC.
select b.kind, b.value, b.artist_id, a.name::varchar as artist from badges b left join artists a on a.id = b.artist_id where b.user_id = @user_id
union all
select 'developer', 1, null, null from users u where u.id = @user_id and u.role = 'owner'
union all
select 'beta', 1, null, null from users u where u.id = @user_id and u.created_at >= '2026-12-25 00:00Z' and u.created_at < '2026-12-27 00:00Z';

-- name: BadgesShown :one
select badges from users where id = @user_id;

-- name: BadgesShow :exec
update users set badges = @kinds::text[] where id = @user_id;
