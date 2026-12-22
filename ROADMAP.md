# Roadmap

We are building an open, non-commercial listening tracker: record what you play,
see complete statistics, and find music and people that match your taste.

`femme` is the working name of this API. The product name and logo are undecided.

A milestone is done when its "Done when" line is true and the full check passes.

## 0. Foundation

- [ ] HTTP server, PostgreSQL and migrations
- [ ] Tests against a real database and real HTTP
- [ ] Deliberate-bug checks that prove the tests catch mistakes

Done when: a fresh clone passes `check`, locally and in CI.

## 1. Accounts

- [ ] Register, sign in, sign out, change password, delete account
- [ ] API tokens for music players, which can be revoked
- [ ] Private profile switch

Done when: a revoked token stops working at once, and a private profile looks like a missing one.

## 2. Scrobbling

- [ ] Now playing and scrobbles through our own API
- [ ] ListenBrainz-compatible submissions
- [ ] Last.fm-compatible submissions
- [ ] Safe retries: sending a play twice stores it once

Done when: one play sent through all three protocols appears once.

## 3. Statistics

- [ ] Total plays and total listening time
- [ ] Top artists, albums, tracks, countries and years for any period
- [ ] Activity by hour, day, week and month in the user's time zone
- [ ] Listening streaks

Done when: every number matches a history worked out by hand.

## 4. Music metadata

- [ ] Genres, release year, country and duration from MusicBrainz
- [ ] Our own MusicBrainz mirror, with the public service as fallback
- [ ] Top genres

Done when: metadata fills in by itself after a scrobble and recovers from MusicBrainz outages.

## 5. Discovery

- [ ] Artist and track recommendations, with the reason for each
- [ ] People with similar taste and a shared-taste percentage
- [ ] Genre pages with top artists and related genres

Done when: a new user with 20 plays gets recommendations, and private users never appear.

## 6. Cover art

- [ ] Album and artist images from liebe
- [ ] Cover Art Archive as second source, then a placeholder

Done when: every known album and artist returns an image, even with all sources offline.

## 7. First release

- [ ] Tested with real music players
- [ ] Load test with no lost or duplicated plays
- [ ] Complete API documentation

## Not scheduled

- Website and mobile apps (separate projects)
- Importing history from Last.fm, ListenBrainz or Spotify
- Password recovery, which needs an email address on the account
- Following friends, comments and shared playlists

## Open decisions

- Product name and logo
- Where to host the API and the MusicBrainz mirror
