#!/usr/bin/env bash
# Applies each deliberate bug in tests/mutations to a copy of HEAD and requires the
# named test to fail. Line 1 of a patch is "Expect-fail: <test name>". Only that test runs.
# Arguments select patches; the default is all of them.
set -euo pipefail

root=$(git rev-parse --show-toplevel)
cd "$root"

patches=("$@")
[ ${#patches[@]} -gt 0 ] || patches=(tests/mutations/*.patch)

tmp=$(mktemp -d)
# shellcheck disable=SC2329 # invoked by the trap below
cleanup() {
  git -C "$root" worktree remove --force "$tmp/wt" >/dev/null 2>&1 || true
  rm -rf "$tmp"
}
trap cleanup EXIT
trap 'exit 130' INT TERM

bad=0
for patch in "${patches[@]}"; do
  expect=$(sed -n '1s/^Expect-fail: //p' "$patch")
  if [ -z "$expect" ]; then
    echo "FAIL $patch: first line is not 'Expect-fail: <test name>'"
    bad=1
    continue
  fi
  git worktree add --detach --quiet "$tmp/wt" HEAD
  if ! git -C "$tmp/wt" apply "$root/$patch"; then
    echo "FAIL $patch: does not apply"
    bad=1
  elif (cd "$tmp/wt" && scripts/with-postgres.sh zig build test --cache-dir "$tmp/cache" --summary all "-Dtest-filter=$expect") >"$tmp/log" 2>&1; then
    echo "FAIL $patch: '$expect' passed, or no test has this name"
    bad=1
  # A command line that failed to compile names the test too, but did not run it.
  elif ! grep -F -- "$expect" "$tmp/log" | grep -v -- '-filter' | grep -Eq 'error:|panic|leaked|logged'; then
    echo "FAIL $patch: '$expect' did not fail"
    tail -n 40 "$tmp/log"
    bad=1
  else
    echo "ok   $patch: '$expect' failed"
  fi
  git worktree remove --force "$tmp/wt"
done
exit "$bad"
