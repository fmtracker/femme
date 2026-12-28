-- name: ScrobblesInsert :execrows
-- A player that was offline sends its plays after a connected account did. As in connections,
-- the same one may have begun up to half a minute before the end.
insert into scrobbles (user_id, track_id, album_id, listened_at, duration_ms, played_ms, client, source)
select sqlc.arg(user_id)::bigint, sqlc.arg(track_id)::bigint, sqlc.narg('album_id')::bigint, to_timestamp(sqlc.arg(listened_at)::bigint), sqlc.narg('duration_ms')::int, sqlc.narg('played_ms')::int, sqlc.narg('client')::text, sqlc.arg(source)::text
where (sqlc.arg(slack_s)::int = 0 or not exists(select 1 from scrobbles s where s.user_id = sqlc.arg(user_id)::bigint and s.track_id = sqlc.arg(track_id)::bigint
  and s.listened_at between to_timestamp(sqlc.arg(listened_at)::bigint - sqlc.arg(slack_s)::int) and to_timestamp(sqlc.arg(listened_at)::bigint + sqlc.arg(slack_after_s)::int)))
and (sqlc.arg(source)::text = 'connection' or not exists(select 1 from scrobbles s where s.user_id = sqlc.arg(user_id)::bigint and s.track_id = sqlc.arg(track_id)::bigint and s.source = 'connection'
  and sqlc.arg(listened_at)::bigint - extract(epoch from s.listened_at) between s.duration_ms / -2000.0
    and (coalesce(s.played_ms, s.duration_ms) - least(30000, coalesce(s.played_ms, s.duration_ms) / 2)) / 1000.0))
on conflict (user_id, track_id, listened_at) do nothing;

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

-- name: ScrobblesHoldUser :execrows
select 1 from users where id = @user_id and corrections_version = @version for share;

-- name: ScrobblesSetNowPlaying :exec
insert into now_playing (user_id, track_id, album_id, client, started_at, expires_at)
values (@user_id, @track_id, sqlc.narg('album_id'), sqlc.narg('client'), now(), now() + sqlc.arg(lifetime_ms)::int * interval '1 millisecond')
on conflict (user_id) do update set track_id = excluded.track_id, album_id = excluded.album_id,
  client = excluded.client, started_at = excluded.started_at, expires_at = excluded.expires_at;

-- name: ScrobblesClearNowPlaying :exec
delete from now_playing where user_id = @user_id;
