-- name: CatalogSetTrackMbid :exec
update tracks set mbid = @mbid::uuid where id = @id and mbid is null;

-- name: CatalogFindAlbum :one
-- Also by a title it had before an admin changed it.
select x.id from (select id, 0 as rank from albums where artist_id = @artist_id::bigint and title_key = text_key(@title::text)
  union all select item_id, 1 from title_aliases where kind = 'albums' and artist_id = @artist_id::bigint and title_key = text_key(@title::text)) x order by rank limit 1;

-- name: CatalogFindTrack :one
-- Also by a title it had before an admin changed it.
select x.id from (select id, 0 as rank from tracks where artist_id = @artist_id::bigint and title_key = text_key(@title::text)
  union all select item_id, 1 from title_aliases where kind = 'tracks' and artist_id = @artist_id::bigint and title_key = text_key(@title::text)) x order by rank limit 1;

-- name: CatalogInsertAlbum :one
insert into albums (artist_id, title, title_key) values (@artist_id, @title::text, text_key(@title::text)) on conflict do nothing returning id;

-- name: CatalogInsertTrack :one
insert into tracks (artist_id, title, title_key) values (@artist_id, @title::text, text_key(@title::text)) on conflict do nothing returning id;

-- name: CatalogFollowArtist :one
select redirect_id from artists where id = @id and redirect_id is not null;

-- name: CatalogFindArtistByMbid :one
select id from artists where mbid = @mbid::uuid and redirect_id is null order by id limit 1;

-- name: CatalogFindAlbumByMbid :one
select id from albums where mbid = @mbid::uuid order by id limit 1;

-- name: CatalogFindTrackByMbid :one
select id from tracks where mbid = @mbid::uuid order by id limit 1;

-- name: CatalogFindArtist :one
-- Also by its other names.
select coalesce(redirect_id, id)::bigint as id from artists where name_key = text_key(@name::text);

-- name: CatalogInsertArtist :one
insert into artists (name, name_key) values (@name::text, text_key(@name::text)) on conflict do nothing returning id;

-- name: CatalogFindAlbumByName :one
select x.id from albums x join artists a on x.artist_id = coalesce(a.redirect_id, a.id) where a.name_key = text_key(@artist::text) and x.title_key = text_key(@title::text);

-- name: CatalogFindTrackByName :one
select x.id from tracks x join artists a on x.artist_id = coalesce(a.redirect_id, a.id) where a.name_key = text_key(@artist::text) and x.title_key = text_key(@title::text);

-- name: CatalogFindByOldTitle :one
select x.item_id from title_aliases x join artists a on x.artist_id = coalesce(a.redirect_id, a.id) where a.name_key = text_key(@artist::text) and x.title_key = text_key(@title::text) and x.kind = @kind::text;
