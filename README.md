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
docker run -d --restart unless-stopped --env-file .env -p 127.0.0.1:5882:5882 -v femme:/data femme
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
| `FEMME_CAA_URL` | `https://coverartarchive.org` |
| `FEMME_DEEZER_URL` | `https://api.deezer.com` |
| `FEMME_ITUNES_URL` | `https://itunes.apple.com` |
| `FEMME_TIDAL_AUTH_URL` | `https://auth.tidal.com` |
| `FEMME_TIDAL_API_URL` | `https://openapi.tidal.com/v2` |
| `FEMME_TIDAL_CLIENT_ID` | unset; see [Cover art](#cover-art) |
| `FEMME_TIDAL_CLIENT_SECRET` | unset |
| `FEMME_SPOTIFY_CLIENT_ID` | unset |
| `FEMME_SPOTIFY_CLIENT_SECRET` | unset |
| `FEMME_SPOTIFY_STATE` | unset, `/data/state.json` in the Docker image; a file |
| `FEMME_ANON_RATE` | `120` reads per minute and address without a token; `0` is no limit |
| `FEMME_S3_ENDPOINT` | unset; an S3-compatible service for images users send, see [below](#images-in-a-bucket) |
| `FEMME_S3_BUCKET` | unset |
| `FEMME_S3_REGION` | `us-east-1`; some services want `auto` or their own name |
| `FEMME_S3_ACCESS_KEY_ID` | unset |
| `FEMME_S3_SECRET_ACCESS_KEY` | unset |
| `FEMME_KEY_RATE` | `600` reads per minute and address with an API key; `0` is no limit |
| `FEMME_CONNECTIONS_KEY` | unset; see [Connected accounts](#connected-accounts) |

## Cover art

`serve` asks these for the image of an album or artist, and sends the first it gets:

1. Spotify, for an album someone with a [connected account](#connected-accounts) played. The address of the
   cover comes with the play, so this needs no credentials and no search.
2. Deezer.
3. Tidal, with `FEMME_TIDAL_CLIENT_ID` and `FEMME_TIDAL_CLIENT_SECRET` of an app from
   [developer.tidal.com](https://developer.tidal.com).
4. iTunes, for albums, at most 20 searches a minute. It needs no credentials.
5. The Cover Art Archive, for albums with an id at MusicBrainz.
6. A search at Spotify, with `FEMME_SPOTIFY_CLIENT_ID` and `FEMME_SPOTIFY_CLIENT_SECRET`.

Only what has the same artist and title counts. Another edition, or an artist whose name is written in another
script, waits until all others were asked. The gray image Deezer has for what has no picture does not count.
An artist that was merged from several is also searched for by up to three of the other names, but not at Spotify.

Spotify bans an app for about a day when it searches too much. So there are at most 200 searches in 24
hours, and one every 10 seconds after a burst of 10. What they found is remembered for 30 days, or 7 when
that was nothing. `FEMME_SPOTIFY_STATE` names a file that keeps all this across restarts. In Docker, mount
a volume on `/data`.

Images stay in memory for 24 hours, at most 64 MiB of them. A source that answers 429 is left alone for as
long as it asks.

This was a service of its own, liebe. To move from it:

| liebe | femme |
|---|---|
| `APPLE_MUSIC_TOKEN` | gone; Apple Music is not asked any more |
| `SPOTIFY_CLIENT_ID` | `FEMME_SPOTIFY_CLIENT_ID` |
| `SPOTIFY_CLIENT_SECRET` | `FEMME_SPOTIFY_CLIENT_SECRET` |
| `LIEBE_STATE` | `FEMME_SPOTIFY_STATE`; the file stays as it is |
| `LIEBE_ADDR`, `LIEBE_CORS_ORIGINS` | gone; `FEMME_LISTEN` and `FEMME_CORS_ORIGIN` count |

`FEMME_LIEBE_URL` is gone too.

## Connected accounts

Users can connect their Spotify account. The worker then stores what they play there, and they can show
the account on their profile.

Spotify lets a Personal app serve its owner and five others, so each user makes their own app and enters
its client id. Its redirect URI is `<FEMME_WEB_URL>/settings/connections/spotify`. The owner of an app
needs Spotify Premium. No client secret is involved. Everyone has to connect again after six months.

`serve` needs `FEMME_WEB_URL`. `serve` and `worker` need the same `FEMME_CONNECTIONS_KEY`, 64 hex digits
such as `openssl rand -hex 32` makes. It encrypts the tokens in the database, so keep it out of the
backups. When it is lost, everyone has to connect again.

The worker asks every 3 minutes for someone who is listening and every 15 minutes for others. When Spotify
limits an app, the worker leaves that app alone for as long as it is told.

## Images in a bucket

Avatars, banners and the covers users set are kept in the database, or in a bucket when the
`FEMME_S3_` variables are set. Give `serve` and `worker` the same values. Set all of them but the
region, or femme does not start. The bucket can stay private: femme reads the images itself, and their
addresses are the same either way. The key needs to read, write and delete objects.

The worker moves images that are already in the database to the bucket, and deletes objects nothing uses
any more, so it must run. There is no way back built in: once images are in the bucket, femme needs it to
show them. Back it up along with the database.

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
`<base>/webscrobbler` and the token to one from `POST /v1/me/tokens`. Browsers may call this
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
request. A request over 2 MB is refused whole, so send plays with covers a few at a time. The server
takes 32 requests over 64 KB at once, and answers more with a 503.

## Profiles

`PATCH /v1/me` sets a display name and changes the username. Tokens, plays and everything else stay.
The old username is free for anyone at once, and links to it stop working. A username can change 5
times a day.

It also sets `about`, up to 10,000 characters that the profile returns exactly as they were typed. It is
meant for Markdown with HTML in it. **femme does not make it safe**: an app that shows it as HTML must
sanitize it first.

`accent` is the color of the profile: `default` for the site's own, `banner` for the color of the
banner, or a color such as `#ffb454`. Pure black and white are refused. femme does not look into
images: an app that sets a banner works out its color and sends it as `banner_color`. A new banner
starts without one. The profile returns the result as `accent_color`, or null for the site's own.

`country` is a two-letter code such as `SE`, and `widget` says how a profile shows what its user is
playing. With `"visibility": "me"` nobody else can read it, neither from the profile nor from the stream,
the activity of followed people or the Last.fm API. A finished play is in the history as always.

`PUT /v1/me/avatar`, `PUT /v1/me/banner` and `PUT /v1/me/background` take a JPEG, PNG, WebP or GIF image of at most 2 MB as the
body. It can be animated.

`layout` is the blocks of the profile in their order, each once and with a width: `full`, `wide`, `half` or
`narrow`. An empty one goes back to the standard blocks. femme only keeps it: what a block shows and what
the standard ones are is up to the app that draws the profile.

`PUT /v1/me/pins` sets what is pinned on a profile: up to 12 albums in an order, and one track, each
with a note of up to 300 characters. It replaces all pins there were. When albums or tracks turn out to
be one, the pins follow, and so they do with a user's own corrections.

Signed-in users can leave shouts of up to 1000 characters on a profile, 30 an hour. The writer and
the owner of the profile can delete them. A private user cannot shout at others, and what they wrote
before turning private is hidden while they are.

## Admins

Owners change accounts, music, settings and limits while femme runs, and choose who else is an admin. Moderators look after content and suspensions. Nobody sees what a private user plays. Make the first owner on the server:

```sh
femme admin <username>
```

After that they add and remove each other with `/v1/admin/admins`. The last owner cannot be removed. A limit set there counts before the variable of the same purpose, such as `FEMME_ANON_RATE`.

## Following and playlists

`PUT /v1/me/following/{username}` follows someone and `DELETE` stops it. `GET /v1/me/following/activity`
says what each of them plays now, or played last. Private users are missing from every list and count.

A playlist holds up to 1000 tracks, each once. `POST /v1/playlists/{id}/invite` gives its owner a key.
Whoever sends that key to `POST /v1/playlists/{id}/members` can add, move and remove tracks too, and
leave again. A new key ends the old one. A playlist marked private shows only to its owner, its
members and whoever has the key. One user can have 200 playlists, and a playlist 50 members.

When two artists turn out to be one, their tracks are joined in playlists too. A user's own
corrections do not change playlists, which can belong to several people.

## Your data

`GET /v1/me/export` returns everything you have in one file, with one JSON object per line: your
plays, loves, corrections, covers, pictures, the shouts you wrote, whom you follow, your playlists
and your pins. An import skips the last five. `POST /v1/me/imports` takes a file of at most 32 MB and 500,000
entries back in:

| From | What to send |
|---|---|
| femme | The export |
| ListenBrainz | The files in `listens/` of the ZIP archive, joined: `cat listens/*/*.jsonl > history.jsonl` |
| Spotify | Each `Streaming_History_Audio_*.json` of the extended streaming history |
| Apple Music | `Apple Music - Play History Daily Tracks.csv`, from the data Apple sends you |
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

Apple's file has a row per track and day, with the hours, which we take as UTC, and the number of
plays. Each play lands at a made-up minute of such an hour. So a play that is here already from another
service is not recognized: do not import the same months from both. Plays under 30 seconds on average
count for less, and rows with only skips, without "Artist - Title" or marked to be ignored for
recommendations are left out.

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

With Nix, `direnv allow` (or `devenv shell`) gives you Go, sqlc and the git hooks.
Without Nix, install Go, `sqlc`, `shellcheck`, `typos` and PostgreSQL 17.

```sh
check fast                   # gofmt + go vet, quick tier (scripts/check.sh fast)
check                        # full gate: format, shellcheck, typos, sqlc diff, build, tests; once before hand-back
check tests                  # half of the gate, as in CI; the other half is `check build`
go run ./cmd/femme <args>
sqlc generate                # after changing internal/db/queries or a migration
scripts/with-postgres.sh go test ./...   # tests need a real PostgreSQL
scripts/mutation-check.sh    # deliberate bugs in tests/mutations must each be caught
scripts/bench-stats.sh       # statistics p95 budget
scripts/load-test.sh         # 200 concurrent submitting clients for 60 s
```

## Layout

- `cmd/femme/`: the commands.
- `internal/db/queries/`: all SQL, from which sqlc writes the Go code in `internal/db/`.
- `internal/db/migrations/`: applied by `migrate`, with goose. Never change one that was released: its
  checksum is stored, and `migrate` refuses it. Search needs PostgreSQL's `pg_trgm` extension, which
  `migrate` creates; the database user needs `CREATE` on the database for that.
- `internal/scrobbles/`: the only writer of scrobbles; all three protocols go through it.
- `internal/api/`: one file per group of routes.
- `internal/compat/`: how requests are read and answers written, where that is stricter or looser than
  Go's own packages.
- `tests/`: integration tests over a real database and real HTTP.

## License

soontm..
