-- name: EnrichMatchKeys :many
select match_key(u.name)::text as key from unnest(@names::text[]) with ordinality as u(name, n) order by u.n;

-- name: EnrichGenresFresh :one
select exists(select 1 from sync_state where key = 'genres' and done_at > now() - interval '30 days');

-- name: EnrichStoreGenrePage :exec
insert into genres (name, mbid) select u.name, u.mbid::uuid from (select unnest(@names::text[]) as name, unnest(@mbids::text[]) as mbid) u on conflict do nothing;

-- name: EnrichGenresDone :exec
insert into sync_state (key, done_at) values ('genres', now()) on conflict (key) do update set done_at = now();

-- name: EnrichDueGenres :many
select g.id, g.name from genres g
join track_genres tg on tg.genre_id = g.id
join scrobbles s on s.track_id = tg.track_id
where g.seeded_at is null or g.seeded_at < now() - interval '90 days'
group by g.id order by count(*) desc, g.id limit 60;

-- name: EnrichSeedArtist :one
insert into artists (name, name_key, mbid, country, enrich_state) values (@name::text, text_key(@name::text), @mbid::uuid, sqlc.narg(country)::text,
  -- Here under another name already: the lookup of this one joins them.
  case when exists(select 1 from artists where mbid = @mbid::uuid) then 'pending' else 'done' end)
on conflict (name_key) do nothing returning id;

-- name: EnrichSeedArtistGenres :exec
insert into artist_genres
select @artist_id::bigint, g.id, v.votes from (select unnest(@names::text[]) as name, unnest(@votes::int[]) as votes) v
join genres g on g.name = v.name order by v.votes desc, v.name limit 10
on conflict do nothing;

-- name: EnrichGenreSeeded :exec
update genres set seeded_at = now() where id = @id;

-- name: EnrichDueTrack :one
select t.id, t.title, a.id as artist_id, a.name as artist,
  (select null::int where false union all select (select mode() within group (order by s.duration_ms) from scrobbles s where s.track_id = t.id)::int) as duration_ms,
  t.mbid::varchar as mbid, (select null::bigint where false union all select al.id) as album_id, al.title::varchar as album
from tracks t
join artists a on a.id = t.artist_id
left join lateral (
  select al.id, al.title from scrobbles s join albums al on al.id = s.album_id
  where s.track_id = t.id limit 1) al on true
where t.enrich_state in ('pending', 'no_match') and t.enrich_after <= now()
order by t.enrich_after limit 1;

-- name: EnrichPutOffTrack :exec
update tracks set enrich_after = now() + least(interval '5 seconds' * power(2, least(enrich_attempts, 20)), interval '24 hours'), enrich_attempts = enrich_attempts + 1 where id = @id;

-- name: EnrichLockCatalog :exec
select pg_advisory_xact_lock_shared(72181);

-- name: EnrichTrackListeners :exec
with held as (select users.id from users where users.id in (select user_id from scrobbles where track_id = @track_id union select user_id from loves where kind = 'tracks' and item_id = @track_id) order by users.id for no key update)
update users u set taste_dirty = true from held where u.id = held.id;

-- name: EnrichHoldTrack :execrows
select 1 from tracks where id = @id and enrich_state <> 'fixed' for update;

-- name: EnrichTrackNoMatch :exec
update tracks set enrich_state = 'no_match', mbid = null, duration_ms = null, release_year = null, enrich_attempts = 0, enrich_after = now() + interval '90 days' where id = @id;

-- name: EnrichClearTrackGenres :exec
delete from track_genres where track_id = @track_id;

-- name: EnrichUnmatchedTrackGenres :exec
insert into track_genres select @track_id::bigint, genre_id, votes from artist_genres where artist_id = @artist_id on conflict do nothing;

-- name: EnrichStoreTrack :exec
update tracks set mbid = @mbid::uuid, duration_ms = sqlc.narg(duration_ms)::int, release_year = sqlc.narg(release_year)::smallint,
  enrich_state = 'done', enrich_attempts = 0 where id = @id;

-- name: EnrichStoreAlbum :exec
update albums set mbid = @mbid::uuid, release_year = coalesce(sqlc.narg(release_year)::smallint, release_year) where id = @id and not fixed;

-- name: EnrichNameArtist :exec
update artists set mbid = @mbid::uuid, enrich_state = 'pending', enrich_after = now()
where id = @id and enrich_state in ('waiting', 'no_match');

-- name: EnrichTrackGenresOfArtist :exec
insert into track_genres select @track_id::bigint, genre_id, votes from artist_genres where artist_id = @artist_id;

-- name: EnrichDueArtist :one
select id, mbid::text as mbid from artists
where enrich_state in ('pending', 'no_match') and enrich_after <= now() and mbid is not null
order by enrich_after limit 1;

-- name: EnrichArtistNoMatch :exec
update artists set enrich_state = 'no_match', enrich_after = now() + interval '90 days' where id = @id and enrich_state <> 'fixed';

-- name: EnrichPutOffArtist :exec
update artists set enrich_after = now() + least(interval '5 seconds' * power(2, least(enrich_attempts, 20)), interval '24 hours'), enrich_attempts = enrich_attempts + 1 where id = @id;

-- name: EnrichArtistMbid :exec
update artists set mbid = @mbid::uuid where id = @id and mbid <> @mbid::uuid and enrich_state <> 'fixed';

-- name: EnrichArtistListeners :exec
with held as (select users.id from users where users.id in (
  select s.user_id from scrobbles s join tracks t on t.id = s.track_id where t.artist_id = @artist_id
  union select user_id from loves where kind = 'artists' and item_id = @artist_id
  union select l.user_id from loves l join albums al on al.id = l.item_id where l.kind = 'albums' and al.artist_id = @artist_id
  union select l.user_id from loves l join tracks t on t.id = l.item_id where l.kind = 'tracks' and t.artist_id = @artist_id
) order by users.id for no key update)
update users u set taste_dirty = true from held where u.id = held.id;

-- name: EnrichStoreArtist :execrows
update artists set country = sqlc.narg(country)::text, enrich_state = 'done', enrich_attempts = 0 where id = @id and enrich_state <> 'fixed';

-- name: EnrichClearArtistGenres :exec
delete from artist_genres where artist_id = @artist_id;

-- name: EnrichSpreadArtistGenres :exec
insert into track_genres
select t.id, ag.genre_id, ag.votes from tracks t join artist_genres ag on ag.artist_id = t.artist_id
where t.artist_id = @artist_id and not exists (select 1 from track_genres tg where tg.track_id = t.id);

-- name: EnrichNewGenres :exec
insert into genres (name) select unnest(@names::text[]) on conflict do nothing;

-- name: EnrichStoreTrackGenres :exec
insert into track_genres
select @id::bigint, g.id, v.votes from (select unnest(@names::text[]) as name, unnest(@votes::int[]) as votes) v
join genres g on g.name = v.name order by v.votes desc, v.name limit 10
on conflict do nothing;

-- name: EnrichStoreArtistGenres :exec
insert into artist_genres
select @id::bigint, g.id, v.votes from (select unnest(@names::text[]) as name, unnest(@votes::int[]) as votes) v
join genres g on g.name = v.name order by v.votes desc, v.name limit 10
on conflict do nothing;
