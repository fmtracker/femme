-- An artist vector is (artist_id, weight): ln(1 + plays) of the 200 most played artists, scaled to length 1.
-- A genre vector is (genre_id, weight): each play split over its track's genres by their votes, scaled to length 1.
-- Loving something counts as ten more plays of it; a loved album or track stands for its artist.

-- name: TasteSimilarity :one
with plays as (
  select s.user_id, s.track_id, count(*) as n from scrobbles s
  where s.user_id in (@a::bigint, @b::bigint) and s.listened_at > now() - interval '365 days' group by s.user_id, s.track_id),
loved as (
  select l.user_id, l.kind, l.item_id, coalesce(al.artist_id, t.artist_id, l.item_id) as artist_id from loves l
  left join albums al on l.kind = 'albums' and al.id = l.item_id
  left join tracks t on l.kind = 'tracks' and t.id = l.item_id where l.user_id in (@a::bigint, @b::bigint)),
artists as (
  select user_id, artist_id, (w / sqrt(sum(w * w) over (partition by user_id)))::real as weight from (
    select user_id, artist_id, ln(1 + sum(n)::float8) as w, row_number() over (partition by user_id order by sum(n) desc, artist_id) as place from (
      select p.user_id, t.artist_id, p.n from plays p join tracks t on t.id = p.track_id
      union all select user_id, artist_id, 10 from loved
    ) counted group by user_id, artist_id) ranked where place <= 200),
genres as (
  select user_id, genre_id, (w / sqrt(sum(w * w) over (partition by user_id)))::real as weight from (select user_id, genre_id, sum(part) as w from (
      select p.user_id, tg.genre_id, p.n * tg.votes::float8 / sum(tg.votes) over (partition by p.user_id, p.track_id, p.loved) as part from (
        select user_id, track_id, false as loved, n from plays
        union all select user_id, item_id, true, 10 from loved where kind = 'tracks') p
      join track_genres tg on tg.track_id = p.track_id
      -- Albums have no genres of their own, so a loved one counts for its artist's.
      union all select loved.user_id, ag.genre_id, 10 * ag.votes::float8 / (select sum(votes) from artist_genres where artist_id = ag.artist_id)
      from loved join artist_genres ag on ag.artist_id = loved.artist_id where loved.kind <> 'tracks'
    ) parts group by user_id, genre_id) sums),
parts as (select
  coalesce((select sum(m.weight::float8 * o.weight) from artists m join artists o using (artist_id) where m.user_id = @a::bigint and o.user_id = @b::bigint), 0) as artist,
  coalesce((select sum(m.weight::float8 * o.weight) from genres m join genres o using (genre_id) where m.user_id = @a::bigint and o.user_id = @b::bigint), 0) as genre,
  exists(select 1 from genres where user_id = @a::bigint) and exists(select 1 from genres where user_id = @b::bigint) as both_have_genres)
select (select null::float8 where false union all select case
  when (select sum(n) from plays where user_id = @a::bigint) >= @min_plays::int
    and (select sum(n) from plays where user_id = @b::bigint) >= @min_plays::int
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
      select tg.genre_id, p.n * tg.votes::float8 / sum(tg.votes) over (partition by p.track_id, p.loved) as part from (
        select s.track_id, false as loved, count(*) as n from scrobbles s where s.user_id = @user_id::bigint and s.listened_at > now() - interval '365 days' group by s.track_id
        union all select item_id, true, 10 from loves where kind = 'tracks' and user_id = @user_id::bigint) p
      join track_genres tg on tg.track_id = p.track_id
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
-- From the genres, as the planner does not know yet how many the user has: they were stored in this transaction.
mine as materialized (select x.id as genre_id, g.weight from genres x left join user_genre_taste g on g.genre_id = x.id and g.user_id = @user_id::bigint),
by_genre as (
  select ig.artist_id as id, sum(g.weight * ig.votes) / nullif(sqrt(sum(ig.votes::float8 * ig.votes)), 0) as score
  from artist_genres ig join mine g on g.genre_id = ig.genre_id
  where ig.artist_id not in (select id from heard) group by ig.artist_id),
sums as (
  select p.id, sum(n.score / 100 * p.weight) as total from played p join n on n.neighbour_id = p.user_id
  where p.id not in (select id from heard) group by p.id),
by_neighbour as (select id, total / nullif(max(total) over (), 0) as score from sums),
ranked as (
  select coalesce(g.id, b.id) as id,
    case when exists(select 1 from n)
      then (coalesce(g.score, 0) + coalesce(b.score, 0)) / 2
      else coalesce(g.score, 0) end as score
  from by_genre g full join by_neighbour b on b.id = g.id),
top as (select id, score from ranked where score > 0 order by score desc, id limit @kept::int)
insert into recommendations (user_id, kind, item_id, score, genre_ids)
select @user_id::bigint, 'artists', top.id, least(1, top.score)::real, array(
  select ig.genre_id from artist_genres ig join user_genre_taste g on g.genre_id = ig.genre_id and g.user_id = @user_id::bigint
  where ig.artist_id = top.id order by g.weight * ig.votes desc, ig.genre_id limit 3)
from top;

-- name: TasteRecommendTracks :exec
with n as (select neighbour_id, score from user_neighbours where user_id = @user_id::bigint),
heard as (select track_id as id from scrobbles where user_id = @user_id::bigint union select item_id from loves where user_id = @user_id::bigint and kind = 'tracks'),
played as (select n.neighbour_id as user_id, s.track_id as id, ln(1 + count(*))::float8 as weight from n join scrobbles s on s.user_id = n.neighbour_id
  and s.listened_at > now() - interval '365 days' group by n.neighbour_id, s.track_id),
-- From the genres, as the planner does not know yet how many the user has: they were stored in this transaction.
mine as materialized (select x.id as genre_id, g.weight from genres x left join user_genre_taste g on g.genre_id = x.id and g.user_id = @user_id::bigint),
by_genre as (
  select ig.track_id as id, sum(g.weight * ig.votes) / nullif(sqrt(sum(ig.votes::float8 * ig.votes)), 0) as score
  from track_genres ig join mine g on g.genre_id = ig.genre_id
  where ig.track_id not in (select id from heard) group by ig.track_id),
sums as (
  select p.id, sum(n.score / 100 * p.weight) as total from played p join n on n.neighbour_id = p.user_id
  where p.id not in (select id from heard) group by p.id),
by_neighbour as (select id, total / nullif(max(total) over (), 0) as score from sums),
ranked as (
  select coalesce(g.id, b.id) as id,
    case when exists(select 1 from n)
      then (coalesce(g.score, 0) + coalesce(b.score, 0)) / 2
      else coalesce(g.score, 0) end as score
  from by_genre g full join by_neighbour b on b.id = g.id),
top as (select id, score from ranked where score > 0 order by score desc, id limit @kept::int)
insert into recommendations (user_id, kind, item_id, score, genre_ids)
select @user_id::bigint, 'tracks', top.id, least(1, top.score)::real, array(
  select ig.genre_id from track_genres ig join user_genre_taste g on g.genre_id = ig.genre_id and g.user_id = @user_id::bigint
  where ig.track_id = top.id order by g.weight * ig.votes desc, ig.genre_id limit 3)
from top;

-- name: TasteCounted :one
select exists(select 1 from sync_state where key = 'artist_plays' and done_at > now() - interval '10 minutes');

-- name: TasteHoldCounts :exec
-- A user who turns private or leaves meanwhile is taken out of the counts afterwards.
select pg_advisory_xact_lock(72182);

-- name: TasteCountArtists :exec
-- One statement, so that the last scrobble is the last one counted.
with counted as (
  select t.artist_id, sum(p.plays)::bigint as plays from (
    select s.track_id, count(*) as plays from scrobbles s join users u on u.id = s.user_id and not u.is_private group by s.track_id) p
  join tracks t on t.id = p.track_id group by t.artist_id),
stored as (
  insert into artist_plays (artist_id, plays) select a.id, coalesce(c.plays, 0) from artists a left join counted c on c.artist_id = a.id
  on conflict (artist_id) do update set plays = excluded.plays where artist_plays.plays <> excluded.plays)
insert into sync_state (key, done_at, through) select 'artist_plays', now(), coalesce(max(id), 0) from scrobbles
on conflict (key) do update set done_at = excluded.done_at, through = excluded.through;

-- name: TasteRelateGenres :exec
-- The same as DiscoveryRelatedGenres, for every genre.
with lengths as (select genre_id, sqrt(sum(votes::float8 * votes)) as length from artist_genres group by genre_id),
shared as (
  select a.genre_id, b.genre_id as related_id, sum(a.votes::float8 * b.votes) as dot from artist_genres a
  join artist_genres b on b.artist_id = a.artist_id and b.genre_id <> a.genre_id
  group by a.genre_id, b.genre_id having count(*) >= 3),
scored as (
  select s.genre_id, s.related_id, round((s.dot / (m.length * o.length))::numeric, 4)::float8 as score from shared s
  join lengths m on m.genre_id = s.genre_id join lengths o on o.genre_id = s.related_id),
fresh as (
  select genre_id, related_id, score from (select s.*, row_number() over (partition by s.genre_id order by s.score desc, g.name) as place
    from scored s join genres g on g.id = s.related_id) ranked where place <= 10),
gone as (delete from genre_related r where not exists (select 1 from fresh f where f.genre_id = r.genre_id and f.related_id = r.related_id))
insert into genre_related (genre_id, related_id, score) select genre_id, related_id, score from fresh
on conflict (genre_id, related_id) do update set score = excluded.score where genre_related.score <> excluded.score;
