-- name: CorrectionsLoad :one
select corrections_version as version, exists(select 1 from corrections where user_id = @user_id::bigint) as any from users where id = @user_id::bigint;

-- name: CorrectionsLock :one
-- The user's row first, then the artists. Only joining artists takes a lock that theirs meets. `(select ...)` is
-- as in ScrobblesFind.
with u as materialized (update users set taste_dirty = true where users.id = @user_id and corrections_version = @version returning 1)
select (exists(select 1 from u) and coalesce(bool_and(redirect_id is null), true))::bool
from (select redirect_id from artists where artists.id = any((select @artists::bigint[])::bigint[]) and exists(select 1 from u) order by artists.id for key share) held;

-- name: CorrectionsHoldArtist :one
select (redirect_id is null)::bool from artists where id = @id for key share;

-- name: CorrectionsHoldAlbumArtist :one
select (a.redirect_id is null)::bool from albums x join artists a on a.id = x.artist_id where x.id = @id for key share of a;

-- name: CorrectionsAlbumExists :execrows
select 1 from albums where id = @id;

-- name: CorrectionsHoldTrackArtist :one
select (a.redirect_id is null)::bool from tracks x join artists a on a.id = x.artist_id where x.id = @id for key share of a;

-- name: CorrectionsTrackExists :execrows
select 1 from tracks where id = @id;

-- name: CorrectionsShareRules :exec
select pg_advisory_lock_shared(72181);

-- name: CorrectionsUnshareRules :exec
select pg_advisory_unlock_shared(72181);

-- name: CorrectionsTakeTurn :exec
-- Makes this user's corrections and a write that keeps losing to them take turns. Two numbers, so
-- it never meets the locks of the worker.
select pg_advisory_lock_shared(72180, hashint8(@user_id::bigint));

-- name: CorrectionsEndTurn :exec
select pg_advisory_unlock_shared(72180, hashint8(@user_id::bigint));

-- name: CorrectionsAwaitTurns :exec
select pg_advisory_xact_lock(72180, hashint8(@user_id::bigint));

-- name: CorrectionsHoldRules :exec
select pg_advisory_xact_lock_shared(72181);

-- name: CorrectionsLockRules :exec
select pg_advisory_xact_lock(72181);

-- name: CorrectionsArtist :one
select a.id, a.name as artist from artists x join artists a on a.id = coalesce(x.redirect_id, x.id) where x.id = @id;

-- name: CorrectionsAlbum :one
select x.id, a.name as artist, x.title from albums x join artists a on a.id = x.artist_id where x.id = @id;

-- name: CorrectionsTrack :one
select x.id, a.name as artist, x.title from tracks x join artists a on a.id = x.artist_id where x.id = @id;

-- name: CorrectionsApply :many
-- For each play, in order. An empty album or album artist is none.
with i as materialized (select n, title, nullif(album, '') as album, artist_name(artist) as artist, artist_name(nullif(album_artist, '')) as album_artist
  from rows from (unnest(@artists::text[]), unnest(@titles::text[]), unnest(@albums::text[]), unnest(@album_artists::text[])) with ordinality as x(artist, title, album, album_artist, n)),
n as materialized (select i.n, i.title, i.album,
  coalesce((select ru.to_artist from corrections ru where ru.user_id = @user_id and ru.kind = 'artists' and text_key(ru.from_artist) = text_key(i.artist) and text_key(ru.from_title) = ''), i.artist) as artist,
  coalesce((select ru.to_artist from corrections ru where ru.user_id = @user_id and ru.kind = 'artists' and text_key(ru.from_artist) = text_key(i.album_artist) and text_key(ru.from_title) = ''), i.album_artist) as album_artist from i)
select coalesce(t.to_artist, n.artist)::text as artist, coalesce(t.to_title, n.title)::text as title, coalesce(al.to_title, n.album)::varchar as album, coalesce(al.to_artist, n.album_artist, n.artist)::varchar as album_artist
from n left join corrections t on t.user_id = @user_id and t.kind = 'tracks' and text_key(t.from_artist) = text_key(n.artist) and text_key(t.from_title) = text_key(n.title)
left join corrections al on al.user_id = @user_id and al.kind = 'albums' and text_key(al.from_artist) = text_key(coalesce(n.album_artist, n.artist)) and text_key(al.from_title) = text_key(n.album)
order by n.n;

-- name: CorrectionsTouch :exec
update users set corrections_version = corrections_version + 1 where id = @user_id;

-- name: CorrectionsRightNames :one
select artist_name(@old::text) as old, artist_name(@new::text) as new;

-- name: CorrectionsNewArtist :one
-- The new name may have been replaced before, unless by this very artist.
select @old::text as old, (case when text_key(r.name) <> text_key(@old::text) then r.name else @new::text end)::text as new, (text_key(@old::text) = text_key(@new::text))::bool as same
from (select (select ru.to_artist from corrections ru where ru.user_id = @user_id and ru.kind = 'artists' and text_key(ru.from_artist) = text_key(@new::text) and text_key(ru.from_title) = '') as name) r;

-- name: CorrectionsNewTitle :one
with n as (select coalesce((select ru.to_artist from corrections ru where ru.user_id = @user_id and ru.kind = 'artists' and text_key(ru.from_artist) = text_key(@old::text) and text_key(ru.from_title) = ''), @old::text) as old,
  coalesce((select ru.to_artist from corrections ru where ru.user_id = @user_id and ru.kind = 'artists' and text_key(ru.from_artist) = text_key(@new::text) and text_key(ru.from_title) = ''), @new::text) as new)
select n.old::text as old, n.new::text as new, (text_key(n.old) = text_key(n.new) and text_key(@old_title::text) = text_key(@new_title::text))::bool as same from n;

-- name: CorrectionsGoBack :exec
delete from corrections where user_id = @user_id and kind = @kind and text_key(from_artist) = text_key(@from_artist::text) and text_key(from_title) = text_key(@from_title::text)
  and text_key(to_artist) = text_key(@to_artist::text) and text_key(to_title) = text_key(@to_title::text);

-- name: CorrectionsStore :one
insert into corrections (user_id, kind, from_artist, from_title, to_artist, to_title)
select @user_id::bigint, @kind::text, @from_artist::text, @from_title::text, @to_artist::text, @to_title::text where (select count(*) from corrections where user_id = @user_id::bigint) < @most::int
  or exists(select 1 from corrections where user_id = @user_id::bigint and kind = @kind::text and text_key(from_artist) = text_key(@from_artist::text) and text_key(from_title) = text_key(@from_title::text))
on conflict (user_id, kind, text_key(from_artist), text_key(from_title))
do update set to_artist = excluded.to_artist, to_title = excluded.to_title returning id;

-- name: CorrectionsRemove :execrows
delete from corrections where id = @id and user_id = @user_id;

-- name: CorrectionsTitlesDropTwice :exec
-- Where both artists have a rule for the same title, the one of the right artist stays.
delete from corrections r where r.user_id = @user_id and r.kind <> 'artists' and text_key(r.from_artist) = text_key(@old::text)
and exists(select 1 from corrections o where o.user_id = @user_id and o.kind = r.kind and text_key(o.from_artist) = text_key(@new::text) and text_key(o.from_title) = text_key(r.from_title));

-- name: CorrectionsTitlesFrom :exec
update corrections set from_artist = @new::text where user_id = @user_id and kind <> 'artists' and text_key(from_artist) = text_key(@old::text);

-- name: CorrectionsTitlesTo :exec
update corrections set to_artist = @new::text where user_id = @user_id and kind <> 'artists' and text_key(to_artist) = text_key(@old::text);

-- name: CorrectionsDropUnchanged :exec
delete from corrections r where r.user_id = @user_id and text_key(r.from_artist) = text_key(r.to_artist) and text_key(r.from_title) = text_key(r.to_title);

-- name: CorrectionsShortenChains :execrows
update corrections r set to_artist = s.to_artist, to_title = s.to_title from corrections s where r.user_id = @user_id and s.user_id = @user_id and r.kind = s.kind and text_key(s.from_artist) = text_key(r.to_artist) and text_key(s.from_title) = text_key(r.to_title);

-- name: CorrectionsDropCircles :exec
delete from corrections r using corrections s where r.user_id = @user_id and s.user_id = @user_id and r.kind = s.kind and text_key(s.from_artist) = text_key(r.to_artist) and text_key(s.from_title) = text_key(r.to_title);

-- name: CorrectionsArtistsDropTwice :exec
-- Where both have a rule, the one of the right name stays.
delete from corrections c where c.user_id = @user_id and c.kind = 'artists' and text_key(c.from_artist) = text_key(@old::text)
  and exists(select 1 from corrections o where o.user_id = @user_id and o.kind = 'artists' and text_key(o.from_artist) = text_key(@new::text));

-- name: CorrectionsArtistsFrom :exec
update corrections set from_artist = @new::text where user_id = @user_id and kind = 'artists' and text_key(from_artist) = text_key(@old::text);

-- name: CorrectionsArtistsTo :exec
update corrections set to_artist = @new::text where user_id = @user_id and kind = 'artists' and text_key(to_artist) = text_key(@old::text);

-- name: CorrectionsOfArtist :one
select to_artist from corrections where user_id = @user_id and kind = 'artists' and text_key(from_artist) = text_key(@artist::text);

-- name: CorrectionsCreateTrackArtists :exec
-- Only the artists of the rules can change. They are few, so this starts there and not at the history.
insert into artists (name, name_key) select distinct on (text_key(artist)) artist, text_key(artist) from (
  select i.id as old, coalesce(r.to_artist, i.artist) as artist, coalesce(r.to_title, i.title) as title from (
    select x.id, x.title, x.title_key, a.name_key, coalesce((select ru.to_artist from corrections ru where ru.user_id = @user_id and ru.kind = 'artists' and text_key(ru.from_artist) = a.name_key and text_key(ru.from_title) = ''), a.name) as artist
    from (select distinct text_key(from_artist) as name_key from corrections where user_id = @user_id) c
    join artists a using (name_key) join tracks x on x.artist_id = a.id
    where exists(select 1 from scrobbles where user_id = @user_id and track_id = x.id)
      or exists(select 1 from now_playing where user_id = @user_id and track_id = x.id)
      or exists(select 1 from loves where user_id = @user_id and kind = 'tracks' and item_id = x.id)
      or exists(select 1 from covers where user_id = @user_id and track_id = x.id)) i
  left join corrections r on r.user_id = @user_id and r.kind = 'tracks' and text_key(r.from_artist) = text_key(i.artist) and text_key(r.from_title) = i.title_key
  where text_key(coalesce(r.to_artist, i.artist)) <> i.name_key or text_key(coalesce(r.to_title, i.title)) <> i.title_key) x
order by text_key(artist) on conflict do nothing;

-- name: CorrectionsCreateTracks :exec
-- Only the artists of the rules can change. They are few, so this starts there and not at the history.
insert into tracks (artist_id, title, title_key) select distinct on (a.id, text_key(x.title)) a.id, x.title, text_key(x.title) from (
  select i.id as old, coalesce(r.to_artist, i.artist) as artist, coalesce(r.to_title, i.title) as title from (
    select x.id, x.title, x.title_key, a.name_key, coalesce((select ru.to_artist from corrections ru where ru.user_id = @user_id and ru.kind = 'artists' and text_key(ru.from_artist) = a.name_key and text_key(ru.from_title) = ''), a.name) as artist
    from (select distinct text_key(from_artist) as name_key from corrections where user_id = @user_id) c
    join artists a using (name_key) join tracks x on x.artist_id = a.id
    where exists(select 1 from scrobbles where user_id = @user_id and track_id = x.id)
      or exists(select 1 from now_playing where user_id = @user_id and track_id = x.id)
      or exists(select 1 from loves where user_id = @user_id and kind = 'tracks' and item_id = x.id)
      or exists(select 1 from covers where user_id = @user_id and track_id = x.id)) i
  left join corrections r on r.user_id = @user_id and r.kind = 'tracks' and text_key(r.from_artist) = text_key(i.artist) and text_key(r.from_title) = i.title_key
  where text_key(coalesce(r.to_artist, i.artist)) <> i.name_key or text_key(coalesce(r.to_title, i.title)) <> i.title_key) x
join artists a on a.name_key = text_key(x.artist)
where not exists (select 1 from title_aliases where kind = 'tracks' and artist_id = a.id and title_key = text_key(x.title)) order by a.id, text_key(x.title) on conflict do nothing;

-- name: CorrectionsTrackMoves :many
-- The old and the new id of everything that a rule renames. A title that an admin has changed leads
-- to what it became, which may be the very item.
-- Only the artists of the rules can change. They are few, so this starts there and not at the history.
select x.old, n.id as new from (
  select i.id as old, coalesce(r.to_artist, i.artist) as artist, coalesce(r.to_title, i.title) as title from (
    select x.id, x.title, x.title_key, a.name_key, coalesce((select ru.to_artist from corrections ru where ru.user_id = @user_id and ru.kind = 'artists' and text_key(ru.from_artist) = a.name_key and text_key(ru.from_title) = ''), a.name) as artist
    from (select distinct text_key(from_artist) as name_key from corrections where user_id = @user_id) c
    join artists a using (name_key) join tracks x on x.artist_id = a.id
    where exists(select 1 from scrobbles where user_id = @user_id and track_id = x.id)
      or exists(select 1 from now_playing where user_id = @user_id and track_id = x.id)
      or exists(select 1 from loves where user_id = @user_id and kind = 'tracks' and item_id = x.id)
      or exists(select 1 from covers where user_id = @user_id and track_id = x.id)) i
  left join corrections r on r.user_id = @user_id and r.kind = 'tracks' and text_key(r.from_artist) = text_key(i.artist) and text_key(r.from_title) = i.title_key
  where text_key(coalesce(r.to_artist, i.artist)) <> i.name_key or text_key(coalesce(r.to_title, i.title)) <> i.title_key) x
join artists a on a.name_key = text_key(x.artist) join lateral (
  select id from (select id, 0 as rank from tracks where artist_id = a.id and title_key = text_key(x.title)
  union all select item_id, 1 from title_aliases where kind = 'tracks' and artist_id = a.id and title_key = text_key(x.title)) y order by rank limit 1) n on n.id <> x.old;

-- name: CorrectionsCreateAlbumArtists :exec
-- Only the artists of the rules can change. They are few, so this starts there and not at the history.
insert into artists (name, name_key) select distinct on (text_key(artist)) artist, text_key(artist) from (
  select i.id as old, coalesce(r.to_artist, i.artist) as artist, coalesce(r.to_title, i.title) as title from (
    select x.id, x.title, x.title_key, a.name_key, coalesce((select ru.to_artist from corrections ru where ru.user_id = @user_id and ru.kind = 'artists' and text_key(ru.from_artist) = a.name_key and text_key(ru.from_title) = ''), a.name) as artist
    from (select distinct text_key(from_artist) as name_key from corrections where user_id = @user_id) c
    join artists a using (name_key) join albums x on x.artist_id = a.id
    where exists(select 1 from scrobbles where user_id = @user_id and album_id = x.id)
      or exists(select 1 from now_playing where user_id = @user_id and album_id = x.id)
      or exists(select 1 from loves where user_id = @user_id and kind = 'albums' and item_id = x.id)) i
  left join corrections r on r.user_id = @user_id and r.kind = 'albums' and text_key(r.from_artist) = text_key(i.artist) and text_key(r.from_title) = i.title_key
  where text_key(coalesce(r.to_artist, i.artist)) <> i.name_key or text_key(coalesce(r.to_title, i.title)) <> i.title_key) x
order by text_key(artist) on conflict do nothing;

-- name: CorrectionsCreateAlbums :exec
-- Only the artists of the rules can change. They are few, so this starts there and not at the history.
insert into albums (artist_id, title, title_key) select distinct on (a.id, text_key(x.title)) a.id, x.title, text_key(x.title) from (
  select i.id as old, coalesce(r.to_artist, i.artist) as artist, coalesce(r.to_title, i.title) as title from (
    select x.id, x.title, x.title_key, a.name_key, coalesce((select ru.to_artist from corrections ru where ru.user_id = @user_id and ru.kind = 'artists' and text_key(ru.from_artist) = a.name_key and text_key(ru.from_title) = ''), a.name) as artist
    from (select distinct text_key(from_artist) as name_key from corrections where user_id = @user_id) c
    join artists a using (name_key) join albums x on x.artist_id = a.id
    where exists(select 1 from scrobbles where user_id = @user_id and album_id = x.id)
      or exists(select 1 from now_playing where user_id = @user_id and album_id = x.id)
      or exists(select 1 from loves where user_id = @user_id and kind = 'albums' and item_id = x.id)) i
  left join corrections r on r.user_id = @user_id and r.kind = 'albums' and text_key(r.from_artist) = text_key(i.artist) and text_key(r.from_title) = i.title_key
  where text_key(coalesce(r.to_artist, i.artist)) <> i.name_key or text_key(coalesce(r.to_title, i.title)) <> i.title_key) x
join artists a on a.name_key = text_key(x.artist)
where not exists (select 1 from title_aliases where kind = 'albums' and artist_id = a.id and title_key = text_key(x.title)) order by a.id, text_key(x.title) on conflict do nothing;

-- name: CorrectionsAlbumMoves :many
-- The old and the new id of everything that a rule renames. A title that an admin has changed leads
-- to what it became, which may be the very item.
-- Only the artists of the rules can change. They are few, so this starts there and not at the history.
select x.old, n.id as new from (
  select i.id as old, coalesce(r.to_artist, i.artist) as artist, coalesce(r.to_title, i.title) as title from (
    select x.id, x.title, x.title_key, a.name_key, coalesce((select ru.to_artist from corrections ru where ru.user_id = @user_id and ru.kind = 'artists' and text_key(ru.from_artist) = a.name_key and text_key(ru.from_title) = ''), a.name) as artist
    from (select distinct text_key(from_artist) as name_key from corrections where user_id = @user_id) c
    join artists a using (name_key) join albums x on x.artist_id = a.id
    where exists(select 1 from scrobbles where user_id = @user_id and album_id = x.id)
      or exists(select 1 from now_playing where user_id = @user_id and album_id = x.id)
      or exists(select 1 from loves where user_id = @user_id and kind = 'albums' and item_id = x.id)) i
  left join corrections r on r.user_id = @user_id and r.kind = 'albums' and text_key(r.from_artist) = text_key(i.artist) and text_key(r.from_title) = i.title_key
  where text_key(coalesce(r.to_artist, i.artist)) <> i.name_key or text_key(coalesce(r.to_title, i.title)) <> i.title_key) x
join artists a on a.name_key = text_key(x.artist) join lateral (
  select id from (select id, 0 as rank from albums where artist_id = a.id and title_key = text_key(x.title)
  union all select item_id, 1 from title_aliases where kind = 'albums' and artist_id = a.id and title_key = text_key(x.title)) y order by rank limit 1) n on n.id <> x.old;

-- name: CorrectionsCreateLovedArtists :exec
insert into artists (name, name_key) select distinct on (text_key(name)) name, text_key(name) from (
  select a.id as old, c.to_artist as name from loves l join artists a on a.id = l.item_id
    join corrections c on c.user_id = @user_id and c.kind = 'artists' and text_key(c.from_artist) = a.name_key where l.user_id = @user_id and l.kind = 'artists') x
order by text_key(name) on conflict do nothing;

-- name: CorrectionsArtistMoves :many
select x.old, a.id as new from (
  select a.id as old, c.to_artist as name from loves l join artists a on a.id = l.item_id
    join corrections c on c.user_id = @user_id and c.kind = 'artists' and text_key(c.from_artist) = a.name_key where l.user_id = @user_id and l.kind = 'artists') x
join artists a on a.name_key = text_key(x.name);

-- name: CorrectionsTouchTaste :exec
update users set taste_dirty = true where id = @user_id;

-- name: CorrectionsOwnKeepAlbums :exec
update scrobbles s set album_id = x.album_id from (select distinct on (kept) kept, album_id from (
  select s.id, s.album_id, first_value(s.id) over same as kept, row_number() over same as n from scrobbles s left join (select unnest(@old::bigint[]) as old, unnest(@new::bigint[]) as new) m on m.old = s.track_id
  where s.user_id = @user_id and s.track_id = any(@old::bigint[] || @new::bigint[])
  window same as (partition by s.user_id, coalesce(m.new, s.track_id), s.listened_at order by m.new nulls first, s.id)) y
where n > 1 and album_id is not null order by kept, n) x where s.id = x.kept and s.album_id is null;

-- name: CorrectionsOwnDropTwice :exec
delete from scrobbles where id in (select id from (
  select s.id, s.album_id, first_value(s.id) over same as kept, row_number() over same as n from scrobbles s left join (select unnest(@old::bigint[]) as old, unnest(@new::bigint[]) as new) m on m.old = s.track_id
  where s.user_id = @user_id and s.track_id = any(@old::bigint[] || @new::bigint[])
  window same as (partition by s.user_id, coalesce(m.new, s.track_id), s.listened_at order by m.new nulls first, s.id)) x where n > 1);

-- name: CorrectionsOwnDropCovers :exec
delete from covers where (user_id, track_id) in (select user_id, track_id from (
  select c.user_id, c.track_id, row_number() over (partition by c.user_id, coalesce(m.new, c.track_id) order by m.new nulls first, c.track_id) as n
  from covers c left join (select unnest(@old::bigint[]) as old, unnest(@new::bigint[]) as new) m on m.old = c.track_id where c.user_id = @user_id and c.track_id = any(@old::bigint[] || @new::bigint[])) ranked where n > 1);

-- name: CorrectionsOwnMoveCovers :exec
update covers c set track_id = m.new from (select unnest(@old::bigint[]) as old, unnest(@new::bigint[]) as new) m where c.user_id = @user_id and c.track_id = m.old;

-- name: CorrectionsOwnMoveTrackPlays :exec
update scrobbles p set track_id = m.new from (select unnest(@old::bigint[]) as old, unnest(@new::bigint[]) as new) m where p.user_id = @user_id and p.track_id = m.old;

-- name: CorrectionsOwnMoveTrackPlaying :exec
update now_playing p set track_id = m.new from (select unnest(@old::bigint[]) as old, unnest(@new::bigint[]) as new) m where p.user_id = @user_id and p.track_id = m.old;

-- name: CorrectionsOwnMoveAlbumPlays :exec
update scrobbles p set album_id = m.new from (select unnest(@old::bigint[]) as old, unnest(@new::bigint[]) as new) m where p.user_id = @user_id and p.album_id = m.old;

-- name: CorrectionsOwnMoveAlbumPlaying :exec
update now_playing p set album_id = m.new from (select unnest(@old::bigint[]) as old, unnest(@new::bigint[]) as new) m where p.user_id = @user_id and p.album_id = m.old;

-- name: CorrectionsOwnMoveLoves :exec
with gone as (delete from loves l using (select unnest(@old::bigint[]) as old, unnest(@new::bigint[]) as new) m where l.user_id = @user_id and l.kind = @kind::text and l.item_id = m.old returning l.user_id, l.item_id, l.loved_at)
insert into loves (user_id, kind, item_id, loved_at) select gone.user_id, @kind::text, m.new, min(gone.loved_at) from gone join (select unnest(@old::bigint[]) as old, unnest(@new::bigint[]) as new) m on m.old = gone.item_id group by gone.user_id, m.new
on conflict (user_id, kind, item_id) do update set loved_at = least(loves.loved_at, excluded.loved_at);

-- name: CorrectionsAllKeepAlbums :exec
update scrobbles s set album_id = x.album_id from (select distinct on (kept) kept, album_id from (
  select s.id, s.album_id, first_value(s.id) over same as kept, row_number() over same as n from scrobbles s left join (select unnest(@old::bigint[]) as old, unnest(@new::bigint[]) as new) m on m.old = s.track_id
  where s.track_id = any(@old::bigint[] || @new::bigint[])
  window same as (partition by s.user_id, coalesce(m.new, s.track_id), s.listened_at order by m.new nulls first, s.id)) y
where n > 1 and album_id is not null order by kept, n) x where s.id = x.kept and s.album_id is null;

-- name: CorrectionsAllDropTwice :exec
delete from scrobbles where id in (select id from (
  select s.id, s.album_id, first_value(s.id) over same as kept, row_number() over same as n from scrobbles s left join (select unnest(@old::bigint[]) as old, unnest(@new::bigint[]) as new) m on m.old = s.track_id
  where s.track_id = any(@old::bigint[] || @new::bigint[])
  window same as (partition by s.user_id, coalesce(m.new, s.track_id), s.listened_at order by m.new nulls first, s.id)) x where n > 1);

-- name: CorrectionsAllDropCovers :exec
delete from covers where (user_id, track_id) in (select user_id, track_id from (
  select c.user_id, c.track_id, row_number() over (partition by c.user_id, coalesce(m.new, c.track_id) order by m.new nulls first, c.track_id) as n
  from covers c left join (select unnest(@old::bigint[]) as old, unnest(@new::bigint[]) as new) m on m.old = c.track_id where c.track_id = any(@old::bigint[] || @new::bigint[])) ranked where n > 1);

-- name: CorrectionsAllMoveCovers :exec
update covers c set track_id = m.new from (select unnest(@old::bigint[]) as old, unnest(@new::bigint[]) as new) m where c.track_id = m.old;

-- name: CorrectionsAllMoveTrackPlays :exec
update scrobbles p set track_id = m.new from (select unnest(@old::bigint[]) as old, unnest(@new::bigint[]) as new) m where p.track_id = m.old;

-- name: CorrectionsAllMoveTrackPlaying :exec
update now_playing p set track_id = m.new from (select unnest(@old::bigint[]) as old, unnest(@new::bigint[]) as new) m where p.track_id = m.old;

-- name: CorrectionsAllMoveAlbumPlays :exec
update scrobbles p set album_id = m.new from (select unnest(@old::bigint[]) as old, unnest(@new::bigint[]) as new) m where p.album_id = m.old;

-- name: CorrectionsAllMoveAlbumPlaying :exec
update now_playing p set album_id = m.new from (select unnest(@old::bigint[]) as old, unnest(@new::bigint[]) as new) m where p.album_id = m.old;

-- name: CorrectionsAllMoveLoves :exec
with gone as (delete from loves l using (select unnest(@old::bigint[]) as old, unnest(@new::bigint[]) as new) m where l.kind = @kind::text and l.item_id = m.old returning l.user_id, l.item_id, l.loved_at)
insert into loves (user_id, kind, item_id, loved_at) select gone.user_id, @kind::text, m.new, min(gone.loved_at) from gone join (select unnest(@old::bigint[]) as old, unnest(@new::bigint[]) as new) m on m.old = gone.item_id group by gone.user_id, m.new
on conflict (user_id, kind, item_id) do update set loved_at = least(loves.loved_at, excluded.loved_at);

-- name: CorrectionsHoldPlaylists :exec
select 1 from playlists where id in (select playlist_id from playlist_tracks where track_id = any(@old::bigint[])) order by id for update;

-- name: CorrectionsDropPlaylistTwice :exec
-- A track that is there under several names keeps the first place.
delete from playlist_tracks p using (select x.playlist_id, x.track_id, row_number() over (partition by x.playlist_id, coalesce(m.new, x.track_id) order by x.position, x.track_id) as n
  from playlist_tracks x left join (select unnest(@old::bigint[]) as old, unnest(@new::bigint[]) as new) m on m.old = x.track_id where x.track_id = any(@old::bigint[] || @new::bigint[])) twice
where p.playlist_id = twice.playlist_id and p.track_id = twice.track_id and twice.n > 1;

-- name: CorrectionsMovePlaylistTracks :exec
update playlist_tracks p set track_id = m.new from (select unnest(@old::bigint[]) as old, unnest(@new::bigint[]) as new) m where p.track_id = m.old;
