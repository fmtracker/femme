-- An artist vector is (artist_id, weight): ln(1 + plays) of the 200 most played artists, scaled to length 1.
-- A genre vector is (genre_id, weight): each play split over its track's genres by their votes, scaled to length 1.
-- Loving something counts as ten more plays of it; a loved album or track stands for its artist.

-- name: TasteSimilarity :one
with aa as (
  select artist_id, (w / sqrt(sum(w * w) over ()))::real as weight from (
    select artist_id, ln(1 + sum(n)::float8) as w from (
      select t.artist_id, count(*) as n from scrobbles s join tracks t on t.id = s.track_id where s.user_id = @a::bigint and s.listened_at > now() - interval '365 days' group by t.artist_id
      union all select artist_id, 10 from (
        select l.kind, coalesce(al.artist_id, t.artist_id, l.item_id) as artist_id from loves l
        left join albums al on l.kind = 'albums' and al.id = l.item_id
        left join tracks t on l.kind = 'tracks' and t.id = l.item_id where l.user_id = @a::bigint) loved
    ) counted group by artist_id order by sum(n) desc, artist_id limit 200) top),
ab as (
  select artist_id, (w / sqrt(sum(w * w) over ()))::real as weight from (
    select artist_id, ln(1 + sum(n)::float8) as w from (
      select t.artist_id, count(*) as n from scrobbles s join tracks t on t.id = s.track_id where s.user_id = @b::bigint and s.listened_at > now() - interval '365 days' group by t.artist_id
      union all select artist_id, 10 from (
        select l.kind, coalesce(al.artist_id, t.artist_id, l.item_id) as artist_id from loves l
        left join albums al on l.kind = 'albums' and al.id = l.item_id
        left join tracks t on l.kind = 'tracks' and t.id = l.item_id where l.user_id = @b::bigint) loved
    ) counted group by artist_id order by sum(n) desc, artist_id limit 200) top),
ga as (
  select genre_id, (w / sqrt(sum(w * w) over ()))::real as weight from (select genre_id, sum(part) as w from (
      select tg.genre_id, p.n * tg.votes::float8 / tg.total as part from (
        select s.track_id, count(*) as n from scrobbles s where s.user_id = @a::bigint and s.listened_at > now() - interval '365 days' group by s.track_id
        union all select item_id, 10 from loves where kind = 'tracks' and user_id = @a::bigint) p
      join (select track_id, genre_id, votes, sum(votes) over (partition by track_id) as total from track_genres) tg
        on tg.track_id = p.track_id
      -- Albums have no genres of their own, so a loved one counts for its artist's.
      union all select ag.genre_id, 10 * ag.votes::float8 / (select sum(votes) from artist_genres where artist_id = ag.artist_id) from (
        select l.kind, coalesce(al.artist_id, t.artist_id, l.item_id) as artist_id from loves l
        left join albums al on l.kind = 'albums' and al.id = l.item_id
        left join tracks t on l.kind = 'tracks' and t.id = l.item_id where l.user_id = @a::bigint) loved
      join artist_genres ag on ag.artist_id = loved.artist_id where loved.kind <> 'tracks'
    ) parts group by genre_id) sums),
gb as (
  select genre_id, (w / sqrt(sum(w * w) over ()))::real as weight from (select genre_id, sum(part) as w from (
      select tg.genre_id, p.n * tg.votes::float8 / tg.total as part from (
        select s.track_id, count(*) as n from scrobbles s where s.user_id = @b::bigint and s.listened_at > now() - interval '365 days' group by s.track_id
        union all select item_id, 10 from loves where kind = 'tracks' and user_id = @b::bigint) p
      join (select track_id, genre_id, votes, sum(votes) over (partition by track_id) as total from track_genres) tg
        on tg.track_id = p.track_id
      -- Albums have no genres of their own, so a loved one counts for its artist's.
      union all select ag.genre_id, 10 * ag.votes::float8 / (select sum(votes) from artist_genres where artist_id = ag.artist_id) from (
        select l.kind, coalesce(al.artist_id, t.artist_id, l.item_id) as artist_id from loves l
        left join albums al on l.kind = 'albums' and al.id = l.item_id
        left join tracks t on l.kind = 'tracks' and t.id = l.item_id where l.user_id = @b::bigint) loved
      join artist_genres ag on ag.artist_id = loved.artist_id where loved.kind <> 'tracks'
    ) parts group by genre_id) sums),
parts as (select
  coalesce((select sum(aa.weight::float8 * ab.weight) from aa join ab using (artist_id)), 0) as artist,
  coalesce((select sum(ga.weight::float8 * gb.weight) from ga join gb using (genre_id)), 0) as genre,
  exists(select 1 from ga) and exists(select 1 from gb) as both_have_genres)
select (select null::float8 where false union all select case
  when (select count(*) from scrobbles s where s.user_id = @a::bigint and s.listened_at > now() - interval '365 days') >= @min_plays::int
    and (select count(*) from scrobbles s where s.user_id = @b::bigint and s.listened_at > now() - interval '365 days') >= @min_plays::int
  then round((100 * least(1, case when both_have_genres then 0.6 * artist + 0.4 * genre else artist end))::numeric, 1)::float8 end) as shared from parts;

-- name: TasteSharePrivacyLock :exec
select pg_advisory_xact_lock_shared(72179);

-- name: TasteBegin :one
update users set taste_dirty = false, taste_refreshed_at = now() where id = @user_id returning is_private;

-- name: TasteDue :one
select id from users
where taste_dirty and (taste_refreshed_at is null or taste_refreshed_at < now() - interval '1 hour')
order by taste_refreshed_at nulls first limit 1;

-- name: TastePostpone :exec
update users set taste_refreshed_at = now() where id = @user_id;

-- name: TasteClearArtists :exec
delete from user_artist_taste where user_id = @user_id;

-- name: TasteStoreArtists :exec
insert into user_artist_taste (user_id, artist_id, weight) select @user_id::bigint, v.artist_id, v.weight from (
  select artist_id, (w / sqrt(sum(w * w) over ()))::real as weight from (
    select artist_id, ln(1 + sum(n)::float8) as w from (
      select t.artist_id, count(*) as n from scrobbles s join tracks t on t.id = s.track_id where s.user_id = @user_id::bigint and s.listened_at > now() - interval '365 days' group by t.artist_id
      union all select artist_id, 10 from (
        select l.kind, coalesce(al.artist_id, t.artist_id, l.item_id) as artist_id from loves l
        left join albums al on l.kind = 'albums' and al.id = l.item_id
        left join tracks t on l.kind = 'tracks' and t.id = l.item_id where l.user_id = @user_id::bigint) loved
    ) counted group by artist_id order by sum(n) desc, artist_id limit 200) top) v;

-- name: TasteClearGenres :exec
delete from user_genre_taste where user_id = @user_id;

-- name: TasteStoreGenres :exec
insert into user_genre_taste (user_id, genre_id, weight) select @user_id::bigint, v.genre_id, v.weight from (
  select genre_id, (w / sqrt(sum(w * w) over ()))::real as weight from (select genre_id, sum(part) as w from (
      select tg.genre_id, p.n * tg.votes::float8 / tg.total as part from (
        select s.track_id, count(*) as n from scrobbles s where s.user_id = @user_id::bigint and s.listened_at > now() - interval '365 days' group by s.track_id
        union all select item_id, 10 from loves where kind = 'tracks' and user_id = @user_id::bigint) p
      join (select track_id, genre_id, votes, sum(votes) over (partition by track_id) as total from track_genres) tg
        on tg.track_id = p.track_id
      -- Albums have no genres of their own, so a loved one counts for its artist's.
      union all select ag.genre_id, 10 * ag.votes::float8 / (select sum(votes) from artist_genres where artist_id = ag.artist_id) from (
        select l.kind, coalesce(al.artist_id, t.artist_id, l.item_id) as artist_id from loves l
        left join albums al on l.kind = 'albums' and al.id = l.item_id
        left join tracks t on l.kind = 'tracks' and t.id = l.item_id where l.user_id = @user_id::bigint) loved
      join artist_genres ag on ag.artist_id = loved.artist_id where loved.kind <> 'tracks'
    ) parts group by genre_id) sums) v;

-- name: TasteClearNeighbours :exec
delete from user_neighbours where user_id = @user_id;

-- name: TasteStoreNeighbours :exec
with by_artist as (
  select o.user_id from user_artist_taste m
  join user_artist_taste o on o.artist_id = m.artist_id and o.user_id <> @user_id::bigint
  join users u on u.id = o.user_id and not u.is_private
  where m.user_id = @user_id::bigint
  group by o.user_id order by sum(m.weight * o.weight) desc, o.user_id limit 200),
top_genres as (
  select genre_id, weight from user_genre_taste where user_id = @user_id::bigint order by weight desc, genre_id limit 5),
by_genre as (
  select o.user_id from top_genres m
  join user_genre_taste o on o.genre_id = m.genre_id and o.user_id <> @user_id::bigint
  join users u on u.id = o.user_id and not u.is_private
  group by o.user_id order by sum(m.weight * o.weight) desc, o.user_id limit 200),
candidates as (select user_id from by_artist union select user_id from by_genre),
parts as (
  select c.user_id,
    coalesce((select sum(m.weight::float8 * o.weight) from user_artist_taste m join user_artist_taste o using (artist_id)
      where m.user_id = @user_id::bigint and o.user_id = c.user_id), 0) as artist,
    coalesce((select sum(m.weight::float8 * o.weight) from user_genre_taste m join user_genre_taste o using (genre_id)
      where m.user_id = @user_id::bigint and o.user_id = c.user_id), 0) as genre,
    exists(select 1 from user_genre_taste where user_id = @user_id::bigint)
      and exists(select 1 from user_genre_taste where user_id = c.user_id) as both_have_genres
  from candidates c
  where (select count(*) from (select 1 from scrobbles s where s.user_id = @user_id::bigint and s.listened_at > now() - interval '365 days' limit @min_plays::int) p) >= @min_plays::int
    and (select count(*) from (select 1 from scrobbles s where s.user_id = c.user_id and s.listened_at > now() - interval '365 days' limit @min_plays::int) p) >= @min_plays::int)
insert into user_neighbours (user_id, neighbour_id, score)
select @user_id::bigint, user_id, round((100 * least(1, case when both_have_genres then 0.6 * artist + 0.4 * genre else artist end))::numeric, 1)::float8
from parts order by 3 desc, user_id limit @kept::int;

-- name: TasteClearRecommendations :exec
delete from recommendations where user_id = @user_id;

-- name: TasteRecommendArtists :exec
-- TasteStoreNeighbours has just left private users out.
with n as (select neighbour_id, score from user_neighbours where user_id = @user_id::bigint),
heard as (select t.artist_id as id from scrobbles s join tracks t on t.id = s.track_id where s.user_id = @user_id::bigint
  union select artist_id from (
        select l.kind, coalesce(al.artist_id, t.artist_id, l.item_id) as artist_id from loves l
        left join albums al on l.kind = 'albums' and al.id = l.item_id
        left join tracks t on l.kind = 'tracks' and t.id = l.item_id where l.user_id = @user_id::bigint) loved),
played as (select n.neighbour_id as user_id, v.artist_id as id, v.weight::float8 as weight from n join user_artist_taste v on v.user_id = n.neighbour_id),
item_genres as (select artist_id as id, genre_id, votes from artist_genres),
matching as (
  select ig.id from item_genres ig join user_genre_taste g on g.genre_id = ig.genre_id and g.user_id = @user_id::bigint
  union select id from played),
norms as (
  select id, sqrt(sum(votes::float8 * votes)) as length from item_genres where id in (select id from matching) group by id),
by_genre as (
  select ig.id, sum(g.weight * ig.votes / norms.length) as score,
    (array_agg(ig.genre_id order by g.weight * ig.votes desc, ig.genre_id))[1:3] as genre_ids
  from item_genres ig
  join norms on norms.id = ig.id
  join user_genre_taste g on g.genre_id = ig.genre_id and g.user_id = @user_id::bigint
  group by ig.id),
sums as (
  select p.id, sum(n.score / 100 * p.weight) as total from played p join n on n.neighbour_id = p.user_id
  where p.id not in (select id from heard) group by p.id),
by_neighbour as (select id, total / nullif(max(total) over (), 0) as score from sums),
ranked as (
  select m.id,
    case when exists(select 1 from n)
      then (coalesce(g.score, 0) + coalesce(b.score, 0)) / 2
      else coalesce(g.score, 0) end as score,
    coalesce(g.genre_ids, '{}') as genre_ids
  from matching m
  left join by_genre g on g.id = m.id
  left join by_neighbour b on b.id = m.id
  where m.id not in (select id from heard))
insert into recommendations (user_id, kind, item_id, score, genre_ids)
select @user_id::bigint, 'artists', id, least(1, score)::real, genre_ids from ranked where score > 0 order by score desc, id limit @kept::int;

-- name: TasteRecommendTracks :exec
with n as (select neighbour_id, score from user_neighbours where user_id = @user_id::bigint),
heard as (select track_id as id from scrobbles where user_id = @user_id::bigint union select item_id from loves where user_id = @user_id::bigint and kind = 'tracks'),
played as (select n.neighbour_id as user_id, s.track_id as id, ln(1 + count(*))::float8 as weight from n join scrobbles s on s.user_id = n.neighbour_id
  and s.listened_at > now() - interval '365 days' group by n.neighbour_id, s.track_id),
item_genres as (select track_id as id, genre_id, votes from track_genres),
matching as (
  select ig.id from item_genres ig join user_genre_taste g on g.genre_id = ig.genre_id and g.user_id = @user_id::bigint
  union select id from played),
norms as (
  select id, sqrt(sum(votes::float8 * votes)) as length from item_genres where id in (select id from matching) group by id),
by_genre as (
  select ig.id, sum(g.weight * ig.votes / norms.length) as score,
    (array_agg(ig.genre_id order by g.weight * ig.votes desc, ig.genre_id))[1:3] as genre_ids
  from item_genres ig
  join norms on norms.id = ig.id
  join user_genre_taste g on g.genre_id = ig.genre_id and g.user_id = @user_id::bigint
  group by ig.id),
sums as (
  select p.id, sum(n.score / 100 * p.weight) as total from played p join n on n.neighbour_id = p.user_id
  where p.id not in (select id from heard) group by p.id),
by_neighbour as (select id, total / nullif(max(total) over (), 0) as score from sums),
ranked as (
  select m.id,
    case when exists(select 1 from n)
      then (coalesce(g.score, 0) + coalesce(b.score, 0)) / 2
      else coalesce(g.score, 0) end as score,
    coalesce(g.genre_ids, '{}') as genre_ids
  from matching m
  left join by_genre g on g.id = m.id
  left join by_neighbour b on b.id = m.id
  where m.id not in (select id from heard))
insert into recommendations (user_id, kind, item_id, score, genre_ids)
select @user_id::bigint, 'tracks', id, least(1, score)::real, genre_ids from ranked where score > 0 order by score desc, id limit @kept::int;
