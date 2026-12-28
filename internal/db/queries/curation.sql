-- name: CurationArtistGenres :many
select g.name from artist_genres x join genres g on g.id = x.genre_id where x.artist_id = @id order by x.votes desc, g.name;

-- name: CurationTrackGenres :many
select g.name from track_genres x join genres g on g.id = x.genre_id where x.track_id = @id order by x.votes desc, g.name;

-- name: CurationArtist :one
select a.mbid::varchar as mbid, a.country::varchar as country, (sqlc.narg('name')::text is null or a.name_key = text_key(sqlc.narg('name')::text))::bool as same,
  exists(select 1 from artists o where o.name_key = text_key(sqlc.narg('name')::text)) as taken from artists a where a.id = @id;

-- name: CurationHeirs :many
-- Tracks that had their genres from the artist follow it. The others know better.
select t.id from tracks t where t.artist_id = @id::bigint
  and array(select genre_id from track_genres where track_id = t.id order by 1) = array(select genre_id from artist_genres where artist_id = @id::bigint order by 1);

-- name: CurationFormerName :one
select id from artists where name_key = text_key(@name::text) and redirect_id = @id::bigint;

-- name: CurationSetArtist :exec
update artists set name = coalesce(sqlc.narg('name')::text, name), country = case when sqlc.narg('country')::text is null then country else nullif(sqlc.narg('country')::text, '') end,
  mbid = case when sqlc.narg('mbid')::text is null then mbid else nullif(sqlc.narg('mbid')::text, '')::uuid end, enrich_state = 'fixed', enrich_attempts = 0 where id = @id;

-- name: CurationFreeTracks :many
select id from tracks where id = any(@ids::bigint[]) and artist_id = @artist_id and enrich_state <> 'fixed';

-- name: CurationCreateGenres :exec
insert into genres (name) select distinct lower(n) from unnest(@genres::text[]) as n on conflict do nothing;

-- name: CurationDropArtistGenres :exec
delete from artist_genres where artist_id = any(@ids::bigint[]);

-- name: CurationAddArtistGenres :exec
insert into artist_genres (artist_id, genre_id, votes) select i, g.id, cardinality(@genres::text[]) - n.place::int + 1
from unnest(@ids::bigint[]) as i cross join unnest(@genres::text[]) with ordinality as n(name, place) join genres g on g.name = lower(n.name) on conflict do nothing;

-- name: CurationDropTrackGenres :exec
delete from track_genres where track_id = any(@ids::bigint[]);

-- name: CurationAddTrackGenres :exec
insert into track_genres (track_id, genre_id, votes) select i, g.id, cardinality(@genres::text[]) - n.place::int + 1
from unnest(@ids::bigint[]) as i cross join unnest(@genres::text[]) with ordinality as n(name, place) join genres g on g.name = lower(n.name) on conflict do nothing;

-- name: CurationHoldArtistListeners :exec
with held as (select id from users where id in (
  select s.user_id from scrobbles s join tracks t on t.id = s.track_id where t.artist_id = @id::bigint
  union select user_id from loves where kind = 'artists' and item_id = @id::bigint
  union select l.user_id from loves l join albums al on al.id = l.item_id where l.kind = 'albums' and al.artist_id = @id::bigint
  union select l.user_id from loves l join tracks t on t.id = l.item_id where l.kind = 'tracks' and t.artist_id = @id::bigint
) order by id for no key update)
update users u set taste_dirty = true, corrections_version = u.corrections_version + 1 from held where u.id = held.id;

-- name: CurationHoldAlbumListeners :exec
with held as (select id from users where id in (
  select user_id from scrobbles where album_id = @id::bigint union select user_id from now_playing where album_id = @id::bigint
  union select user_id from loves where kind = 'albums' and item_id = @id::bigint
) order by id for no key update)
update users u set taste_dirty = true, corrections_version = u.corrections_version + 1 from held where u.id = held.id;

-- name: CurationHoldTrackListeners :exec
with held as (select id from users where id in (
  select user_id from scrobbles where track_id = @id::bigint union select user_id from now_playing where track_id = @id::bigint
  union select user_id from covers where track_id = @id::bigint union select user_id from loves where kind = 'tracks' and item_id = @id::bigint
) order by id for no key update)
update users u set taste_dirty = true, corrections_version = u.corrections_version + 1 from held where u.id = held.id;

-- name: CurationHoldAlbum :one
select artist_id, (sqlc.narg('title')::text is null or title_key = text_key(sqlc.narg('title')::text))::bool as same from albums where id = @id for update;

-- name: CurationAlbumTaken :one
select (exists(select 1 from albums x where x.artist_id = @artist_id::bigint and x.title_key = text_key(@title::text))
  or exists(select 1 from title_aliases a where a.kind = 'albums' and a.artist_id = @artist_id::bigint and a.title_key = text_key(@title::text) and a.item_id <> @id))::bool as taken;

-- name: CurationKeepAlbumTitle :exec
-- The title that the item has now leads to into_id from here on.
insert into title_aliases (kind, artist_id, title_key, title, item_id) select 'albums', artist_id, title_key, title, @into_id::bigint from albums where id = @id
on conflict (kind, artist_id, title_key) do update set title = excluded.title, item_id = excluded.item_id;

-- name: CurationSetAlbum :exec
update albums set title = coalesce(sqlc.narg('title')::text, title), title_key = coalesce(text_key(sqlc.narg('title')::text), title_key),
  mbid = case when sqlc.narg('mbid')::text is null then mbid else nullif(sqlc.narg('mbid')::text, '')::uuid end,
  release_year = case when sqlc.narg('release_year')::int is null then release_year else nullif(sqlc.narg('release_year')::int, 0) end,
  fixed = true where id = @id and sqlc.narg('duration_ms')::int is null;

-- name: CurationAlbumArtists :many
select artist_id from albums where id = any(@ids::bigint[]) order by id;

-- name: CurationHoldAlbums :exec
select 1 from albums where id = any(@ids::bigint[]) order by id for update;

-- name: CurationDeleteAlbum :exec
delete from albums where id = @id;

-- name: CurationHoldTrack :one
select artist_id, (sqlc.narg('title')::text is null or title_key = text_key(sqlc.narg('title')::text))::bool as same from tracks where id = @id for update;

-- name: CurationTrackTaken :one
select (exists(select 1 from tracks x where x.artist_id = @artist_id::bigint and x.title_key = text_key(@title::text))
  or exists(select 1 from title_aliases a where a.kind = 'tracks' and a.artist_id = @artist_id::bigint and a.title_key = text_key(@title::text) and a.item_id <> @id))::bool as taken;

-- name: CurationKeepTrackTitle :exec
-- The title that the item has now leads to into_id from here on.
insert into title_aliases (kind, artist_id, title_key, title, item_id) select 'tracks', artist_id, title_key, title, @into_id::bigint from tracks where id = @id
on conflict (kind, artist_id, title_key) do update set title = excluded.title, item_id = excluded.item_id;

-- name: CurationSetTrack :exec
update tracks set title = coalesce(sqlc.narg('title')::text, title), title_key = coalesce(text_key(sqlc.narg('title')::text), title_key),
  mbid = case when sqlc.narg('mbid')::text is null then mbid else nullif(sqlc.narg('mbid')::text, '')::uuid end,
  release_year = case when sqlc.narg('release_year')::int is null then release_year else nullif(sqlc.narg('release_year')::int, 0) end,
  duration_ms = case when sqlc.narg('duration_ms')::int is null then duration_ms else nullif(sqlc.narg('duration_ms')::int, 0) end, enrich_state = 'fixed', enrich_attempts = 0 where id = @id;

-- name: CurationTrackArtists :many
select artist_id from tracks where id = any(@ids::bigint[]) order by id;

-- name: CurationHoldTracks :exec
select 1 from tracks where id = any(@ids::bigint[]) order by id for update;

-- name: CurationDeleteTrack :exec
delete from tracks where id = @id;

-- name: CurationDropAlias :exec
delete from title_aliases where kind = @kind and artist_id = @artist_id and title_key = text_key(@title::text);

-- name: CurationArtistName :one
select name from artists where id = @id;

-- name: CurationHoldArtist :exec
select 1 from artists where id = @id for update;

-- name: CurationLookUpArtist :execrows
-- An artist without an id of MusicBrainz waits for a track to give it one.
update artists set enrich_state = case when mbid is null then 'waiting' else 'pending' end, enrich_after = now(), enrich_attempts = 0 where id = @id;

-- name: CurationLookUpTrack :execrows
update tracks set enrich_state = 'pending', enrich_after = now(), enrich_attempts = 0 where id = @id;
