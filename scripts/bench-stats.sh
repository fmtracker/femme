#!/usr/bin/env bash
# p95 of the statistics routes and Last.fm reads for a user with 200,000 plays of 5,000 tracks, among 800,000 others,
# of the details of a hit with 200,000 plays by 40 users, and of a search whose word is in every name.
# Fails when a p95 is above 200 ms.
set -euo pipefail

root=$(dirname "$(dirname "$(readlink -f "${BASH_SOURCE[0]}")")")
if [ -z "${TEST_DATABASE_URL:-}" ]; then
  exec "$root/scripts/with-postgres.sh" "$0"
fi
cd "$root"

zig build -Doptimize=ReleaseFast --prefix zig-out/bench
femme=zig-out/bench/bin/femme
export FEMME_DATABASE_URL=$TEST_DATABASE_URL FEMME_LISTEN=127.0.0.1:${BENCH_PORT:-5883}
"$femme" migrate

psql "$TEST_DATABASE_URL" -q -v ON_ERROR_STOP=1 <<'SQL'
insert into users (username, username_key, password_hash)
select 'u' || i, 'u' || i, 'unused' from generate_series(0, 40) i;
insert into artists (name, name_key) select 'artist ' || i, 'artist ' || i from generate_series(1, 1000) i;
insert into tracks (artist_id, title, title_key, duration_ms)
select 1 + i % 1000, 'track ' || i, 'track ' || i, 200000 from generate_series(1, 20000) i;
-- u0 plays 5,000 tracks 200,000 times over about two years; 40 others share 800,000 plays.
insert into scrobbles (user_id, track_id, listened_at, source)
select (select id from users where username = 'u0'), 1 + i % 5000, to_timestamp(1700000000 + i * 300), 'native'
from generate_series(1, 200000) i;
insert into scrobbles (user_id, track_id, listened_at, source)
select u.id, 1 + (i * 7) % 20000, to_timestamp(1700000000 + i * 75), 'native'
from generate_series(1, 800000) i join users u on u.username = 'u' || (1 + i % 40);
insert into genres (name) select 'genre ' || i from generate_series(1, 50) i;
insert into artist_genres select a.id, g.id, g.id from artists a join genres g on g.id % 10 = a.id % 10;
insert into track_genres select t.id, g.id, g.id from tracks t join genres g on g.id % 10 = t.id % 10;
insert into albums (artist_id, title, title_key) values (1, 'hit album', 'hit album');
insert into scrobbles (user_id, track_id, album_id, listened_at, source)
select u.id, t.id, al.id, to_timestamp(1600000000 + i * 75), 'native'
from generate_series(1, 200000) i join users u on u.username = 'u' || (1 + i % 40)
cross join albums al cross join lateral (select min(id) as id from tracks where artist_id = al.artist_id) t;
-- 50,000 plays of the last 7 days by u1 to u40, for the charts.
insert into scrobbles (user_id, track_id, listened_at, source)
select u.id, 1 + (i * 11) % 20000, now() - make_interval(secs => i * 12), 'native'
from generate_series(1, 50000) i join users u on u.username = 'u' || (1 + i % 40);
insert into loves (user_id, kind, item_id) select u.id, 'tracks', t.id from users u join tracks t on t.id % 40 = 0 where u.username = 'u0';
insert into tokens (user_id, kind, token_hash) select id, 'api', sha256('\x00000000000000000000000000000001') from users where username = 'u0';
analyze;
SQL

FEMME_ANON_RATE=0 "$femme" serve 2>/dev/null &
server=$!
trap 'kill "$server" 2>/dev/null || true' EXIT
base="http://$FEMME_LISTEN"
for _ in $(seq 50); do
  curl -sf "$base/healthz" >/dev/null && break
  sleep 0.1
done

# Signed in as u0, so items also show the caller's own history.
signed_in=(-H "Authorization: Bearer 00000000000000000000000000000001")
curl -sf "${signed_in[@]}" "$base/v1/artists/2" | grep -q '"you":{"plays":[1-9]'

status=0
lastfm="/2.0/?api_key=x&format=json&user=u0&username=u1&method"
hit="artist=artist%201&album=hit%20album&track=track%201000"
for path in /v1/users/u0/{stats/summary,top/artists,"stats/activity?bucket=day",scrobbles,"loves?kind=tracks"} \
  /v1/artists/1/top/tracks /v1/charts/artists /v1/albums/1/tracks \
  "/v1/search?q=tra" "/v1/search?q=a" "/v1/search?q=ist%20999&kind=artists" "/v1/tracks?artist=artist%201&title=track%201000" "/v1/artists/1" \
  "$lastfm=user.getInfo" "$lastfm=user.getRecentTracks&limit=200" "$lastfm=user.getRecentTracks&limit=200&page=1000" "$lastfm=user.getTopArtists" "${lastfm/user=u0/user=u1}=user.getTopAlbums" "$lastfm=user.getTopTracks" "$lastfm=user.getTopTags" \
  "$lastfm=artist.getInfo&$hit" "$lastfm=album.getInfo&$hit" "$lastfm=track.getInfo&$hit"; do
  times=$(for _ in $(seq 50); do curl -sf "${signed_in[@]}" -o /dev/null -w '%{time_total}\n' "$base$path"; done | sort -n)
  p95=$(sed -n '48p' <<<"$times")
  echo "p50 $(sed -n '25p' <<<"$times")s  p95 ${p95}s  $path"
  awk -v t="$p95" 'BEGIN { exit !(t <= 0.2) }' || status=1
done
exit "$status"
