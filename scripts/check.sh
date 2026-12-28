#!/usr/bin/env bash
# The gate: `check` (devenv) runs this. `check fast` is the quick tier (fmt + compile);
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

# zig fmt also formats build.zig.zon, which only exists once `zig fetch --save` made it.
fmt_paths=(build.zig src tests)
[ -f build.zig.zon ] && fmt_paths+=(build.zig.zon)
zig fmt --check "${fmt_paths[@]}"

if [ "$mode" = fast ]; then
  zig build check
  exit 0
fi

if [ "$mode" != tests ]; then
  shellcheck scripts/*.sh
  typos
  zig build -Doptimize=ReleaseSafe
fi

# The time limit catches a test that waits for the server to close an idle connection, 60 s.
if [ "$mode" != build ]; then
  scripts/with-postgres.sh zig build test --summary all --test-timeout 55s
fi
