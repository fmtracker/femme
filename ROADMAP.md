# Roadmap

We are building an open, non-commercial listening tracker: record what you play,
see complete statistics, and find music and people that match your taste.

`femme` is the API of [fmtracker](https://fm.elisiei.cc). The website is a separate project.

A milestone is done when its "Done when" line is true and the full check passes.

## 0. Foundation

- [x] HTTP server, PostgreSQL and migrations
- [x] Tests against a real database and real HTTP
- [x] Deliberate-bug checks that prove the tests catch mistakes

Done when: a fresh clone passes `check`, locally and in CI.

## 1. Accounts

- [x] Register, sign in, sign out, change password, delete account
- [x] API tokens for music players, which can be revoked
- [x] Private profile switch

Done when: a revoked token stops working at once, and a private profile looks like a missing one.

## 2. Scrobbling

- [x] Now playing and scrobbles through our own API
- [x] ListenBrainz-compatible submissions
- [x] Last.fm-compatible submissions
- [x] Safe retries: sending a play twice stores it once

Done when: one play sent through all three protocols appears once.

## 3. Statistics

- [x] Total plays and total listening time
- [x] Top artists, albums, tracks, countries and years for any period
- [x] Activity by hour, day, week and month in the user's time zone
- [x] Listening streaks

Done when: every number matches a history worked out by hand.

## 4. Music metadata

- [x] Genres, release year, country and duration from MusicBrainz
- [x] A cache of MusicBrainz in place of our own mirror, with the public service as fallback
- [x] Top genres

Done when: metadata fills in by itself after a scrobble and recovers from MusicBrainz outages.

## 5. Discovery

- [x] Artist and track recommendations, with the reason for each
- [x] People with similar taste and a shared-taste percentage
- [x] Genre pages with top artists and related genres

Done when: a new user with 20 plays gets recommendations, and private users never appear.

## 6. Cover art

- [x] Album and artist images from Apple Music, Deezer and Spotify
- [x] Cover Art Archive as second source, then a placeholder
- [x] Covers a user supplies for their own plays

Done when: every known album and artist returns an image, even with all sources offline.

## 7. First release

- [x] Tested with real music players
- [x] Load test with no lost or duplicated plays
- [x] Complete API documentation

## 8. Third-party apps

- [x] App registration with a public API key and no secret
- [x] OAuth 2.0 sign-in with PKCE, and the device flow for bots and terminal players
- [x] Scopes, revocation and read limits

Done when: an app can sign a user in without any secret and can do only what the user approved.

## 9. Last.fm-compatible reads

- [x] Profile, recent tracks, top lists and genres of a user
- [x] Artist, album and track details by name or MusicBrainz ID
- [x] Clearing what is playing, and history between two times
- [x] Web sign-in with a callback address
- [ ] Tested with real apps

Done when: an app made for Last.fm shows a user's history and top lists from this server.

## 10. Loves, search and personal context

- [x] Loving artists, albums and tracks, which shapes recommendations
- [x] Search, and lookup by name or MusicBrainz ID
- [x] The caller's own plays, first and last listen and love on every item

Done when: an app can find any known artist, album or track and show the user's own history with it.

## 11. Taking data out and in, and fixing it

- [x] One file with everything a user has
- [x] Import of that file, ListenBrainz exports and Spotify's extended streaming history
- [x] Import of the files that export tools for Last.fm write
- [x] Editing a play, deleting many at once, and names that are always corrected
- [x] One artist for all the names MusicBrainz knows it by

Done when: a user can move to another server with one file, and a wrong name can be fixed once and for all.

## 12. Live updates

- [x] A stream of what a user is playing
- [ ] Webhooks, which need protection against calls into our own network

Done when: a now-playing widget updates by itself without polling.

## 13. Cheap and predictable reads

- [x] What is left of the limit, on every counted read
- [x] No download when nothing changed

Done when: an app can poll without guessing its limit or fetching the same data twice.

## 14. Profiles

- [x] Display names, avatars, banners, a text about the user, and changing the username
- [x] Shouts: short public messages on a profile
- [x] A country, and how a profile shows what its user is playing

Done when: a user can make a profile their own, and remove what others write on it.

## 15. People and playlists

- [x] Following others, and what they play now or played last
- [x] Playlists, which others join through an invitation and change together

Done when: two people can build a playlist together, and a private user shows up in nobody's lists.

## 16. Connected accounts

- [x] Plays read from a connected Spotify account
- [x] Connected accounts on the profile, for those who want that

Done when: someone who connects an account scrobbles without installing anything.

## Not scheduled

- Mobile apps (separate projects)
- Password recovery, which needs an email address on the account
