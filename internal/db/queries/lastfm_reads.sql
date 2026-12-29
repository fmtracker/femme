-- name: LastfmReadsTotals :one
select count(*)::text as plays, count(distinct t.artist_id)::text as artists, count(distinct s.album_id)::text as albums, count(distinct s.track_id)::text as tracks,
  to_char(to_timestamp(@created_at::bigint) at time zone 'UTC', 'YYYY-MM-DD HH24:MI')::text as registered
from scrobbles s join tracks t on t.id = s.track_id where s.user_id = @user_id;

-- name: LastfmReadsPlaying :many
select a.id as artist_id, a.name as artist, coalesce(a.mbid::text, '')::text as artist_mbid, t.id as track_id, t.title, coalesce(t.mbid::text, '')::text as track_mbid, al.id as album_id, coalesce(al.title, '')::text as album,
  exists(select 1 from loves l where l.user_id = s.user_id and l.kind = 'tracks' and l.item_id = s.track_id)::int::text as loved,
  (select c.key from covers c where c.user_id = s.user_id and c.track_id = s.track_id)::varchar as cover,
  null::varchar as uts, null::varchar as date
from now_playing s join tracks t on t.id = s.track_id join artists a on a.id = t.artist_id left join albums al on al.id = s.album_id
where s.user_id = @user_id and s.expires_at > now() and (sqlc.narg('to')::bigint is null or to_timestamp(sqlc.narg('to')::bigint) > now())
  and (@own::boolean or not exists(select 1 from users where users.id = @user_id and users.widget_hidden));

-- name: LastfmReadsPlayed :many
-- The page is cut before the joins, so deep pages stay cheap.
select a.id as artist_id, a.name as artist, coalesce(a.mbid::text, '')::text as artist_mbid, t.id as track_id, t.title, coalesce(t.mbid::text, '')::text as track_mbid, al.id as album_id, coalesce(al.title, '')::text as album,
  exists(select 1 from loves l where l.user_id = s.user_id and l.kind = 'tracks' and l.item_id = s.track_id)::int::text as loved,
  (select c.key from covers c where c.user_id = s.user_id and c.track_id = s.track_id)::varchar as cover,
  floor(extract(epoch from s.listened_at))::bigint::varchar as uts, to_char(s.listened_at at time zone 'UTC', 'DD Mon YYYY, HH24:MI')::varchar as date
from (select * from scrobbles s where s.user_id = @user_id
  and s.listened_at >= coalesce(to_timestamp(sqlc.narg('from')::bigint), '-infinity')
  and s.listened_at < coalesce(to_timestamp(sqlc.narg('to')::bigint), 'infinity')
  order by s.listened_at desc, s.id desc limit sqlc.arg('limit')::bigint offset sqlc.arg('offset')::bigint) s join tracks t on t.id = s.track_id join artists a on a.id = t.artist_id left join albums al on al.id = s.album_id
order by s.listened_at desc, s.id desc;

-- name: LastfmReadsCountPlayed :one
select count(*) from scrobbles s where s.user_id = @user_id
  and s.listened_at >= coalesce(to_timestamp(sqlc.narg('from')::bigint), '-infinity')
  and s.listened_at < coalesce(to_timestamp(sqlc.narg('to')::bigint), 'infinity');

-- name: LastfmReadsCountLoved :one
select count(*) from loves where user_id = @user_id and kind = 'tracks';

-- name: LastfmReadsLoved :many
select t.id, t.title, coalesce(t.mbid::text, '')::text as mbid, a.id as artist_id, a.name as artist, coalesce(a.mbid::text, '')::text as artist_mbid,
  floor(extract(epoch from l.loved_at))::bigint::text as uts, to_char(l.loved_at at time zone 'UTC', 'DD Mon YYYY, HH24:MI')::text as date
from loves l join tracks t on t.id = l.item_id join artists a on a.id = t.artist_id
where l.user_id = @user_id and l.kind = 'tracks' order by l.loved_at desc, l.item_id desc limit sqlc.arg('limit')::bigint offset sqlc.arg('offset')::bigint;

-- name: LastfmReadsCountArtists :one
with p as (select t.artist_id as id, count(*) as plays from scrobbles s join tracks t on t.id = s.track_id
  where s.user_id = @user_id and t.artist_id is not null and s.listened_at >= coalesce(now() - sqlc.narg('since')::text::interval, '-infinity') group by 1)
select count(*) from p;

-- name: LastfmReadsTopArtists :many
with p as (select t.artist_id as id, count(*) as plays from scrobbles s join tracks t on t.id = s.track_id
  where s.user_id = @user_id and t.artist_id is not null and s.listened_at >= coalesce(now() - sqlc.narg('since')::text::interval, '-infinity') group by 1)
select a.id, a.name, coalesce(a.mbid::text, '')::text as mbid, p.plays::text as plays, a.id as artist_id, a.name as artist, coalesce(a.mbid::text, '')::text as artist_mbid
from p join artists a on a.id = p.id order by p.plays desc, a.name_key
limit sqlc.arg('limit')::bigint offset sqlc.arg('offset')::bigint;

-- name: LastfmReadsCountAlbums :one
with p as (select s.album_id as id, count(*) as plays from scrobbles s join tracks t on t.id = s.track_id
  where s.user_id = @user_id and s.album_id is not null and s.listened_at >= coalesce(now() - sqlc.narg('since')::text::interval, '-infinity') group by 1)
select count(*) from p;

-- name: LastfmReadsTopAlbums :many
with p as (select s.album_id as id, count(*) as plays from scrobbles s join tracks t on t.id = s.track_id
  where s.user_id = @user_id and s.album_id is not null and s.listened_at >= coalesce(now() - sqlc.narg('since')::text::interval, '-infinity') group by 1)
select x.id, x.title as name, ''::text as mbid, p.plays::text as plays, a.id as artist_id, a.name as artist, coalesce(a.mbid::text, '')::text as artist_mbid
from p join albums x on x.id = p.id join artists a on a.id = x.artist_id order by p.plays desc, x.title_key, x.id
limit sqlc.arg('limit')::bigint offset sqlc.arg('offset')::bigint;

-- name: LastfmReadsCountTracks :one
with p as (select s.track_id as id, count(*) as plays from scrobbles s join tracks t on t.id = s.track_id
  where s.user_id = @user_id and s.track_id is not null and s.listened_at >= coalesce(now() - sqlc.narg('since')::text::interval, '-infinity') group by 1)
select count(*) from p;

-- name: LastfmReadsTopTracks :many
with p as (select s.track_id as id, count(*) as plays from scrobbles s join tracks t on t.id = s.track_id
  where s.user_id = @user_id and s.track_id is not null and s.listened_at >= coalesce(now() - sqlc.narg('since')::text::interval, '-infinity') group by 1)
select x.id, x.title as name, coalesce(x.mbid::text, '')::text as mbid, p.plays::text as plays, a.id as artist_id, a.name as artist, coalesce(a.mbid::text, '')::text as artist_mbid
from p join tracks x on x.id = p.id join artists a on a.id = x.artist_id order by p.plays desc, x.title_key, x.id
limit sqlc.arg('limit')::bigint offset sqlc.arg('offset')::bigint;

-- name: LastfmReadsArtistPlays :one
select (count(*) filter (where not u.is_private))::text as playcount, (count(distinct s.user_id) filter (where not u.is_private))::text as listeners,
  (case when sqlc.narg('user_id')::bigint is not null then count(*) filter (where s.user_id = sqlc.narg('user_id')::bigint) end)::varchar as userplaycount
from scrobbles s join users u on u.id = s.user_id join tracks t on t.id = s.track_id where t.artist_id = @id;

-- name: LastfmReadsAlbumPlays :one
select (count(*) filter (where not u.is_private))::text as playcount, (count(distinct s.user_id) filter (where not u.is_private))::text as listeners,
  (case when sqlc.narg('user_id')::bigint is not null then count(*) filter (where s.user_id = sqlc.narg('user_id')::bigint) end)::varchar as userplaycount
from scrobbles s join users u on u.id = s.user_id where s.album_id = @id::bigint;

-- name: LastfmReadsTrackPlays :one
select (count(*) filter (where not u.is_private))::text as playcount, (count(distinct s.user_id) filter (where not u.is_private))::text as listeners,
  (case when sqlc.narg('user_id')::bigint is not null then count(*) filter (where s.user_id = sqlc.narg('user_id')::bigint) end)::varchar as userplaycount
from scrobbles s join users u on u.id = s.user_id where s.track_id = @id;

-- name: LastfmReadsArtistGenres :many
select g.id, g.name from artist_genres x join genres g on g.id = x.genre_id where x.artist_id = @id order by x.votes desc, g.name limit 5;

-- name: LastfmReadsTrackGenres :many
select g.id, g.name from track_genres x join genres g on g.id = x.genre_id where x.track_id = @id order by x.votes desc, g.name limit 5;

-- name: LastfmReadsAlbumGenres :many
select g.id, g.name from track_genres x join genres g on g.id = x.genre_id where x.track_id in (select s.track_id from scrobbles s where s.album_id = @id::bigint)
group by g.id order by sum(x.votes) desc, g.name limit 5;

-- name: LastfmReadsArtist :one
select name, coalesce(mbid::text, '')::text as mbid from artists where id = @id;

-- name: LastfmReadsAlbum :one
select al.title, a.id as artist_id, a.name as artist from albums al join artists a on a.id = al.artist_id where al.id = @id;

-- name: LastfmReadsTrack :one
select t.title, coalesce(t.mbid::text, '')::text as mbid, coalesce(t.duration_ms, 0)::text as duration_ms, a.id as artist_id, a.name as artist, coalesce(a.mbid::text, '')::text as artist_mbid
from tracks t join artists a on a.id = t.artist_id where t.id = @id;

-- name: LastfmReadsAlbumOfTrack :one
-- The one public users play it from most.
select al.id, al.title, a.id as artist_id, a.name as artist
from (select s.album_id from scrobbles s join users u on u.id = s.user_id where s.track_id = @id and s.album_id is not null
  group by s.album_id order by count(*) filter (where not u.is_private) desc, s.album_id limit 1) s
join albums al on al.id = s.album_id join artists a on a.id = al.artist_id;

-- name: LastfmReadsLovedBy :one
select exists(select 1 from loves l join users u on u.id = l.user_id
  where u.username_key = lower(@username::text) and l.kind = 'tracks' and l.item_id = @id
    and (u.id = sqlc.narg('viewer') or not coalesce(u.layout @> '[{"type": "loved", "visibility": "me"}]', false)))::int::text as loved;
