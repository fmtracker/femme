#!/usr/bin/env bash
# The gate: `check` (devenv) runs this. `check fast` is the quick tier (fmt + compile);
# plain `check` is the full gate, run once before handing work back.
set -euo pipefail

cd "$(dirname "$(dirname "$(readlink -f "${BASH_SOURCE[0]}")")")"

mode=full
case "${1:-}" in
  "") ;;
  fast) mode=fast ;;
  *)
    echo "usage: check [fast]" >&2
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

scripts/with-postgres.sh zig build test --summary all
zig build -Doptimize=ReleaseSafe
shellcheck scripts/*.sh
typos
