#!/usr/bin/env bash
# Runs a command against a throwaway PostgreSQL cluster: TEST_DATABASE_URL points at it.
set -euo pipefail

if [ $# -eq 0 ]; then
  echo "usage: with-postgres.sh <cmd...>" >&2
  exit 2
fi

dir=$(mktemp -d)
# shellcheck disable=SC2329 # invoked by the trap below
cleanup() {
  pg_ctl -D "$dir/data" -m immediate -w stop >/dev/null 2>&1 || true
  rm -rf "$dir"
}
trap cleanup EXIT
trap 'exit 130' INT TERM

initdb -D "$dir/data" -U femme --auth=trust --encoding=UTF8 --no-locale >/dev/null

port=
for _ in 1 2 3 4 5; do
  candidate=$(shuf -i 20000-60000 -n 1)
  options="-p $candidate -k $dir -c listen_addresses=127.0.0.1 -c fsync=off -c max_connections=300"
  if pg_ctl -D "$dir/data" -l "$dir/log" -o "$options" -w start >/dev/null 2>&1; then
    port=$candidate
    break
  fi
done
if [ -z "$port" ]; then
  cat "$dir/log" >&2
  exit 1
fi

export TEST_DATABASE_URL="postgresql://femme@127.0.0.1:$port/postgres"
"$@"
