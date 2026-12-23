#!/usr/bin/env bash
# p95 of the statistics routes for a user with 200,000 plays of 5,000 tracks, among 800,000 others.
# Fails when a p95 is above 200 ms.
set -euo pipefail

root=$(dirname "$(dirname "$(readlink -f "${BASH_SOURCE[0]}")")")
if [ -z "${TEST_DATABASE_URL:-}" ]; then
  exec "$root/scripts/with-postgres.sh" "$0"
fi
cd "$root"

zig build -Doptimize=ReleaseFast --prefix zig-out/bench
femme=zig-out/bench/bin/femme
export DATABASE_URL=$TEST_DATABASE_URL FEMME_LISTEN=127.0.0.1:${BENCH_PORT:-5883}
"$femme" migrate

psql "$DATABASE_URL" -q -v ON_ERROR_STOP=1 <<'SQL'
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

status=0
for path in stats/summary top/artists "stats/activity?bucket=day"; do
  times=$(for _ in $(seq 50); do curl -sf -o /dev/null -w '%{time_total}\n' "$base/v1/users/u0/$path"; done | sort -n)
  p95=$(sed -n '48p' <<<"$times")
  echo "p50 $(sed -n '25p' <<<"$times")s  p95 ${p95}s  $path"
  awk -v t="$p95" 'BEGIN { exit !(t <= 0.2) }' || status=1
done
exit "$status"
