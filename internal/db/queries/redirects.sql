-- name: RedirectsKnown :execrows
-- Unless an admin chose that name.
select id, name from artists where mbid = @mbid::uuid and redirect_id is null and not kept_apart
  and match_key(name) in (select match_key(n) from unnest(@name::text || @aliases::text[]) as n)
  and (enrich_state <> 'fixed' or name_key = text_key(@name::text));

-- name: RedirectsOthers :many
-- Unless an admin chose that name.
select id, name from artists where mbid = @mbid::uuid and redirect_id is null and not kept_apart
  and match_key(name) in (select match_key(n) from unnest(@name::text || @aliases::text[]) as n)
  and (enrich_state <> 'fixed' or name_key = text_key(@name::text)) and name_key <> text_key(@name::text);

-- name: RedirectsHoldUsers :exec
with held as (select id from users where id in (
  select s.user_id from scrobbles s join tracks t on t.id = s.track_id where t.artist_id = any(@old::bigint[])
  union select s.user_id from scrobbles s join albums al on al.id = s.album_id where al.artist_id = any(@old::bigint[])
  union select p.user_id from now_playing p join tracks t on t.id = p.track_id where t.artist_id = any(@old::bigint[])
  union select p.user_id from now_playing p join albums al on al.id = p.album_id where al.artist_id = any(@old::bigint[])
  union select c.user_id from covers c join tracks t on t.id = c.track_id where t.artist_id = any(@old::bigint[])
  union select user_id from loves where kind = 'artists' and item_id = any(@old::bigint[])
  union select l.user_id from loves l join albums al on al.id = l.item_id where l.kind = 'albums' and al.artist_id = any(@old::bigint[])
  union select l.user_id from loves l join tracks t on t.id = l.item_id where l.kind = 'tracks' and t.artist_id = any(@old::bigint[])
  union select user_id from corrections where text_key(from_artist) in (select text_key(n) from unnest(@names::text[]) as n)
  or text_key(to_artist) in (select text_key(n) from unnest(@names::text[]) as n)
) order by id for no key update)
update users u set taste_dirty = true, corrections_version = u.corrections_version + 1 from held where u.id = held.id;

-- name: RedirectsCreateArtist :exec
insert into artists (name, name_key, mbid, enrich_state) values (@name::text, text_key(@name::text), sqlc.narg('mbid')::uuid, case when sqlc.narg('mbid')::uuid is null then 'waiting' else 'pending' end) on conflict do nothing;

-- name: RedirectsTarget :one
select id, name from artists where name_key = text_key(@name::text) and (sqlc.narg('mbid')::uuid is null or (mbid = sqlc.narg('mbid')::uuid and not kept_apart)) and redirect_id is null and id <> all(@old::bigint[]);

-- name: RedirectsHoldArtists :exec
select 1 from artists where id = any(@old::bigint[]) order by id for update;

-- name: RedirectsLookUpAgain :exec
update artists set enrich_state = 'pending', enrich_after = now() where id = @id and mbid is not null and enrich_state <> 'fixed';

-- name: RedirectsAllowJoining :exec
update artists set kept_apart = false where id = @id;

-- name: RedirectsPoint :exec
update artists set redirect_id = @id::bigint, enrich_state = 'done' where id = any(@old::bigint[]) or redirect_id = any(@old::bigint[]);

-- name: RedirectsRecordTrackPlays :exec
-- What came from an artist joined earlier is recorded under that one already.
insert into joined_plays (scrobble_id, kind, artist_id, title) select s.id, 'tracks', x.artist_id, x.title from scrobbles s join tracks x on x.id = s.track_id where x.artist_id = any(@old::bigint[]) on conflict do nothing;

-- name: RedirectsRecordTrackLoves :exec
insert into joined_loves (user_id, artist_id, kind, title, loved_at) select l.user_id, x.artist_id, l.kind, x.title, l.loved_at
from loves l join tracks x on x.id = l.item_id where l.kind = 'tracks' and x.artist_id = any(@old::bigint[]) on conflict do nothing;

-- name: RedirectsSameTracks :many
-- Both artists can have the title. The older row of the right one stays.
select id as old, kept::bigint as new from (select id, first_value(id) over (partition by title_key order by artist_id = @id::bigint desc, id) as kept
from tracks where artist_id = @id::bigint or artist_id = any(@old::bigint[])) x where id <> kept;

-- name: RedirectsDeleteTracks :exec
delete from tracks where id = any(@ids::bigint[]);

-- name: RedirectsMoveTracks :exec
update tracks set artist_id = @id::bigint where artist_id = any(@old::bigint[]);

-- name: RedirectsRecordAlbumPlays :exec
-- What came from an artist joined earlier is recorded under that one already.
insert into joined_plays (scrobble_id, kind, artist_id, title) select s.id, 'albums', x.artist_id, x.title from scrobbles s join albums x on x.id = s.album_id where x.artist_id = any(@old::bigint[]) on conflict do nothing;

-- name: RedirectsRecordAlbumLoves :exec
insert into joined_loves (user_id, artist_id, kind, title, loved_at) select l.user_id, x.artist_id, l.kind, x.title, l.loved_at
from loves l join albums x on x.id = l.item_id where l.kind = 'albums' and x.artist_id = any(@old::bigint[]) on conflict do nothing;

-- name: RedirectsSameAlbums :many
-- Both artists can have the title. The older row of the right one stays.
select id as old, kept::bigint as new from (select id, first_value(id) over (partition by title_key order by artist_id = @id::bigint desc, id) as kept
from albums where artist_id = @id::bigint or artist_id = any(@old::bigint[])) x where id <> kept;

-- name: RedirectsDeleteAlbums :exec
delete from albums where id = any(@ids::bigint[]);

-- name: RedirectsMoveAlbums :exec
update albums set artist_id = @id::bigint where artist_id = any(@old::bigint[]);

-- name: RedirectsMoveAliases :exec
insert into title_aliases (kind, artist_id, title_key, title, item_id) select kind, @id::bigint, title_key, title, item_id from title_aliases
where kind = @kind::text and artist_id = any(@old::bigint[]) order by artist_id, title_key on conflict do nothing;

-- name: RedirectsDropAliases :exec
delete from title_aliases where kind = @kind and artist_id = any(@old::bigint[]);

-- name: RedirectsRetryTracks :exec
-- The right name may find what the other did not.
update tracks set enrich_after = now() where artist_id = @id and enrich_state = 'no_match';

-- name: RedirectsRecordArtistLoves :exec
insert into joined_loves (user_id, artist_id, kind, title, loved_at) select user_id, item_id, kind, '', loved_at from loves where kind = 'artists' and item_id = any(@old::bigint[]) on conflict do nothing;

-- name: RedirectsDropTaste :exec
delete from user_artist_taste where artist_id = any(@old::bigint[]);

-- name: RedirectsDropGenres :exec
delete from artist_genres where artist_id = any(@old::bigint[]);

-- name: RedirectsRuled :many
-- The users with a rule that names one of the artists.
select distinct user_id from (select user_id from corrections where text_key(from_artist) in (select text_key(n) from unnest(@names::text[]) as n)
  or text_key(to_artist) in (select text_key(n) from unnest(@names::text[]) as n)) r;

-- name: RedirectsName :one
select name from artists where id = @id and redirect_id is null;

-- name: RedirectsLeadAliases :exec
update title_aliases a set item_id = m.new from (select unnest(@old::bigint[]) as old, unnest(@new::bigint[]) as new) m where a.kind = @kind and a.item_id = m.old;

-- name: RedirectsMovePictures :exec
insert into item_pictures (kind, item_id, image) select distinct on (m.new) p.kind, m.new, p.image from item_pictures p join (select unnest(@old::bigint[]) as old, unnest(@new::bigint[]) as new) m
on m.old = p.item_id where p.kind = @kind order by m.new, m.old on conflict do nothing;

-- name: RedirectsDropPictures :exec
delete from item_pictures where kind = @kind and item_id = any(@old::bigint[]);

-- name: RedirectsHoldPrivacy :exec
select pg_advisory_xact_lock_shared(72179);

-- name: RedirectsDropRecommendations :exec
delete from recommendations where (kind = 'artists' and item_id = any(@artists::bigint[])) or (kind = 'tracks' and item_id = any(@tracks::bigint[]));

-- name: RedirectsToSettle :many
select distinct c.user_id from artists a join corrections c on text_key(c.from_artist) = a.name_key
where a.name_key = text_key(@name::text) and exists(select 1 from artists o where o.redirect_id = a.id);

-- name: RedirectsOf :one
select redirect_id::bigint from artists where id = @id and redirect_id is not null;

-- name: RedirectsHoldJoinedUsers :exec
with held as (select id from users where id in (
  select s.user_id from joined_plays j join scrobbles s on s.id = j.scrobble_id where j.artist_id = @id::bigint union select user_id from joined_loves where artist_id = @id::bigint
) order by id for no key update)
update users u set taste_dirty = true from held where u.id = held.id;

-- name: RedirectsUndo :exec
-- Looked up again for the genres.
update artists set redirect_id = null, kept_apart = true, enrich_state = case when mbid is null then 'waiting' else 'pending' end, enrich_after = now() where id = @id;

-- name: RedirectsRestoreTracks :exec
insert into tracks (artist_id, title, title_key) select distinct on (text_key(title)) @id::bigint, title, text_key(title) from (
  select title from joined_plays where artist_id = @id::bigint and kind = 'tracks'
  union all select title from joined_loves where artist_id = @id::bigint and kind = 'tracks') x order by text_key(title) on conflict do nothing;

-- name: RedirectsRuledTracks :many
-- A user's own rules may have renamed them on arrival, and an admin may have changed the title since.
select distinct s.user_id, j.title, o.id from joined_plays j join scrobbles s on s.id = j.scrobble_id
join tracks o on o.artist_id = @other::bigint and (o.title_key = text_key(j.title) or o.id = (select ta.item_id from title_aliases ta where ta.kind = 'tracks' and ta.artist_id = @other::bigint and ta.title_key = text_key(j.title)))
where j.artist_id = @id::bigint and j.kind = 'tracks' and exists(select 1 from corrections c where c.user_id = s.user_id);

-- name: RedirectsReturnRuledTracks :exec
update scrobbles s set track_id = n.id from joined_plays j join tracks n on n.artist_id = @id::bigint and n.title_key = text_key(j.title)
where j.artist_id = @id::bigint and j.kind = 'tracks' and j.title = @title and s.id = j.scrobble_id and s.user_id = @user_id and s.track_id = @now::bigint;

-- name: RedirectsReturnTracks :exec
-- Not those that their user has moved elsewhere since. An admin may have changed the title since.
update scrobbles s set track_id = n.id from joined_plays j join tracks n on n.artist_id = @id::bigint and n.title_key = text_key(j.title)
join tracks o on o.artist_id = @other::bigint and (o.title_key = n.title_key or o.id = (select ta.item_id from title_aliases ta where ta.kind = 'tracks' and ta.artist_id = @other::bigint and ta.title_key = n.title_key))
where j.artist_id = @id::bigint and j.kind = 'tracks' and s.id = j.scrobble_id and s.track_id = o.id;

-- name: RedirectsReturnTrackLoves :exec
insert into loves (user_id, kind, item_id, loved_at) select j.user_id, j.kind, n.id, j.loved_at from joined_loves j join tracks n
on n.artist_id = @id::bigint and n.title_key = text_key(j.title) where j.artist_id = @id::bigint and j.kind = 'tracks' on conflict do nothing;

-- name: RedirectsRestoreAlbums :exec
insert into albums (artist_id, title, title_key) select distinct on (text_key(title)) @id::bigint, title, text_key(title) from (
  select title from joined_plays where artist_id = @id::bigint and kind = 'albums'
  union all select title from joined_loves where artist_id = @id::bigint and kind = 'albums') x order by text_key(title) on conflict do nothing;

-- name: RedirectsRuledAlbums :many
-- A user's own rules may have renamed them on arrival, and an admin may have changed the title since.
select distinct s.user_id, j.title, o.id from joined_plays j join scrobbles s on s.id = j.scrobble_id
join albums o on o.artist_id = @other::bigint and (o.title_key = text_key(j.title) or o.id = (select ta.item_id from title_aliases ta where ta.kind = 'albums' and ta.artist_id = @other::bigint and ta.title_key = text_key(j.title)))
where j.artist_id = @id::bigint and j.kind = 'albums' and exists(select 1 from corrections c where c.user_id = s.user_id);

-- name: RedirectsReturnRuledAlbums :exec
update scrobbles s set album_id = n.id from joined_plays j join albums n on n.artist_id = @id::bigint and n.title_key = text_key(j.title)
where j.artist_id = @id::bigint and j.kind = 'albums' and j.title = @title and s.id = j.scrobble_id and s.user_id = @user_id and s.album_id = @now::bigint;

-- name: RedirectsReturnAlbums :exec
-- Not those that their user has moved elsewhere since. An admin may have changed the title since.
update scrobbles s set album_id = n.id from joined_plays j join albums n on n.artist_id = @id::bigint and n.title_key = text_key(j.title)
join albums o on o.artist_id = @other::bigint and (o.title_key = n.title_key or o.id = (select ta.item_id from title_aliases ta where ta.kind = 'albums' and ta.artist_id = @other::bigint and ta.title_key = n.title_key))
where j.artist_id = @id::bigint and j.kind = 'albums' and s.id = j.scrobble_id and s.album_id = o.id;

-- name: RedirectsReturnAlbumLoves :exec
insert into loves (user_id, kind, item_id, loved_at) select j.user_id, j.kind, n.id, j.loved_at from joined_loves j join albums n
on n.artist_id = @id::bigint and n.title_key = text_key(j.title) where j.artist_id = @id::bigint and j.kind = 'albums' on conflict do nothing;

-- name: RedirectsReturnArtistLoves :exec
insert into loves (user_id, kind, item_id, loved_at) select user_id, kind, artist_id, loved_at from joined_loves where artist_id = @id and kind = 'artists' on conflict do nothing;

-- name: RedirectsForgetPlays :exec
delete from joined_plays where artist_id = @id;

-- name: RedirectsForgetLoves :exec
delete from joined_loves where artist_id = @id;
