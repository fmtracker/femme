# femme

fmtracker's api

## Running

```sh
make dev    # PostgreSQL, migrations, serve and worker; needs devenv
make        # list the other commands
```

On a server, set the variables below and run the parts yourself:

```sh
femme migrate    # apply migrations; serve and worker refuse to start without
femme serve      # HTTP on 127.0.0.1:5882, TLS belongs to a reverse proxy
femme worker     # MusicBrainz metadata, taste and recommendations
```

Or build an image:

```sh
docker build -t femme .
docker run --rm --env-file .env femme migrate
docker run -d --restart unless-stopped --env-file .env -p 127.0.0.1:5882:5882 femme
docker run -d --restart unless-stopped --env-file .env femme worker
```

Where a host cannot pass an argument, set `FEMME_COMMAND=worker` or `FEMME_COMMAND=migrate` instead.

`.env` holds the variables below as `NAME=value`, without quotes. Inside a container, `127.0.0.1` is the
container itself, so `FEMME_DATABASE_URL` needs an address that reaches PostgreSQL from there.

Rate limits count by client address. Behind a reverse proxy without `FEMME_TRUST_PROXY=1`, every
visitor has the proxy's address and shares one limit. A bot or server-rendered website calls from
one address, so all its users share one limit. More keys from one address do not raise it.

| Variable | Default |
|---|---|
| `FEMME_DATABASE_URL` | required |
| `FEMME_LISTEN` | `127.0.0.1:5882` |
| `FEMME_DB_POOL` | `16` |
| `FEMME_CORS_ORIGIN` | unset, CORS off |
| `FEMME_TRUST_PROXY` | `0`; `1` takes the client address from `X-Forwarded-For`. **Set `1` behind a reverse proxy** |
| `FEMME_WEB_URL` | unset; needed for the Last.fm desktop sign-in |
| `FEMME_PUBLIC_URL` | unset; this server's address as clients see it, such as `https://api.example.org`. Without it, Last.fm responses have no images or links |
| `FEMME_MB_MIRROR_URL` | unset |
| `FEMME_MB_PUBLIC_URL` | `https://musicbrainz.org` |
| `FEMME_MB_MIN_INTERVAL_MS` | `1100` |
| `FEMME_LIEBE_URL` | `http://127.0.0.1:8080` |
| `FEMME_CAA_URL` | `https://coverartarchive.org` |
| `FEMME_ANON_RATE` | `120` reads per minute and address without a token; `0` is no limit |
| `FEMME_KEY_RATE` | `600` reads per minute and address with an API key; `0` is no limit |

## Third-party apps

A developer registers an app with `POST /v1/me/apps` and gets a `client_id`. It is the public
API key. There is no secret, so nothing has to be hidden in a program or typed in by its users.

- Web and desktop apps: OAuth 2.0 authorization code with PKCE (S256), starting at `/oauth/authorize`.
- Bots, TVs and terminal players: the device flow, starting at `/oauth/device_authorization`.
- Scopes: `scrobble`, which also allows loving music and setting your own covers, and `read:private`.
  No scope reaches account management.
- Tokens come from `/oauth/token` and last until the user or the app revokes them.

The website named by `FEMME_WEB_URL` serves the consent pages `/oauth/authorize` and
`/oauth/device`. Apps that call the API from a browser on another origin need
`FEMME_CORS_ORIGIN=*`.

Players: ListenBrainz-compatible ones take the server's base URL and an API token from
`POST /v1/me/tokens`. Last.fm-compatible ones take `<base>/2.0/`. Every route is in
`openapi/openapi.yaml`, served at `/openapi.yaml`.

Web Scrobbler takes the whole address: in its ListenBrainz account settings, set the API URL to
`<base>/listenbrainz` and the token to one from `POST /v1/me/tokens`. Browsers may call this
route and `/1/submit-listens` from any origin, also without `FEMME_CORS_ORIGIN`. Its love button
always goes to listenbrainz.org, so it does not reach femme.

## Reading often

Reads without a token are counted per address and minute. Each one says where you stand:

| Header | Meaning |
|---|---|
| `X-RateLimit-Limit` | reads allowed per minute |
| `X-RateLimit-Remaining` | reads left in this minute |
| `X-RateLimit-Reset-In` | seconds until the count starts over |
| `Retry-After` | on a refused read, seconds to wait |

Reads with a user's token have no limit and no such headers. A browser that read the same address
without a token before can still show the old ones, so ignore them when you send a token. Cover art is
not counted.

A successful `GET` of `/v1` or `/2.0/` also has an `ETag`, except for art, exports and streams. Send its
value back as `If-None-Match`, and the answer is an empty `304` while nothing has changed. That saves the
download, but it still counts as a read. Browsers do this by themselves.

## Live now playing

`GET /v1/users/{username}/now-playing` is a stream of server-sent events, so a widget needs no polling:

```js
const live = new EventSource("https://api.example.org/v1/users/ada/now-playing")
live.addEventListener("now_playing", (event) => show(JSON.parse(event.data))) // null when nothing plays
```

The first event comes at once, and another within about a second of each change. A private
profile needs an `Authorization` header with a token that may read it. The `EventSource` of a browser
cannot send one, so use `fetch` there and read the body as it arrives, or a client on a server. One
address can hold 20 streams, and all of them together at most 4000. Each stream is an open file, so the
server takes fewer when its limit (`ulimit -n`) is below 4700. A page on another website needs `FEMME_CORS_ORIGIN`.

## Your own covers

A player can send an image for music no art source knows. Add `cover`, a base64 JPEG, PNG or WebP
image, to a play in `POST /v1/scrobbles` or to `PUT /v1/now-playing`. `PUT /v1/me/covers/{track}`
takes the image itself as the body.

The cover shows on that user's plays of the track, in our API and in `user.getRecentTracks`. Other
users keep the usual art.

An image is at most 1 MB, one user's covers 100 MB, and a user can send 500 new images an hour. A
cover past these limits is refused and its play is stored. So is every cover after the first 50 of a
request. A request over 2 MB is refused whole, so send plays with covers a few at a time.

## Your data

`GET /v1/me/export` returns everything you have in one file, with one JSON object per line: your
plays, loves, corrections and covers. `POST /v1/me/imports` takes a file of at most 32 MB and 500,000
entries back in:

| From | What to send |
|---|---|
| femme | The export |
| ListenBrainz | The files in `listens/` of the ZIP archive, joined: `cat listens/*/*.jsonl > history.jsonl` |
| Spotify | Each `Streaming_History_Audio_*.json` of the extended streaming history |
| Last.fm | The CSV file of an export tool, see below |
| Anything else | One JSON object per line with `artist`, `title` and `listened_at` in Unix seconds, and optionally `album`, `album_artist`, `duration_ms` and `played_ms` |

```sh
split -C 30M history.jsonl part-      # a larger file with one object per line
curl -H "Authorization: Bearer $TOKEN" --data-binary @part-aa <base>/v1/me/imports
```

Last.fm has no export button. Its help page lists free tools, run by other people, that save your
history as a file. We read what these write:

- [lastfm.ghan.nl/export](https://lastfm.ghan.nl/export/) and
  [mainstream.ghan.nl](https://mainstream.ghan.nl/export.html), which keep the exact time. Pick
  **Scrobbles** and **CSV**. For loved tracks pick **JSON**. Their CSV looks like a history without
  any album, so a CSV file without one is refused. Such a history needs JSON too.
- [lastfm-to-csv](https://benjaminbenben.com/lastfm-to-csv/), which keeps only the minute.

Use the file of one tool, not of both. A large CSV file can be split like the one above. femme never
reads your history from Last.fm itself: the terms of its API do not allow keeping a copy.

The answer has an `id`. `GET /v1/me/imports/{id}` shows how far the worker is, so `femme worker` must
run. Sending a file again adds nothing. A play from another service within 30 seconds of another play of
the same track counts as the same play, or within a minute when the imported file has only the
minute. From Spotify, plays under 30 seconds, podcasts and private sessions are left out. Covers in an
export count against the limits under "Your own covers".

A user can have one export or upload under way, an address two, and the server four. Another one gets `429` and
can try again later.

Three ways to fix history, all with a session token:

- `PATCH /v1/scrobbles/{id}` gives one play other names. A name that a correction replaces is
  replaced here too.
- `POST /v1/me/corrections` always replaces the name of an artist, album or track, in past and new
  plays. Deleting a correction does not bring the old names back.
- `DELETE /v1/scrobbles` deletes all plays that match a filter, such as `?artist=12` or
  `?source=import`.

Artists with several names, such as "Ke$ha" and "Kesha", become one artist for everyone. femme joins
them when both have the same MusicBrainz id, and MusicBrainz lists the other name as an alias or the
names differ in punctuation only. Plays, loves and covers move to the name MusicBrainz uses. The old
name and the old id go on finding the artist. A user cannot opt out of it, but can give the artist
another name with a correction. If MusicBrainz was wrong, `femme split <old artist id>` takes the two
apart for good. Plays sent under the old name since then stay where they are.

## Last.fm-compatible reads

Reading is free for everyone and stays free. Apps written for Last.fm can read from `<base>/2.0/`
when they let you change the server address:

- `user.getInfo`, `user.getRecentTracks`, `user.getTopArtists`, `user.getTopAlbums`,
  `user.getTopTracks`, `user.getTopTags` and `user.getLovedTracks`
- `artist.getInfo`, `album.getInfo` and `track.getInfo`, by name or MusicBrainz ID
- `artist.search`, `album.search` and `track.search`

Any `api_key` works. An app's `client_id` raises the read limit, and a session key `sk` removes it.

| App | Where to set the address |
|---|---|
| Pano Scrobbler | Add a GNU FM account with the API address `<base>/2.0/` |
| multi-scrobbler | Libre.fm client or source with `urlBase` set to `<base>/2.0/`. Needs HTTPS |
| pylast | Pass `ws_server=("<host>", "/2.0/")` to `_Network`. Needs HTTPS |

Desktop and web sign-in need the page `/connect/lastfm` at `FEMME_WEB_URL`. It gets either `token`,
to send to `POST /v1/me/lastfm/approve`, or `cb` and `api_key`, to send to
`POST /v1/me/lastfm/authorize`. Any site can ask with `cb`, so the page must show the host of that
address before the user approves, and warn when the address is plain `http`.

A sign-in token works only with the `api_key` that asked for it. In a web app that lets you choose the
key, such as multi-scrobbler, use a long random one. This protects a token seen in the callback address
alone. If you open the app itself over plain `http`, someone watching the network can see the key too.
To prevent that, open the app over HTTPS, or at `localhost` on the same computer.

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
- `src/db/migrations/`: applied by `migrate`. Search needs PostgreSQL's `pg_trgm` extension, which
  `migrate` creates; the database user needs `CREATE` on the database for that.
- `src/scrobbles.zig`: the only writer of scrobbles; all three protocols go through it.
- `src/api/`: one file per group of routes.
- `tests/`: integration tests over a real database and real HTTP.
- `build.zig`: the `run`, `test` and `check` steps. ZLS runs `check` on save.

## License

soontm..
