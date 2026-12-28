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
