# femme

fmtracker's api

## Setup

With Nix, `direnv allow` (or `devenv shell`) gives you Zig, ZLS and the git hooks.
Without Nix, install Zig, `zls`, `shellcheck` and `typos`.

```sh
check fast                   # zig fmt --check + zig build check, quick tier (scripts/check.sh fast)
check                        # full gate: fmt, tests, ReleaseSafe build, shellcheck, typos; once before hand-back
zig build run -- <args>
zig build test --summary all
zig fetch --save <url>       # add a dependency; creates build.zig.zon on first use
```

## Layout

- `src/root.zig`: the library module. Logic lives here and is tested here.
- `src/main.zig`: thin entry point.
- `build.zig`: the `run`, `test` and `check` steps. ZLS runs `check` on save.

## License

soontm..
