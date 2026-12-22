#!/usr/bin/env bash
# Fails when tests lost lines and no commit in the range says which requirement changed.
set -euo pipefail

if [ $# -ne 1 ]; then
  echo "usage: test-guard.sh <base>" >&2
  exit 2
fi

deleted=$(git diff --numstat "$1...HEAD" -- tests | awk '$2 != "-" { sum += $2 } END { print sum + 0 }')
[ "$deleted" -gt 0 ] || exit 0

trailers=$(git log --format='%(trailers:key=Test-Change,valueonly)' "$1..HEAD" | tr -d '[:space:]')
if [ -z "$trailers" ]; then
  echo "test-guard: $deleted test lines deleted and no commit has a 'Test-Change:' trailer" >&2
  exit 1
fi
