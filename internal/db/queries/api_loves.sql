-- name: ApiLovesArtists :many
select a.id, a.name, null::varchar as artist, l.loved_at from loves l join artists a on l.kind = 'artists' and a.id = l.item_id
where l.user_id = @user_id and (sqlc.narg('before')::timestamptz is null or (l.loved_at, l.item_id) < (sqlc.narg('before')::timestamptz, sqlc.narg('before_id')::bigint)) order by l.loved_at desc, l.item_id desc limit @most::bigint;

-- name: ApiLovesAlbums :many
select x.id, x.title as name, a.name::varchar as artist, l.loved_at from loves l join albums x on l.kind = 'albums' and x.id = l.item_id join artists a on a.id = x.artist_id
where l.user_id = @user_id and (sqlc.narg('before')::timestamptz is null or (l.loved_at, l.item_id) < (sqlc.narg('before')::timestamptz, sqlc.narg('before_id')::bigint)) order by l.loved_at desc, l.item_id desc limit @most::bigint;

-- name: ApiLovesTracks :many
select x.id, x.title as name, a.name::varchar as artist, l.loved_at from loves l join tracks x on l.kind = 'tracks' and x.id = l.item_id join artists a on a.id = x.artist_id
where l.user_id = @user_id and (sqlc.narg('before')::timestamptz is null or (l.loved_at, l.item_id) < (sqlc.narg('before')::timestamptz, sqlc.narg('before_id')::bigint)) order by l.loved_at desc, l.item_id desc limit @most::bigint;
