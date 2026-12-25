#!/usr/bin/env bash
# 200 concurrent clients submit single scrobbles for 60 s. Fails on any response other than 200,
# or when the stored rows differ from the accepted requests.
set -euo pipefail

root=$(dirname "$(dirname "$(readlink -f "${BASH_SOURCE[0]}")")")
if [ -z "${TEST_DATABASE_URL:-}" ]; then
  exec "$root/scripts/with-postgres.sh" "$0"
fi
cd "$root"
clients=200
seconds=${LOAD_SECONDS:-60}

zig build -Doptimize=ReleaseSafe --prefix zig-out/load
femme=zig-out/load/bin/femme
export FEMME_DATABASE_URL=$TEST_DATABASE_URL FEMME_LISTEN=127.0.0.1:${BENCH_PORT:-5884}
"$femme" migrate

# Client i signs in with the token md5(i).
psql "$TEST_DATABASE_URL" -q -v ON_ERROR_STOP=1 <<SQL
insert into users (username, username_key, password_hash)
select 'load' || i, 'load' || i, 'unused' from generate_series(1, $clients) i;
insert into tokens (user_id, kind, token_hash)
select u.id, 'api', sha256(decode(md5(substr(u.username, 5)), 'hex')) from users u;
SQL

tmp=$(mktemp -d)
"$femme" serve 2>"$tmp/server.log" &
server=$!
trap 'kill "$server" 2>/dev/null || true; rm -rf "$tmp"' EXIT
url="http://$FEMME_LISTEN"
for _ in $(seq 50); do
  curl -sf "$url/healthz" >/dev/null && break
  sleep 0.1
done

client() {
  local token end n=0
  token=$(printf %s "$1" | md5sum | cut -c1-32)
  end=$((SECONDS + seconds))
  while [ "$SECONDS" -lt "$end" ]; do
    n=$((n + 1))
    curl -s -m 30 -w ' %{http_code}\n' -H "authorization: Bearer $token" \
      -d "{\"scrobbles\":[{\"artist\":\"Artist $((n % 50))\",\"title\":\"Track $((n % 500))\",\"listened_at\":$((1700000000 + n))}]}" \
      "$url/v1/scrobbles" >>"$tmp/client$1" || echo ' 000' >>"$tmp/client$1"
  done
}

pids=()
for i in $(seq "$clients"); do
  client "$i" &
  pids+=($!)
done
wait "${pids[@]}"

total=$(cat "$tmp"/client* | wc -l)
failed=$(cat "$tmp"/client* | grep -vc ' 200$' || true)
accepted=$(cat "$tmp"/client* | grep -c '"accepted":1,.* 200$' || true)
rows=$(psql "$TEST_DATABASE_URL" -tAc 'select count(*) from scrobbles')
echo "requests $total, not 200: $failed, accepted $accepted, rows $rows"
if [ "$failed" -ne 0 ] || [ "$accepted" -ne "$rows" ] || [ "$rows" -eq 0 ]; then
  cat "$tmp"/client* | grep -v ' 200$' | sort | uniq -c | head
  tail -n 20 "$tmp/server.log"
  exit 1
fi
