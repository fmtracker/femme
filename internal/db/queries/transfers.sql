-- name: TransfersExportUser :many
select json_build_object('type', 'user', 'username', username, 'display_name', display_name, 'about', about, 'accent', accent, 'country', country, 'widget', json_build_object('color', coalesce(widget_color, 'cover'), 'visualizer', widget_visualizer, 'background', widget_background, 'cover', widget_cover, 'client', widget_client, 'visibility', case when widget_hidden then 'me' else 'everyone' end), 'layout', layout, 'theme', theme, 'is_private', is_private, 'created_at', extract(epoch from created_at)::bigint)::text as line, id as a, 0::bigint as b
from users where id = @user_id::bigint and (id, 0::bigint) > (coalesce(sqlc.narg('after_a')::bigint, 0), coalesce(sqlc.narg('after_b')::bigint, 0)) limit @page::bigint;

-- name: TransfersExportScrobbles :many
select json_strip_nulls(json_build_object('type', 'scrobble', 'artist', a.name, 'title', t.title, 'album', al.title, 'album_artist', aa.name,
  'recording_mbid', t.mbid, 'listened_at', extract(epoch from s.listened_at)::bigint, 'duration_ms', s.duration_ms, 'played_ms', s.played_ms,
  'client', s.client, 'source', s.source))::text as line, s.listened_at as a, s.id as b
from scrobbles s join tracks t on t.id = s.track_id join artists a on a.id = t.artist_id
left join albums al on al.id = s.album_id left join artists aa on aa.id = al.artist_id
where s.user_id = @user_id::bigint and (s.listened_at, s.id) < (coalesce(sqlc.narg('after_a')::timestamptz, 'infinity'), coalesce(sqlc.narg('after_b')::bigint, 0))
order by s.listened_at desc, s.id desc limit @page::bigint;

-- name: TransfersExportArtistLoves :many
select json_build_object('type', 'love', 'kind', l.kind, 'loved_at', extract(epoch from l.loved_at)::bigint, 'artist', x.name)::text as line, l.item_id as a, 0::bigint as b
from loves l join artists x on x.id = l.item_id
where l.kind = 'artists' and l.user_id = @user_id::bigint and (l.item_id, 0::bigint) > (coalesce(sqlc.narg('after_a')::bigint, 0), coalesce(sqlc.narg('after_b')::bigint, 0)) order by l.item_id limit @page::bigint;

-- name: TransfersExportAlbumLoves :many
select json_build_object('type', 'love', 'kind', l.kind, 'loved_at', extract(epoch from l.loved_at)::bigint, 'artist', a.name, 'title', x.title)::text as line, l.item_id as a, 0::bigint as b
from loves l join albums x on x.id = l.item_id join artists a on a.id = x.artist_id
where l.kind = 'albums' and l.user_id = @user_id::bigint and (l.item_id, 0::bigint) > (coalesce(sqlc.narg('after_a')::bigint, 0), coalesce(sqlc.narg('after_b')::bigint, 0)) order by l.item_id limit @page::bigint;

-- name: TransfersExportTrackLoves :many
select json_build_object('type', 'love', 'kind', l.kind, 'loved_at', extract(epoch from l.loved_at)::bigint, 'artist', a.name, 'title', x.title)::text as line, l.item_id as a, 0::bigint as b
from loves l join tracks x on x.id = l.item_id join artists a on a.id = x.artist_id
where l.kind = 'tracks' and l.user_id = @user_id::bigint and (l.item_id, 0::bigint) > (coalesce(sqlc.narg('after_a')::bigint, 0), coalesce(sqlc.narg('after_b')::bigint, 0)) order by l.item_id limit @page::bigint;

-- name: TransfersExportCorrections :many
select json_build_object('type', 'correction', 'kind', c.kind, 'from', json_build_object('artist', c.from_artist, 'title', c.from_title),
  'to', json_build_object('artist', c.to_artist, 'title', c.to_title))::text as line, c.id as a, 0::bigint as b
from corrections c
where c.user_id = @user_id::bigint and (c.id, 0::bigint) > (coalesce(sqlc.narg('after_a')::bigint, 0), coalesce(sqlc.narg('after_b')::bigint, 0)) order by c.id limit @page::bigint;

-- name: TransfersExportCovers :many
select json_build_object('type', 'cover', 'artist', a.name, 'title', t.title)::text as line, c.track_id as a, 0::bigint as b, c.key, c.image
from covers c join tracks t on t.id = c.track_id join artists a on a.id = t.artist_id
where c.user_id = @user_id::bigint and (c.track_id, 0::bigint) > (coalesce(sqlc.narg('after_a')::bigint, 0), coalesce(sqlc.narg('after_b')::bigint, 0)) order by c.track_id limit @page::bigint;

-- name: TransfersExportPictures :many
-- The banners of eras come after the three of the profile.
select json_build_object('type', 'picture', 'kind', case when p.era_id is null then p.kind else 'era' end, 'era', (select e.title from eras e where e.id = p.era_id))::text as line,
  p.place as a, 0::bigint as b, p.key, p.image
from (select *, substring(kind from '^era-([0-9]+)$')::bigint as era_id,
  (case kind when 'avatar' then 1 when 'banner' then 2 when 'background' then 3 else 3 + substring(kind from '^era-([0-9]+)$')::bigint end)::bigint as place from profile_images) p
where p.user_id = @user_id::bigint and (p.place, 0::bigint) > (coalesce(sqlc.narg('after_a')::bigint, 0), coalesce(sqlc.narg('after_b')::bigint, 0)) order by p.place limit @page::bigint;

-- name: TransfersExportShouts :many
-- A private profile looks like a missing one here too.
select json_build_object('type', 'shout', 'profile', case when u.id = @user_id::bigint or not u.is_private then u.username end, 'body', s.body,
  'item', case when s.track_id is not null or s.album_id is not null then json_build_object('kind', case when s.track_id is null then 'albums' else 'tracks' end, 'artist', ar.name, 'title', coalesce(t.title, al.title)) end,
  'created_at', extract(epoch from s.created_at)::bigint)::text as line, s.id as a, 0::bigint as b
from (select *, author_id as user_id from shouts) s join users u on u.id = s.profile_id
  left join tracks t on t.id = s.track_id left join albums al on al.id = s.album_id left join artists ar on ar.id = coalesce(t.artist_id, al.artist_id)
where s.user_id = @user_id::bigint and (s.id, 0::bigint) > (coalesce(sqlc.narg('after_a')::bigint, 0), coalesce(sqlc.narg('after_b')::bigint, 0)) order by s.id limit @page::bigint;

-- name: TransfersExportFollows :many
select json_build_object('type', 'follow', 'username', u.username, 'created_at', extract(epoch from f.created_at)::bigint)::text as line, f.id as a, 0::bigint as b
from (select *, follower_id as user_id from follows) f join users u on u.id = f.followed_id and not u.is_private
where f.user_id = @user_id::bigint and (f.id, 0::bigint) > (coalesce(sqlc.narg('after_a')::bigint, 0), coalesce(sqlc.narg('after_b')::bigint, 0)) order by f.id limit @page::bigint;

-- name: TransfersExportPlaylists :many
select json_build_object('type', 'playlist', 'title', p.title, 'description', p.description, 'is_private', p.is_private, 'created_at', extract(epoch from p.created_at)::bigint, 'tracks',
  (select coalesce(json_agg(json_build_object('artist', a.name, 'title', t.title, 'added_at', extract(epoch from x.added_at)::bigint) order by x.position, x.track_id), '[]')
  from playlist_tracks x join tracks t on t.id = x.track_id join artists a on a.id = t.artist_id where x.playlist_id = p.id))::text as line, p.id as a, 0::bigint as b
from (select *, owner_id as user_id from playlists) p
where p.user_id = @user_id::bigint and (p.id, 0::bigint) > (coalesce(sqlc.narg('after_a')::bigint, 0), coalesce(sqlc.narg('after_b')::bigint, 0)) order by p.id limit @page::bigint;

-- name: TransfersImport :one
select id, extract(epoch from created_at)::bigint as created_at, (select null::bigint where false union all select extract(epoch from imports.finished_at)::bigint) as finished_at, total, accepted, duplicates, ignored
from imports where id = $1 and user_id = $2;

-- name: TransfersImports :many
select id, extract(epoch from created_at)::bigint as created_at, (select null::bigint where false union all select extract(epoch from imports.finished_at)::bigint) as finished_at, total, accepted, duplicates, ignored
from imports where user_id = $1 order by id desc limit 100;

-- name: TransfersStopImport :execrows
delete from imports where id = $1 and user_id = $2;

-- name: TransfersExportPins :many
select json_build_object('type', 'pin', 'kind', case when p.track_id is null then 'albums' else 'tracks' end, 'artist', a.name, 'title', coalesce(t.title, al.title), 'note', p.note)::text as line,
  p.position::bigint as a, 0::bigint as b
from pins p left join tracks t on t.id = p.track_id left join albums al on al.id = p.album_id join artists a on a.id = coalesce(t.artist_id, al.artist_id)
where p.user_id = @user_id::bigint and (p.position::bigint, 0::bigint) > (coalesce(sqlc.narg('after_a')::bigint, -1), coalesce(sqlc.narg('after_b')::bigint, 0)) order by p.position limit @page::bigint;

-- name: TransfersExportEras :many
select json_build_object('type', 'era', 'title', e.title, 'note', e.note, 'from_day', e.from_day, 'to_day', e.to_day, 'color', e.color)::text as line, e.id as a, 0::bigint as b
from eras e where e.user_id = @user_id::bigint and (e.id, 0::bigint) > (coalesce(sqlc.narg('after_a')::bigint, 0), coalesce(sqlc.narg('after_b')::bigint, 0)) order by e.id limit @page::bigint;
