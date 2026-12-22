# femme

fmtracker's api

## Running

```sh
devenv up                                    # PostgreSQL with a database `femme`
export DATABASE_URL=postgresql://femme@127.0.0.1:5432/femme
zig build run -- migrate                     # apply migrations; serve and worker refuse to start without
zig build run -- serve                       # HTTP on 127.0.0.1:5882, TLS belongs to a reverse proxy
zig build run -- worker                      # MusicBrainz metadata, taste and recommendations
```

| Variable | Default |
|---|---|
| `DATABASE_URL` | required |
| `FEMME_LISTEN` | `127.0.0.1:5882` |
| `FEMME_DB_POOL` | `16` |
| `FEMME_CORS_ORIGIN` | unset, CORS off |
| `FEMME_TRUST_PROXY` | `0`; `1` takes the client address from `X-Forwarded-For` |
| `FEMME_WEB_URL` | unset; needed for the Last.fm desktop sign-in |
| `FEMME_MB_MIRROR_URL` | unset |
| `FEMME_MB_PUBLIC_URL` | `https://musicbrainz.org` |
| `FEMME_MB_MIN_INTERVAL_MS` | `1100` |
| `FEMME_LIEBE_URL` | `http://127.0.0.1:8080` |
| `FEMME_CAA_URL` | `https://coverartarchive.org` |

Players: ListenBrainz-compatible ones take the server's base URL and an API token from
`POST /v1/me/tokens`. Last.fm-compatible ones take `<base>/2.0/`. Every route is in
`openapi/openapi.yaml`, served at `/openapi.yaml`.

## Setup

With Nix, `direnv allow` (or `devenv shell`) gives you Zig, ZLS and the git hooks.
Without Nix, install Zig, `zls`, `shellcheck`, `typos` and PostgreSQL 17.

```sh
check fast                   # zig fmt --check + zig build check, quick tier (scripts/check.sh fast)
check                        # full gate: fmt, tests, ReleaseSafe build, shellcheck, typos; once before hand-back
zig build run -- <args>
scripts/with-postgres.sh zig build test --summary all   # tests need a real PostgreSQL
scripts/mutation-check.sh    # deliberate bugs in tests/mutations must each be caught
scripts/bench-stats.sh       # statistics p95 budget
scripts/load-test.sh         # 200 concurrent submitting clients for 60 s
zig fetch --save <url>       # add a dependency; creates build.zig.zon on first use
```

## Layout

- `src/root.zig`: the library module. Logic lives here and is tested here.
- `src/main.zig`: thin entry point.
- `src/scrobbles.zig`: the only writer of scrobbles; all three protocols go through it.
- `src/api/`: one file per group of routes.
- `tests/`: integration tests over a real database and real HTTP.
- `build.zig`: the `run`, `test` and `check` steps. ZLS runs `check` on save.

## License

soontm..
