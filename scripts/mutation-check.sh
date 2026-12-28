#!/usr/bin/env bash
# Applies each deliberate bug in tests/mutations to a copy of HEAD and requires the
# named test to fail. Line 1 of a patch is "Expect-fail: <test name>". Only that test runs.
# Arguments select patches; the default is all of them. Four run at once.
set -euo pipefail

root=$(git rev-parse --show-toplevel)
cd "$root"
[ -n "${TEST_DATABASE_URL:-}" ] || exec scripts/with-postgres.sh "$0" "$@"

patches=("$@")
[ ${#patches[@]} -gt 0 ] || patches=(tests/mutations/*.patch)
workers=4

tmp=$(mktemp -d)
pids=()
# shellcheck disable=SC2329 # invoked by the trap below
cleanup() {
  [ ${#pids[@]} -eq 0 ] || kill "${pids[@]}" 2>/dev/null || true
  wait
  for ((w = 0; w < workers; w++)); do
    git -C "$root" worktree remove --force "$tmp/$w" >/dev/null 2>&1 || true
  done
  rm -rf "$tmp"
}
trap cleanup EXIT
trap 'exit 130' INT TERM

# check_patch <worktree> <patch>
check_patch() {
  local wt=$1 patch=$2 log=$1.log expect file options
  expect=$(sed -n '1s/^Expect-fail: //p' "$patch")
  if [ -z "$expect" ]; then
    echo "FAIL $patch: first line is not 'Expect-fail: <test name>'"
    return 1
  fi
  if ! git -C "$wt" apply "$root/$patch"; then
    echo "FAIL $patch: does not apply"
    return 1
  fi
  options=("-Dtest-filter=$expect")
  # Compiling only the file with the test takes half the time.
  file=$(grep -lF "test \"$expect\"" "$wt"/tests/*_test.zig | head -n 1 || true)
  [ -z "$file" ] || options+=("-Dtest-root=$(basename "$file" .zig)")
  if (cd "$wt" && zig build test -j1 --summary all "${options[@]}") >"$log" 2>&1; then
    echo "FAIL $patch: '$expect' passed, or no test has this name"
    return 1
  fi
  # A command line that failed to compile names the test too, but did not run it.
  if ! grep -F -- "$expect" "$log" | grep -v -- '-filter' | grep -Eq 'error:|panic|leaked|logged'; then
    echo "FAIL $patch: '$expect' did not fail"
    tail -n 40 "$log"
    return 1
  fi
  echo "ok   $patch: '$expect' failed"
}

# worker <n>: checks every fourth patch in a worktree of its own.
worker() {
  local wt=$tmp/$1 bad=0
  for ((i = $1; i < ${#patches[@]}; i += workers)); do
    check_patch "$wt" "${patches[i]}" || bad=1
    git -C "$wt" reset --hard --quiet
    git -C "$wt" clean -fdq
  done
  return "$bad"
}

for ((w = 0; w < workers; w++)); do
  git worktree add --detach --quiet "$tmp/$w" HEAD
done
for ((w = 0; w < workers; w++)); do
  worker "$w" &
  pids+=("$!")
done

bad=0
for pid in "${pids[@]}"; do
  wait "$pid" || bad=1
done
pids=()
exit "$bad"
