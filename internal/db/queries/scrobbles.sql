-- name: ScrobblesFind :many
-- The rows of each play that go by its very names, in order, or 0: catalog.Resolve finds the others. An empty album
-- or album artist is none. `limit 1` keeps the planner from reading whole tables to join them, and `(select ...)` hides
-- how many plays there are: a plan that knows it looks cheaper than the kept one, and is made anew each time.
select coalesce(a.id, 0)::bigint as artist_id, coalesce(case when i.album = '' or i.album_artist = '' then a.id else o.id end, 0)::bigint as owner_id,
  coalesce(al.id, 0)::bigint as album_id, coalesce(t.id, 0)::bigint as track_id, (t.mbid is not null)::bool as has_mbid
from rows from (unnest((select @artists::text[])), unnest((select @titles::text[])), unnest((select @albums::text[])), unnest((select @album_artists::text[]))) with ordinality as i(artist, title, album, album_artist, n)
left join lateral (select coalesce(redirect_id, id) as id from artists where name_key = text_key(i.artist) limit 1) a on true
left join lateral (select coalesce(redirect_id, id) as id from artists where i.album_artist <> '' and name_key = text_key(i.album_artist) limit 1) o on true
left join lateral (select id from albums where i.album <> '' and artist_id = (case i.album_artist when '' then a.id else o.id end) and title_key = text_key(i.album) limit 1) al on true
left join lateral (select id, mbid from tracks where artist_id = a.id and title_key = text_key(i.title) limit 1) t on true
order by i.n;

-- name: ScrobblesInsert :many
-- Answers with the new ones. 0 and an empty text are none. No play lasts longer than a day, which spares reading
-- every play of the track, and `limit 1` planning a join. `(select ...)` is as in ScrobblesFind.
-- A player that was offline sends its plays after a connected account did. As in connections,
-- the same one may have begun up to half a minute before the end.
insert into scrobbles (user_id, track_id, album_id, listened_at, duration_ms, played_ms, client, source)
select @user_id::bigint, i.track_id, nullif(i.album_id, 0), to_timestamp(i.at), nullif(i.duration_ms, 0), nullif(i.played_ms, 0), nullif(i.client, ''), @source::text
from rows from (unnest((select @track_ids::bigint[])), unnest((select @album_ids::bigint[])), unnest((select @listened_at::bigint[])), unnest((select @duration_ms::int[])),
  unnest((select @played_ms::int[])), unnest((select @clients::text[])), unnest((select @slack_s::int[])), unnest((select @slack_after_s::int[])))
  with ordinality as i(track_id, album_id, at, duration_ms, played_ms, client, slack, slack_after, n)
where (select 1 from scrobbles s where s.user_id = @user_id::bigint and s.track_id = i.track_id
  and s.listened_at between to_timestamp(i.at - 86400) and to_timestamp(i.at + 86400)
  and (i.slack <> 0 and s.listened_at between to_timestamp(i.at - i.slack) and to_timestamp(i.at + i.slack_after)
    or @source::text <> 'connection' and s.source = 'connection'
      and i.at - extract(epoch from s.listened_at) between s.duration_ms / -2000.0
        and (coalesce(s.played_ms, s.duration_ms) - least(30000, coalesce(s.played_ms, s.duration_ms) / 2)) / 1000.0) limit 1) is null
order by i.n
on conflict (user_id, track_id, listened_at) do nothing
returning track_id, extract(epoch from listened_at)::bigint as listened_at;

-- name: ScrobblesNames :one
select a.name as artist, t.title, al.title as album, (case when al.artist_id <> a.id then aa.name end)::varchar as album_artist
from scrobbles s join tracks t on t.id = s.track_id join artists a on a.id = t.artist_id
left join albums al on al.id = s.album_id left join artists aa on aa.id = al.artist_id
where s.id = @id and s.user_id = @user_id;

-- name: ScrobblesTaken :execrows
select 1 from scrobbles s join scrobbles o using (user_id, listened_at) where s.id = @id and o.id <> s.id and o.user_id = @user_id and o.track_id = @track_id;

-- name: ScrobblesRename :execrows
update scrobbles set track_id = @track_id, album_id = sqlc.narg('album_id') where id = @id and user_id = @user_id;

-- name: ScrobblesTouchUser :exec
-- Same order as a new play: the user row first.
update users set taste_dirty = true where id = @user_id;

-- name: ScrobblesDelete :execrows
delete from scrobbles s using tracks t where t.id = s.track_id and s.user_id = @user_id
  and (sqlc.narg('ids')::bigint[] is null or s.id = any(sqlc.narg('ids')::bigint[]))
  and (sqlc.narg('artist')::bigint is null or t.artist_id = sqlc.narg('artist')::bigint) and (sqlc.narg('album')::bigint is null or s.album_id = sqlc.narg('album')::bigint) and (sqlc.narg('track')::bigint is null or s.track_id = sqlc.narg('track')::bigint)
  and (sqlc.narg('since')::bigint is null or s.listened_at >= to_timestamp(sqlc.narg('since')::bigint)) and (sqlc.narg('until')::bigint is null or s.listened_at < to_timestamp(sqlc.narg('until')::bigint))
  and (sqlc.narg('source')::text is null or s.source = sqlc.narg('source')::text);

-- name: ScrobblesSetNowPlaying :execrows
-- The locks of CorrectionsLock, but the history stays as it is, so the user's row is only held. Nothing is
-- stored when the rules changed or an artist was joined to another.
with u as materialized (select users.id from users where users.id = @user_id and corrections_version = @version for share),
held as materialized (select redirect_id from artists where artists.id = any((select @artists::bigint[])::bigint[]) and exists(select 1 from u) order by artists.id for key share)
insert into now_playing (user_id, track_id, album_id, client, started_at, expires_at)
select u.id, @track_id::bigint, sqlc.narg('album_id')::bigint, sqlc.narg('client')::text, now(), now() + sqlc.arg(lifetime_ms)::int * interval '1 millisecond'
from u where not exists(select 1 from held where redirect_id is not null)
on conflict (user_id) do update set track_id = excluded.track_id, album_id = excluded.album_id,
  client = excluded.client, started_at = excluded.started_at, expires_at = excluded.expires_at;

-- name: ScrobblesClearNowPlaying :exec
delete from now_playing where user_id = @user_id;
