-- Text that is only spaces has an empty key, which every name contains.

-- name: SearchArtists :many
with found as (
  (select coalesce(redirect_id, id) as id from artists where text_key(@text::text) <> '' and name_key = text_key(@text::text) limit 500) union
  (select coalesce(redirect_id, id) as id from artists where text_key(@text::text) <> '' and name_key like substr(contains_key(@text::text), 2) limit 500) union
  (select coalesce(redirect_id, id) as id from artists where text_key(@text::text) <> '' and name_key like contains_key(@text::text) limit 500))
select x.id, x.name, x.mbid::varchar as mbid, x.id as artist_id, x.name as artist, count(*) over () as total
from found join artists x using (id)
order by (x.name_key = text_key(@text::text) or exists(select 1 from artists where redirect_id = x.id and name_key = text_key(@text::text))) desc,
  starts_with(x.name_key, text_key(@text::text)) desc,
  (select count(*) from (select 1 from scrobbles s join users u on u.id = s.user_id and not u.is_private join tracks t on t.id = s.track_id where t.artist_id = x.id limit 100) p) desc,
  length(x.name_key), x.name_key, x.id
limit sqlc.arg('limit')::bigint offset sqlc.arg('offset')::bigint;

-- name: SearchAlbums :many
with found as (
  (select id from albums where text_key(@text::text) <> '' and title_key = text_key(@text::text)
    and (sqlc.narg('artist')::text is null or artist_id in (select coalesce(redirect_id, id) from artists where name_key like contains_key(sqlc.narg('artist')::text))) limit 500) union
  (select id from albums where text_key(@text::text) <> '' and title_key like substr(contains_key(@text::text), 2)
    and (sqlc.narg('artist')::text is null or artist_id in (select coalesce(redirect_id, id) from artists where name_key like contains_key(sqlc.narg('artist')::text))) limit 500) union
  (select id from albums where text_key(@text::text) <> '' and title_key like contains_key(@text::text)
    and (sqlc.narg('artist')::text is null or artist_id in (select coalesce(redirect_id, id) from artists where name_key like contains_key(sqlc.narg('artist')::text))) limit 500))
select x.id, x.title as name, x.mbid::varchar as mbid, a.id as artist_id, a.name as artist, count(*) over () as total
from found join albums x using (id) join artists a on a.id = x.artist_id and a.redirect_id is null
order by (x.title_key = text_key(@text::text)) desc,
  starts_with(x.title_key, text_key(@text::text)) desc,
  (select count(*) from (select 1 from scrobbles s join users u on u.id = s.user_id and not u.is_private where s.album_id = x.id limit 100) p) desc,
  length(x.title_key), x.title_key, x.id
limit sqlc.arg('limit')::bigint offset sqlc.arg('offset')::bigint;

-- name: SearchTracks :many
with found as (
  (select id from tracks where text_key(@text::text) <> '' and title_key = text_key(@text::text)
    and (sqlc.narg('artist')::text is null or artist_id in (select coalesce(redirect_id, id) from artists where name_key like contains_key(sqlc.narg('artist')::text))) limit 500) union
  (select id from tracks where text_key(@text::text) <> '' and title_key like substr(contains_key(@text::text), 2)
    and (sqlc.narg('artist')::text is null or artist_id in (select coalesce(redirect_id, id) from artists where name_key like contains_key(sqlc.narg('artist')::text))) limit 500) union
  (select id from tracks where text_key(@text::text) <> '' and title_key like contains_key(@text::text)
    and (sqlc.narg('artist')::text is null or artist_id in (select coalesce(redirect_id, id) from artists where name_key like contains_key(sqlc.narg('artist')::text))) limit 500))
select x.id, x.title as name, x.mbid::varchar as mbid, a.id as artist_id, a.name as artist, count(*) over () as total
from found join tracks x using (id) join artists a on a.id = x.artist_id and a.redirect_id is null
order by (x.title_key = text_key(@text::text)) desc,
  starts_with(x.title_key, text_key(@text::text)) desc,
  (select count(*) from (select 1 from scrobbles s join users u on u.id = s.user_id and not u.is_private where s.track_id = x.id limit 100) p) desc,
  length(x.title_key), x.title_key, x.id
limit sqlc.arg('limit')::bigint offset sqlc.arg('offset')::bigint;

-- Names that are nearly the text: by the groups of three letters both have, or with two neighboring letters swapped,
-- which leaves a short name few such groups. With parts, a part of a longer name counts too.
-- name: SimilarArtists :many
with near as (
  (select coalesce(redirect_id, id) as id, similarity(name_key, text_key(@text::text)) as score from artists where name_key % text_key(@text::text) order by score desc limit 100) union all
  (select coalesce(redirect_id, id), strict_word_similarity(text_key(@text::text), name_key) as score from artists where @parts::boolean and name_key %>> text_key(@text::text) order by score desc limit 100) union all
  (select coalesce(redirect_id, id), 1 from artists where name_key = any(array(select substr(text_key(@text::text), 1, i - 1) || substr(text_key(@text::text), i + 1, 1) || substr(text_key(@text::text), i, 1) || substr(text_key(@text::text), i + 2) from generate_series(1, length(text_key(@text::text)) - 1) i where length(text_key(@text::text)) <= 12)))),
found as (select id, max(score)::real as score from near group by id)
select x.id, x.name, x.mbid::varchar as mbid, x.id as artist_id, x.name as artist, found.score
from found join artists x using (id)
order by found.score desc,
  (select count(*) from (select 1 from scrobbles s join users u on u.id = s.user_id and not u.is_private join tracks t on t.id = s.track_id where t.artist_id = x.id limit 100) p) desc,
  length(x.name_key), x.id
limit sqlc.arg('limit')::bigint;

-- name: ArtistsNearly :many
select coalesce(redirect_id, id)::bigint as id from artists where name_key % text_key(@text::text)
order by similarity(name_key, text_key(@text::text)) desc limit 5;

-- The text may also name the artist, before or after the title, when it is one of these artists.
-- name: SimilarAlbums :many
with near as (
  (select id as id, similarity(title_key, text_key(@text::text)) as score from albums where title_key % text_key(@text::text) order by score desc limit 100) union all
  (select id, strict_word_similarity(text_key(@text::text), title_key) as score from albums where @parts::boolean and title_key %>> text_key(@text::text) order by score desc limit 100) union all
  (select id, 1 from albums where title_key = any(array(select substr(text_key(@text::text), 1, i - 1) || substr(text_key(@text::text), i + 1, 1) || substr(text_key(@text::text), i, 1) || substr(text_key(@text::text), i + 2) from generate_series(1, length(text_key(@text::text)) - 1) i where length(text_key(@text::text)) <= 12)))),
found as (
  select id, max(score)::real as score from (
    select id, score from near union all
    select x.id, similarity(a.name_key || ' ' || x.title_key, text_key(@text::text)) from artists a join albums x on x.artist_id = a.id where a.id = any(@artists::bigint[])) every
  group by id having max(score) >= 0.3)
select x.id, x.title as name, x.mbid::varchar as mbid, a.id as artist_id, a.name as artist, found.score
from found join albums x using (id) join artists a on a.id = x.artist_id and a.redirect_id is null
order by found.score desc,
  (select count(*) from (select 1 from scrobbles s join users u on u.id = s.user_id and not u.is_private where s.album_id = x.id limit 100) p) desc,
  length(x.title_key), x.id
limit sqlc.arg('limit')::bigint;

-- The text may also name the artist, before or after the title, when it is one of these artists.
-- name: SimilarTracks :many
with near as (
  (select id as id, similarity(title_key, text_key(@text::text)) as score from tracks where title_key % text_key(@text::text) order by score desc limit 100) union all
  (select id, strict_word_similarity(text_key(@text::text), title_key) as score from tracks where @parts::boolean and title_key %>> text_key(@text::text) order by score desc limit 100) union all
  (select id, 1 from tracks where title_key = any(array(select substr(text_key(@text::text), 1, i - 1) || substr(text_key(@text::text), i + 1, 1) || substr(text_key(@text::text), i, 1) || substr(text_key(@text::text), i + 2) from generate_series(1, length(text_key(@text::text)) - 1) i where length(text_key(@text::text)) <= 12)))),
found as (
  select id, max(score)::real as score from (
    select id, score from near union all
    select x.id, similarity(a.name_key || ' ' || x.title_key, text_key(@text::text)) from artists a join tracks x on x.artist_id = a.id where a.id = any(@artists::bigint[])) every
  group by id having max(score) >= 0.3)
select x.id, x.title as name, x.mbid::varchar as mbid, a.id as artist_id, a.name as artist, found.score
from found join tracks x using (id) join artists a on a.id = x.artist_id and a.redirect_id is null
order by found.score desc,
  (select count(*) from (select 1 from scrobbles s join users u on u.id = s.user_id and not u.is_private where s.track_id = x.id limit 100) p) desc,
  length(x.title_key), x.id
limit sqlc.arg('limit')::bigint;
