-- Totals and listeners are over every public user. Private users are never named. Plays are counted per user first:
-- telling users apart among all plays means sorting them.

-- name: APICatalogYouArtist :one
select count(*) as plays,
  (select null::bigint where false union all select floor(extract(epoch from min(s.listened_at)))::bigint) as first_at,
  (select null::bigint where false union all select floor(extract(epoch from max(s.listened_at)))::bigint) as last_at,
  exists(select 1 from loves l where l.user_id = @user_id and l.kind = 'artists' and l.item_id = @id) as loved
from scrobbles s join tracks t on t.id = s.track_id where t.artist_id = @id::bigint and s.user_id = @user_id;

-- name: APICatalogHasArtist :execrows
select id from artists where id = @id;

-- name: APICatalogListenedArtist :one
select coalesce(sum(p.plays), 0)::bigint as plays, count(*) as listeners from (select s.user_id, count(*) as plays from tracks t join scrobbles s on s.track_id = t.id where t.artist_id = @id::bigint group by s.user_id) p
join users u on u.id = p.user_id and not u.is_private;

-- name: APICatalogListenersArtist :many
select u.username, u.display_name, (select '/v1/art/profiles/' || i.key from profile_images i where i.user_id = u.id and i.kind = 'avatar')::varchar as avatar, p.plays from (select s.user_id, count(*) as plays from tracks t join scrobbles s on s.track_id = t.id where t.artist_id = @id::bigint group by s.user_id) p
join users u on u.id = p.user_id and not u.is_private order by p.plays desc, u.username_key limit sqlc.arg('limit')::bigint;

-- name: APICatalogActivityArtist :many
-- The last twelve calendar months in UTC, the running one included, also those without plays.
with months as (select generate_series(date_trunc('month', now() at time zone 'UTC') - interval '11 months', date_trunc('month', now() at time zone 'UTC'), interval '1 month') as month),
played as (select date_trunc('month', s.listened_at at time zone 'UTC') as month, count(*) as plays from tracks t join scrobbles s on s.track_id = t.id join users u on u.id = s.user_id and not u.is_private
  where t.artist_id = @id::bigint and s.listened_at >= (select min(m.month) at time zone 'UTC' from months m) group by 1)
select to_char(m.month, 'YYYY-MM')::text as bucket, coalesce(p.plays, 0)::bigint as plays from months m left join played p on p.month = m.month order by m.month;

-- name: APICatalogYouAlbum :one
select count(*) as plays,
  (select null::bigint where false union all select floor(extract(epoch from min(s.listened_at)))::bigint) as first_at,
  (select null::bigint where false union all select floor(extract(epoch from max(s.listened_at)))::bigint) as last_at,
  exists(select 1 from loves l where l.user_id = @user_id and l.kind = 'albums' and l.item_id = @id) as loved
from scrobbles s where s.album_id = @id::bigint and s.user_id = @user_id;

-- name: APICatalogHasAlbum :execrows
select id from albums where id = @id;

-- name: APICatalogListenedAlbum :one
select coalesce(sum(p.plays), 0)::bigint as plays, count(*) as listeners from (select user_id, count(*) as plays from scrobbles where album_id = @id::bigint group by user_id) p
join users u on u.id = p.user_id and not u.is_private;

-- name: APICatalogListenersAlbum :many
select u.username, u.display_name, (select '/v1/art/profiles/' || i.key from profile_images i where i.user_id = u.id and i.kind = 'avatar')::varchar as avatar, p.plays from (select user_id, count(*) as plays from scrobbles where album_id = @id::bigint group by user_id) p
join users u on u.id = p.user_id and not u.is_private order by p.plays desc, u.username_key limit sqlc.arg('limit')::bigint;

-- name: APICatalogActivityAlbum :many
with months as (select generate_series(date_trunc('month', now() at time zone 'UTC') - interval '11 months', date_trunc('month', now() at time zone 'UTC'), interval '1 month') as month),
played as (select date_trunc('month', s.listened_at at time zone 'UTC') as month, count(*) as plays from scrobbles s join users u on u.id = s.user_id and not u.is_private
  where s.album_id = @id::bigint and s.listened_at >= (select min(m.month) at time zone 'UTC' from months m) group by 1)
select to_char(m.month, 'YYYY-MM')::text as bucket, coalesce(p.plays, 0)::bigint as plays from months m left join played p on p.month = m.month order by m.month;

-- name: APICatalogYouTrack :one
select count(*) as plays,
  (select null::bigint where false union all select floor(extract(epoch from min(s.listened_at)))::bigint) as first_at,
  (select null::bigint where false union all select floor(extract(epoch from max(s.listened_at)))::bigint) as last_at,
  exists(select 1 from loves l where l.user_id = @user_id and l.kind = 'tracks' and l.item_id = @id) as loved
from scrobbles s where s.track_id = @id::bigint and s.user_id = @user_id;

-- name: APICatalogHasTrack :execrows
select id from tracks where id = @id;

-- name: APICatalogListenedTrack :one
select coalesce(sum(p.plays), 0)::bigint as plays, count(*) as listeners from (select user_id, count(*) as plays from scrobbles where track_id = @id::bigint group by user_id) p
join users u on u.id = p.user_id and not u.is_private;

-- name: APICatalogListenersTrack :many
select u.username, u.display_name, (select '/v1/art/profiles/' || i.key from profile_images i where i.user_id = u.id and i.kind = 'avatar')::varchar as avatar, p.plays from (select user_id, count(*) as plays from scrobbles where track_id = @id::bigint group by user_id) p
join users u on u.id = p.user_id and not u.is_private order by p.plays desc, u.username_key limit sqlc.arg('limit')::bigint;

-- name: APICatalogActivityTrack :many
with months as (select generate_series(date_trunc('month', now() at time zone 'UTC') - interval '11 months', date_trunc('month', now() at time zone 'UTC'), interval '1 month') as month),
played as (select date_trunc('month', s.listened_at at time zone 'UTC') as month, count(*) as plays from scrobbles s join users u on u.id = s.user_id and not u.is_private
  where s.track_id = @id::bigint and s.listened_at >= (select min(m.month) at time zone 'UTC' from months m) group by 1)
select to_char(m.month, 'YYYY-MM')::text as bucket, coalesce(p.plays, 0)::bigint as plays from months m left join played p on p.month = m.month order by m.month;

-- name: APICatalogArtist :one
select id, name, mbid::varchar as mbid, country::varchar as country from artists where id = @id;

-- name: APICatalogArtistGenres :many
select g.id, g.name, ag.votes::bigint as votes from artist_genres ag join genres g on g.id = ag.genre_id
where ag.artist_id = @id order by ag.votes desc, g.name;

-- name: APICatalogAlbum :one
select al.id, al.title, a.id as artist_id, a.name as artist, al.mbid::varchar as mbid, al.release_year
from albums al join artists a on a.id = al.artist_id where al.id = @id;

-- name: APICatalogAlbumGenres :many
-- Albums have no genres of their own: these are the votes of the tracks played from it. The offset keeps the
-- planner from reading the genres of every track when an album has many plays.
select g.id, g.name, sum(tg.votes)::bigint as votes from (select distinct track_id from scrobbles where album_id = @id::bigint) s
cross join lateral (select genre_id, votes from track_genres where track_id = s.track_id offset 0) tg join genres g on g.id = tg.genre_id
group by g.id order by 3 desc, g.name limit 10;

-- name: APICatalogTrack :one
select t.id, t.title, a.id as artist_id, a.name as artist, t.mbid::varchar as mbid, t.duration_ms, t.release_year
from tracks t join artists a on a.id = t.artist_id where t.id = @id;

-- name: APICatalogTrackAlbums :many
-- The album each track was played from most, which is also the one whose cover it has: see ArtTrack.
select distinct on (p.track_id) p.track_id, al.id, al.title from (
  select s.track_id, s.album_id, s.user_id, count(*) as plays from scrobbles s
  where s.track_id = any(@ids::bigint[]) and s.album_id is not null group by s.track_id, s.album_id, s.user_id
) p join users u on u.id = p.user_id and not u.is_private join albums al on al.id = p.album_id
group by p.track_id, al.id, al.title order by p.track_id, sum(p.plays) desc, al.id;

-- name: APICatalogTrackGenres :many
select g.id, g.name, tg.votes::bigint as votes from track_genres tg join genres g on g.id = tg.genre_id
where tg.track_id = @id order by tg.votes desc, g.name;

-- name: APICatalogTopTracks :many
with played as (select s.track_id, s.user_id, count(*) as plays from tracks t join scrobbles s on s.track_id = t.id where t.artist_id = @id group by s.track_id, s.user_id),
counted as (select p.track_id, sum(p.plays)::bigint as plays, count(*) as listeners from played p join users u on u.id = p.user_id and not u.is_private group by p.track_id)
select t.id, t.title as name, c.plays, c.listeners from counted c join tracks t on t.id = c.track_id order by 3 desc, t.title_key, t.id limit sqlc.arg('limit')::bigint offset sqlc.arg('offset')::bigint;

-- name: APICatalogTopAlbums :many
with played as (select s.album_id, s.user_id, count(*) as plays from albums al join scrobbles s on s.album_id = al.id where al.artist_id = @id group by s.album_id, s.user_id),
counted as (select p.album_id, sum(p.plays)::bigint as plays, count(*) as listeners from played p join users u on u.id = p.user_id and not u.is_private group by p.album_id)
select al.id, al.title as name, c.plays, c.listeners from counted c join albums al on al.id = c.album_id order by 3 desc, al.title_key, al.id limit sqlc.arg('limit')::bigint offset sqlc.arg('offset')::bigint;

-- name: APICatalogAlbumTracks :many
with played as (select track_id, user_id, count(*) as plays from scrobbles where album_id = @id::bigint group by track_id, user_id),
counted as (select p.track_id, sum(p.plays)::bigint as plays, count(*) as listeners from played p join users u on u.id = p.user_id and not u.is_private group by p.track_id)
select t.id, t.title, a.id as artist_id, a.name as artist, t.duration_ms, c.plays, c.listeners
from counted c join tracks t on t.id = c.track_id join artists a on a.id = t.artist_id order by 6 desc, t.title_key, t.id limit 200;
