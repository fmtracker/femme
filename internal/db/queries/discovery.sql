-- name: DiscoveryIsPrivate :one
select is_private from users where id = @user_id;

-- name: DiscoveryNeighbours :many
-- Privacy is filtered here too, so turning private takes effect before any refresh.
select u.username, u.display_name, (select '/v1/art/profiles/' || i.key from profile_images i where i.user_id = u.id and i.kind = 'avatar')::varchar as avatar,
  round(n.score::numeric, 1)::float8 as shared_taste,
  array(select a.name from user_artist_taste m join user_artist_taste o using (artist_id) join artists a on a.id = m.artist_id
    where m.user_id = n.user_id and o.user_id = n.neighbour_id order by m.weight * o.weight desc, a.name_key limit 5)::text[] as shared_artists,
  array(select g.name from user_genre_taste m join user_genre_taste o using (genre_id) join genres g on g.id = m.genre_id
    where m.user_id = n.user_id and o.user_id = n.neighbour_id order by m.weight * o.weight desc, g.name limit 5)::text[] as shared_genres
from user_neighbours n
join users u on u.id = n.neighbour_id and not u.is_private
join users me on me.id = n.user_id and not me.is_private
where n.user_id = @user_id
order by n.score desc, u.username_key;

-- name: DiscoveryShared :many
-- What both play a lot comes first, so the fewer plays of the two count.
with mine as (select t.artist_id, sum(p.plays) as plays from (select s.track_id, count(*) as plays from scrobbles s where s.user_id = @user_id group by 1) p join tracks t on t.id = p.track_id group by 1),
theirs as (select t.artist_id, sum(p.plays) as plays from (select s.track_id, count(*) as plays from scrobbles s where s.user_id = @other_id group by 1) p join tracks t on t.id = p.track_id group by 1)
select a.id, a.name, count(*) over () as total
from mine join theirs using (artist_id) join artists a on a.id = mine.artist_id
order by least(mine.plays, theirs.plays) desc, mine.plays + theirs.plays desc, a.name_key limit 6;

-- name: DiscoverySuggestion :one
-- What the other plays most of all that the user never played or loved.
with theirs as (select s.track_id, count(*) as plays from scrobbles s where s.user_id = @other_id group by 1)
select t.id, t.title, a.id as artist_id, a.name as artist, theirs.plays
from theirs join tracks t on t.id = theirs.track_id join artists a on a.id = t.artist_id
where not exists (select 1 from scrobbles s where s.user_id = @user_id and s.track_id = t.id)
  and not exists (select 1 from loves l where l.user_id = @user_id and l.kind = 'tracks' and l.item_id = t.id)
order by theirs.plays desc, t.id limit 1;

-- name: DiscoveryIsReady :one
select exists(select 1 from user_genre_taste where user_id = @user_id);

-- name: DiscoveryArtists :many
-- Heard and loved items are filtered again here: what changed since the last refresh counts.
select a.id, a.name, null::varchar as artist, round(r.score::numeric, 4)::float8 as score,
  array(select g.name from unnest(r.genre_ids) with ordinality w(id, n) join genres g on g.id = w.id order by w.n)::text[] as because_genres
from recommendations r join artists a on a.id = r.item_id where r.user_id = @user_id and r.kind = 'artists'
  and not exists (select 1 from scrobbles s join tracks t on t.id = s.track_id where s.user_id = @user_id and t.artist_id = a.id)
  and not exists (select 1 from loves l where l.user_id = @user_id and l.kind = 'artists' and l.item_id = a.id)
  and not exists (select 1 from albums al join loves l on l.item_id = al.id where al.artist_id = a.id and l.user_id = @user_id and l.kind = 'albums')
  and not exists (select 1 from tracks t join loves l on l.item_id = t.id where t.artist_id = a.id and l.user_id = @user_id and l.kind = 'tracks')
order by r.score desc, a.id limit sqlc.arg('limit')::bigint;

-- name: DiscoveryTracks :many
select t.id, t.title as name, a.name::varchar as artist, round(r.score::numeric, 4)::float8 as score,
  array(select g.name from unnest(r.genre_ids) with ordinality w(id, n) join genres g on g.id = w.id order by w.n)::text[] as because_genres
from recommendations r join tracks t on t.id = r.item_id join artists a on a.id = t.artist_id where r.user_id = @user_id and r.kind = 'tracks'
  and not exists (select 1 from scrobbles s where s.user_id = @user_id and s.track_id = t.id)
  and not exists (select 1 from loves l where l.user_id = @user_id and l.kind = 'tracks' and l.item_id = t.id)
order by r.score desc, t.id limit sqlc.arg('limit')::bigint;

-- name: DiscoveryGenres :many
select id, name from genres where position(lower(@q::text) in lower(name)) > 0 or @q::text = ''
order by lower(name) = lower(@q::text) desc, starts_with(lower(name), lower(@q::text)) desc, name limit sqlc.arg('limit')::bigint offset sqlc.arg('offset')::bigint;

-- name: DiscoveryGenre :one
select id, name from genres where id = @id;

-- name: DiscoveryGenreArtists :many
-- The stored counts reach up to one scrobble and later plays are added here. Without stored counts that is all of them.
with recent as (
  select (select t.artist_id from tracks t where t.id = p.track_id) as artist_id, sum(p.plays) as plays from (
    select s.track_id, count(*) as plays from scrobbles s join users u on u.id = s.user_id and not u.is_private
    where s.id > coalesce((select through from sync_state where key = 'artist_plays'), 0) group by s.track_id) p group by 1),
top as (
  select ag.artist_id, ag.votes, (coalesce(p.plays, 0) + coalesce(r.plays, 0))::bigint as plays from artist_genres ag
  left join artist_plays p on p.artist_id = ag.artist_id left join recent r on r.artist_id = ag.artist_id
  where ag.genre_id = @id order by 3 desc, 2 desc fetch first 20 rows with ties)
select a.id, a.name, top.plays from top join artists a on a.id = top.artist_id
order by top.plays desc, top.votes desc, a.name_key limit 20;

-- name: DiscoveryRelatedGenres :many
-- Cosine between the genres' vote vectors over artists, for those with at least 3 artists in common.
with mine as (select artist_id, votes from artist_genres where genre_id = @id::bigint),
shared as (
  select b.genre_id, sum(m.votes::float8 * b.votes) as dot from mine m
  join artist_genres b on b.artist_id = m.artist_id and b.genre_id <> @id::bigint
  group by b.genre_id having count(*) >= 3)
select g.id, g.name, round((s.dot / (n.length * (select sqrt(sum(votes::float8 * votes)) from mine)))::numeric, 4)::float8 as score
from shared s join genres g on g.id = s.genre_id
cross join lateral (select sqrt(sum(votes::float8 * votes)) as length from artist_genres where genre_id = s.genre_id) n
order by 3 desc, g.name limit 10;

-- name: DiscoveryStoredGenres :many
select g.id, g.name, r.score from genre_related r join genres g on g.id = r.related_id where r.genre_id = @id order by r.score desc, g.name;
