-- Text that is only spaces has an empty key, which every name contains.
-- The names that are the text or begin with it are looked for apart only when there are more than 500 others.
-- Plays are counted only for the groups of names that the page has some of. With `is not true` PostgreSQL reads the
-- private users once instead of looking up the user of every play.

-- name: SearchArtists :many
with part as materialized (select coalesce(redirect_id, id) as id from artists where text_key(@text::text) <> '' and name_key like contains_key(@text::text) limit 500),
found as (
  select id from part union
  (select coalesce(redirect_id, id) as id from artists where (select count(*) from part) = 500 and name_key = text_key(@text::text) limit 500) union
  (select coalesce(redirect_id, id) as id from artists where (select count(*) from part) = 500 and name_key like substr(contains_key(@text::text), 2) limit 500)),
named as (
  select x.id, x.name, x.mbid, x.name_key, starts_with(x.name_key, text_key(@text::text)) as begins,
    (x.name_key = text_key(@text::text) or exists(select 1 from artists where redirect_id = x.id and name_key = text_key(@text::text))) as same
  from found join artists x using (id)),
placed as (select *, count(*) over () as total, count(*) over (order by same desc, begins desc) as last, count(*) over (partition by same, begins) as size from named)
select x.id, x.name, x.mbid::varchar as mbid, x.id as artist_id, x.name as artist, x.total
from placed x
order by x.same desc, x.begins desc,
  case when x.last > sqlc.arg('offset')::bigint and x.last - x.size < sqlc.arg('offset')::bigint + sqlc.arg('limit')::bigint then
    (select count(*) from (select 1 from scrobbles s join tracks t on t.id = s.track_id where t.artist_id = x.id and (s.user_id in (select id from users where is_private)) is not true limit 100) p) end desc,
  length(x.name_key), x.name_key, x.id
limit sqlc.arg('limit')::bigint offset sqlc.arg('offset')::bigint;

-- name: SearchAlbums :many
with part as materialized (
  select id, artist_id, title, title_key, mbid from albums where text_key(@text::text) <> '' and title_key like contains_key(@text::text)
    and (sqlc.narg('artist')::text is null or artist_id in (select coalesce(redirect_id, id) from artists where name_key like contains_key(sqlc.narg('artist')::text))) limit 500),
found as (
  select * from part union
  (select id, artist_id, title, title_key, mbid from albums where (select count(*) from part) = 500 and plain_key(title_key) = plain_key(text_key(@text::text)) and title_key = text_key(@text::text)
    and (sqlc.narg('artist')::text is null or artist_id in (select coalesce(redirect_id, id) from artists where name_key like contains_key(sqlc.narg('artist')::text))) limit 500) union
  (select id, artist_id, title, title_key, mbid from albums where (select count(*) from part) = 500 and title_key like substr(contains_key(@text::text), 2)
    and (sqlc.narg('artist')::text is null or artist_id in (select coalesce(redirect_id, id) from artists where name_key like contains_key(sqlc.narg('artist')::text))) limit 500)),
named as (
  select x.id, x.title, x.mbid, x.title_key, a.id as artist_id, a.name as artist, starts_with(x.title_key, text_key(@text::text)) as begins, x.title_key = text_key(@text::text) as same
  from found x join artists a on a.id = x.artist_id and a.redirect_id is null),
placed as (select *, count(*) over () as total, count(*) over (order by same desc, begins desc) as last, count(*) over (partition by same, begins) as size from named)
select x.id, x.title as name, x.mbid::varchar as mbid, x.artist_id, x.artist, x.total
from placed x
order by x.same desc, x.begins desc,
  case when x.last > sqlc.arg('offset')::bigint and x.last - x.size < sqlc.arg('offset')::bigint + sqlc.arg('limit')::bigint then
    (select count(*) from (select 1 from scrobbles s where s.album_id = x.id and (s.user_id in (select id from users where is_private)) is not true limit 100) p) end desc,
  length(x.title_key), x.title_key, x.id
limit sqlc.arg('limit')::bigint offset sqlc.arg('offset')::bigint;

-- name: SearchTracks :many
with part as materialized (
  select id, artist_id, title, title_key, mbid from tracks where text_key(@text::text) <> '' and title_key like contains_key(@text::text)
    and (sqlc.narg('artist')::text is null or artist_id in (select coalesce(redirect_id, id) from artists where name_key like contains_key(sqlc.narg('artist')::text))) limit 500),
found as (
  select * from part union
  (select id, artist_id, title, title_key, mbid from tracks where (select count(*) from part) = 500 and plain_key(title_key) = plain_key(text_key(@text::text)) and title_key = text_key(@text::text)
    and (sqlc.narg('artist')::text is null or artist_id in (select coalesce(redirect_id, id) from artists where name_key like contains_key(sqlc.narg('artist')::text))) limit 500) union
  (select id, artist_id, title, title_key, mbid from tracks where (select count(*) from part) = 500 and title_key like substr(contains_key(@text::text), 2)
    and (sqlc.narg('artist')::text is null or artist_id in (select coalesce(redirect_id, id) from artists where name_key like contains_key(sqlc.narg('artist')::text))) limit 500)),
named as (
  select x.id, x.title, x.mbid, x.title_key, a.id as artist_id, a.name as artist, starts_with(x.title_key, text_key(@text::text)) as begins, x.title_key = text_key(@text::text) as same
  from found x join artists a on a.id = x.artist_id and a.redirect_id is null),
placed as (select *, count(*) over () as total, count(*) over (order by same desc, begins desc) as last, count(*) over (partition by same, begins) as size from named)
select x.id, x.title as name, x.mbid::varchar as mbid, x.artist_id, x.artist, x.total
from placed x
order by x.same desc, x.begins desc,
  case when x.last > sqlc.arg('offset')::bigint and x.last - x.size < sqlc.arg('offset')::bigint + sqlc.arg('limit')::bigint then
    (select count(*) from (select 1 from scrobbles s where s.track_id = x.id and (s.user_id in (select id from users where is_private)) is not true limit 100) p) end desc,
  length(x.title_key), x.title_key, x.id
limit sqlc.arg('limit')::bigint offset sqlc.arg('offset')::bigint;

-- Which of these an artist has in the name.
-- name: ArtistParts :many
select part::text from unnest(@parts::text[]) part where exists(select 1 from artists where name_key like contains_key(part));

-- Names that differ from the text only in accents.
-- name: PlainArtists :many
select coalesce(redirect_id, id)::bigint as id, similarity(name_key, text_key(@text::text)) as score from artists where plain_key(name_key) = plain_key(text_key(@text::text))
order by score desc, id limit 100;

-- name: PlainAlbums :many
select x.id, similarity(x.title_key, text_key(@text::text)) as score from albums x join artists a on a.id = x.artist_id and a.redirect_id is null
where plain_key(x.title_key) = plain_key(text_key(@text::text)) order by score desc, x.id limit 100;

-- name: PlainTracks :many
select x.id, similarity(x.title_key, text_key(@text::text)) as score from tracks x join artists a on a.id = x.artist_id and a.redirect_id is null
where plain_key(x.title_key) = plain_key(text_key(@text::text)) order by score desc, x.id limit 100;

-- How near a name has to be for the operators % and %>>. PostgreSQL also takes comparing names for cheap and reads
-- whole tables, which is many times slower than the index.
-- name: SearchNearer :exec
select set_config('enable_seqscan', 'off', true), set_config('pg_trgm.similarity_threshold', (@least::real)::text, true),
  set_config('pg_trgm.strict_word_similarity_threshold', (@least_part::real)::text, true);

-- The five closest artists of each part, at most.
-- name: ArtistsNearly :many
select part::text, coalesce(n.redirect_id, n.id)::bigint as id from unnest(@parts::text[]) part cross join lateral (
  select id, redirect_id from artists where name_key % text_key(part) order by similarity(name_key, text_key(part)) desc, id limit 5) n;

-- Names that are nearly the text, by the groups of three letters both have.
-- name: NearArtists :many
select coalesce(redirect_id, id)::bigint as id, similarity(name_key, text_key(@text::text)) as score from artists
where name_key % text_key(@text::text) order by score desc, id limit 100;

-- name: NearAlbums :many
select n.id, n.score from (
  select id, artist_id, similarity(title_key, text_key(@text::text)) as score from albums
  where title_key % text_key(@text::text) order by score desc, id limit 100) n join artists a on a.id = n.artist_id and a.redirect_id is null;

-- name: NearTracks :many
select n.id, n.score from (
  select id, artist_id, similarity(title_key, text_key(@text::text)) as score from tracks
  where title_key % text_key(@text::text) order by score desc, id limit 100) n join artists a on a.id = n.artist_id and a.redirect_id is null;

-- A part of a longer name that is nearly the text, and names with two neighboring letters swapped, which leaves a short
-- name few groups of three letters that both have.
-- name: PartArtists :many
(select coalesce(redirect_id, id)::bigint as id, strict_word_similarity(text_key(@text::text), name_key) as score from artists where name_key %>> text_key(@text::text) order by score desc, id limit 100) union all
(select coalesce(redirect_id, id), 1 from artists where name_key = any(array(select substr(text_key(@text::text), 1, i - 1) || substr(text_key(@text::text), i + 1, 1) || substr(text_key(@text::text), i, 1) || substr(text_key(@text::text), i + 2) from generate_series(1, length(text_key(@text::text)) - 1) i where length(text_key(@text::text)) <= 12)));

-- The text may also name the artist, before or after the title, when it is one of these artists.
-- name: PartAlbums :many
select n.id, n.score::real as score from (
  (select id, artist_id, strict_word_similarity(text_key(@text::text), title_key) as score from albums where title_key %>> text_key(@text::text) order by score desc, id limit 100) union all
  (select id, artist_id, 1 from albums where plain_key(title_key) = any(array(select plain_key(substr(text_key(@text::text), 1, i - 1) || substr(text_key(@text::text), i + 1, 1) || substr(text_key(@text::text), i, 1) || substr(text_key(@text::text), i + 2)) from generate_series(1, length(text_key(@text::text)) - 1) i where length(text_key(@text::text)) <= 12))
    and title_key = any(array(select substr(text_key(@text::text), 1, i - 1) || substr(text_key(@text::text), i + 1, 1) || substr(text_key(@text::text), i, 1) || substr(text_key(@text::text), i + 2) from generate_series(1, length(text_key(@text::text)) - 1) i where length(text_key(@text::text)) <= 12))) union all
  (select x.id, a.id, similarity(a.name_key || ' ' || x.title_key, text_key(@text::text)) from artists a join albums x on x.artist_id = a.id where a.id = any(@artists::bigint[]))) n
join artists a on a.id = n.artist_id and a.redirect_id is null where n.score >= 0.3;

-- The text may also name the artist, before or after the title, when it is one of these artists.
-- name: PartTracks :many
select n.id, n.score::real as score from (
  (select id, artist_id, strict_word_similarity(text_key(@text::text), title_key) as score from tracks where title_key %>> text_key(@text::text) order by score desc, id limit 100) union all
  (select id, artist_id, 1 from tracks where plain_key(title_key) = any(array(select plain_key(substr(text_key(@text::text), 1, i - 1) || substr(text_key(@text::text), i + 1, 1) || substr(text_key(@text::text), i, 1) || substr(text_key(@text::text), i + 2)) from generate_series(1, length(text_key(@text::text)) - 1) i where length(text_key(@text::text)) <= 12))
    and title_key = any(array(select substr(text_key(@text::text), 1, i - 1) || substr(text_key(@text::text), i + 1, 1) || substr(text_key(@text::text), i, 1) || substr(text_key(@text::text), i + 2) from generate_series(1, length(text_key(@text::text)) - 1) i where length(text_key(@text::text)) <= 12))) union all
  (select x.id, a.id, similarity(a.name_key || ' ' || x.title_key, text_key(@text::text)) from artists a join tracks x on x.artist_id = a.id where a.id = any(@artists::bigint[]))) n
join artists a on a.id = n.artist_id and a.redirect_id is null where n.score >= 0.3;

-- The closest first, and of those as close the most played.
-- name: RankArtists :many
select x.id, x.name, x.mbid::varchar as mbid, x.id as artist_id, x.name as artist, count(*) over () as total
from (select unnest(@ids::bigint[]) as id, unnest(@scores::real[]) as score) f join artists x using (id)
order by f.score desc,
  (select count(*) from (select 1 from scrobbles s join tracks t on t.id = s.track_id where t.artist_id = x.id and (s.user_id in (select id from users where is_private)) is not true limit 100) p) desc,
  length(x.name_key), x.id
limit sqlc.arg('limit')::bigint;

-- name: RankAlbums :many
select x.id, x.title as name, x.mbid::varchar as mbid, a.id as artist_id, a.name as artist, count(*) over () as total
from (select unnest(@ids::bigint[]) as id, unnest(@scores::real[]) as score) f join albums x using (id) join artists a on a.id = x.artist_id
order by f.score desc,
  (select count(*) from (select 1 from scrobbles s where s.album_id = x.id and (s.user_id in (select id from users where is_private)) is not true limit 100) p) desc,
  length(x.title_key), x.id
limit sqlc.arg('limit')::bigint;

-- name: RankTracks :many
select x.id, x.title as name, x.mbid::varchar as mbid, a.id as artist_id, a.name as artist, count(*) over () as total
from (select unnest(@ids::bigint[]) as id, unnest(@scores::real[]) as score) f join tracks x using (id) join artists a on a.id = x.artist_id
order by f.score desc,
  (select count(*) from (select 1 from scrobbles s where s.track_id = x.id and (s.user_id in (select id from users where is_private)) is not true limit 100) p) desc,
  length(x.title_key), x.id
limit sqlc.arg('limit')::bigint;
