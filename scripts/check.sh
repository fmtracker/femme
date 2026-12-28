#!/usr/bin/env bash
# The gate: `check` (devenv) runs this. `check fast` is the quick tier (format + compile);
# plain `check` is the full gate, run once before handing work back. CI runs its two
# halves, `check tests` and `check build`, side by side.
set -euo pipefail

cd "$(dirname "$(dirname "$(readlink -f "${BASH_SOURCE[0]}")")")"

mode=full
case "${1:-}" in
  "") ;;
  fast | tests | build) mode=$1 ;;
  *)
    echo "usage: check [fast|tests|build]" >&2
    exit 2
    ;;
esac

unformatted=$(gofmt -l cmd internal openapi tests)
if [ -n "$unformatted" ]; then
  echo "not formatted, run make fmt:" >&2
  echo "$unformatted" >&2
  exit 1
fi
# This compiles everything, tests too.
go vet ./...

if [ "$mode" = fast ]; then
  exit 0
fi

if [ "$mode" != tests ]; then
  shellcheck scripts/*.sh
  typos
  # Fails when a query was changed and `make generate` was not run.
  sqlc diff
  go build -o bin/femme ./cmd/femme
fi

if [ "$mode" != build ]; then
  # Per package. The slowest takes half a minute in CI; when one hangs, Go names the test.
  scripts/with-postgres.sh go test -timeout 90s ./...
fi
