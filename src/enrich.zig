//! Fills the catalog from MusicBrainz. The matching rules here decide the quality of all metadata.
//!
//! Every step fetches first and then writes its results in one transaction, never holding a
//! transaction during HTTP.
const std = @import("std");
const pg = @import("pg");
const App = @import("app.zig").App;
const catalog = @import("catalog.zig");
const db = @import("db/db.zig");
const redirects = @import("redirects.zig");
const scrobbles = @import("scrobbles.zig");
const taste = @import("taste.zig");
const musicbrainz = @import("musicbrainz.zig");
const upstream = @import("upstream.zig");

const log = std.log.scoped(.enrich);
const Allocator = std.mem.Allocator;

/// The track we are looking for: names or their match keys, depending on the function.
pub const Wanted = struct { title: []const u8, artist: []const u8, album: ?[]const u8 = null, duration_ms: ?i32 = null };

/// One search result, its names already reduced to match keys.
pub const Candidate = struct {
    title: []const u8,
    credit: []const u8,
    first_artist: []const u8,
    albums: []const []const u8 = &.{},
    duration_ms: ?i64 = null,
    disambiguation: []const u8 = "",
    first_release_date: []const u8 = "",
    score: i64 = 0,
};

/// The best candidate with exactly our title and artist. In order: on our album, within 5 s of our
/// duration, no disambiguation, released first, scored highest. The top search hit is often a live take.
pub fn pickRecording(wanted: Wanted, candidates: []const Candidate) ?usize {
    var best: ?usize = null;
    for (candidates, 0..) |candidate, i| {
        if (!std.mem.eql(u8, candidate.title, wanted.title)) continue;
        if (!std.mem.eql(u8, candidate.credit, wanted.artist) and !std.mem.eql(u8, candidate.first_artist, wanted.artist)) continue;
        if (best == null or better(wanted, candidate, candidates[best.?])) best = i;
    }
    return best;
}

fn better(wanted: Wanted, a: Candidate, b: Candidate) bool {
    const a_album = onAlbum(wanted, a);
    if (a_album != onAlbum(wanted, b)) return a_album;
    const a_close = closeDuration(wanted, a);
    if (a_close != closeDuration(wanted, b)) return a_close;
    const a_plain = a.disambiguation.len == 0;
    if (a_plain != (b.disambiguation.len == 0)) return a_plain;
    if (!std.mem.eql(u8, a.first_release_date, b.first_release_date)) {
        if (a.first_release_date.len == 0 or b.first_release_date.len == 0) return b.first_release_date.len == 0;
        // ISO dates, so text order is time order.
        return std.mem.order(u8, a.first_release_date, b.first_release_date) == .lt;
    }
    return a.score > b.score;
}

fn onAlbum(wanted: Wanted, candidate: Candidate) bool {
    const album = wanted.album orelse return false;
    for (candidate.albums) |title| if (std.mem.eql(u8, title, album)) return true;
    return false;
}

fn closeDuration(wanted: Wanted, candidate: Candidate) bool {
    const ours = wanted.duration_ms orelse return false;
    const theirs = scrobbles.validDuration(candidate.duration_ms) orelse return false;
    return @abs(theirs - ours) <= 5000;
}

pub const Credit = struct { name: []const u8, joinphrase: []const u8 = "", artist: struct { id: []const u8, name: []const u8 } };
pub const Genre = struct { name: []const u8, count: i64 = 0 };
pub const ReleaseGroup = struct { id: []const u8, title: []const u8, @"first-release-date": []const u8 = "", genres: []const Genre = &.{} };
pub const Release = struct { @"release-group": ?ReleaseGroup = null };
pub const Recording = struct {
    id: []const u8,
    title: []const u8,
    score: i64 = 0,
    length: ?i64 = null,
    disambiguation: []const u8 = "",
    @"first-release-date": []const u8 = "",
    @"artist-credit": []const Credit = &.{},
    releases: []const Release = &.{},
    genres: []const Genre = &.{},
};
pub const Search = struct { recordings: []const Recording = &.{} };

/// `match_key` of each name, computed by the database so it agrees with the catalog.
fn matchKeys(conn: *pg.Conn, arena: Allocator, names: []const []const u8) ![]const []const u8 {
    const Row = struct { key: []const u8 };
    const rows = try db.all(Row, conn, arena, "select match_key(name) from unnest($1::text[]) with ordinality as u(name, n) order by n", .{names});
    const keys = try arena.alloc([]const u8, rows.len);
    for (rows, keys) |row, *key| key.* = row.key;
    return keys;
}

/// The artists as the recording names them together.
fn creditText(arena: Allocator, recording: Recording) ![]const u8 {
    var credit: std.ArrayList(u8) = .empty;
    for (recording.@"artist-credit") |part| {
        try credit.appendSlice(arena, part.name);
        try credit.appendSlice(arena, part.joinphrase);
    }
    return credit.items;
}

/// Whether `recording` has our title and one of its artists, or all together, is ours. This also
/// knows the artists' own names, since a credit can use another.
fn isOurs(conn: *pg.Conn, arena: Allocator, track: Enricher.DueTrack, recording: Recording) !bool {
    var names: std.ArrayList([]const u8) = .empty;
    try names.appendSlice(arena, &.{ track.title, track.artist, recording.title, try creditText(arena, recording) });
    for (recording.@"artist-credit") |part| try names.appendSlice(arena, &.{ part.name, part.artist.name });
    const keys = try matchKeys(conn, arena, names.items);
    if (!std.mem.eql(u8, keys[0], keys[2])) return false;
    for (keys[3..]) |key| if (std.mem.eql(u8, key, keys[1])) return true;
    return false;
}

/// `pickRecording` for raw names and search results.
pub fn pickFrom(conn: *pg.Conn, arena: Allocator, wanted: Wanted, recordings: []const Recording) !?usize {
    // All names go to the database in one call: ours, then title, credit, first artist and albums of each result.
    var names: std.ArrayList([]const u8) = .empty;
    try names.appendSlice(arena, &.{ wanted.title, wanted.artist, wanted.album orelse "" });
    for (recordings) |recording| {
        const first = if (recording.@"artist-credit".len > 0) recording.@"artist-credit"[0].name else "";
        try names.appendSlice(arena, &.{ recording.title, try creditText(arena, recording), first });
        for (recording.releases) |release| try names.append(arena, if (release.@"release-group") |group| group.title else "");
    }
    const keys = try matchKeys(conn, arena, names.items);

    const candidates = try arena.alloc(Candidate, recordings.len);
    var next: usize = 3;
    for (recordings, candidates) |recording, *candidate| {
        candidate.* = .{
            .title = keys[next],
            .credit = keys[next + 1],
            .first_artist = keys[next + 2],
            .albums = keys[next + 3 ..][0..recording.releases.len],
            .duration_ms = recording.length,
            .disambiguation = recording.disambiguation,
            .first_release_date = recording.@"first-release-date",
            .score = recording.score,
        };
        next += 3 + recording.releases.len;
    }
    return pickRecording(.{
        .title = keys[0],
        .artist = keys[1],
        .album = if (wanted.album != null) keys[2] else null,
        .duration_ms = wanted.duration_ms,
    }, candidates);
}

fn year(date: []const u8) ?i16 {
    if (date.len < 4) return null;
    const value = std.fmt.parseInt(i16, date[0..4], 10) catch return null;
    return if (value > 0) value else null;
}

/// Appends a Lucene phrase `field:"value"`.
fn phrase(arena: Allocator, out: *std.ArrayList(u8), field: []const u8, value: []const u8) !void {
    try out.appendSlice(arena, field);
    try out.appendSlice(arena, ":\"");
    for (value) |c| {
        if (c == '\\' or c == '"') try out.append(arena, '\\');
        try out.append(arena, c);
    }
    try out.append(arena, '"');
}

fn searchPath(arena: Allocator, entity: []const u8, query: []const u8, limit: u32) ![]const u8 {
    var path: std.ArrayList(u8) = .empty;
    try path.print(arena, "/ws/2/{s}?query=", .{entity});
    try upstream.encode(arena, &path, query);
    try path.print(arena, "&limit={d}&fmt=json", .{limit});
    return path.items;
}

const recording_includes = "?inc=artist-credits+releases+release-groups+genres&fmt=json";

/// A lookup of `id`, which came from a client or the service and is checked before it enters a URL.
fn lookupPath(arena: Allocator, entity: []const u8, id: []const u8, suffix: []const u8) ![]const u8 {
    if (id.len != 36) return error.BadResponse;
    for (id) |c| if (!std.ascii.isHex(c) and c != '-') return error.BadResponse;
    return std.fmt.allocPrint(arena, "/ws/2/{s}/{s}{s}", .{ entity, id, suffix });
}

const ArtistInfo = struct {
    id: ?[]const u8 = null,
    name: []const u8 = "",
    aliases: []const struct { name: []const u8 } = &.{},
    country: ?[]const u8 = null,
    area: ?struct { @"iso-3166-1-codes": []const []const u8 = &.{} } = null,
    genres: []const Genre = &.{},

    fn countryCode(info: ArtistInfo) ?[]const u8 {
        const code = info.country orelse code: {
            const area = info.area orelse return null;
            if (area.@"iso-3166-1-codes".len == 0) return null;
            break :code area.@"iso-3166-1-codes"[0];
        };
        return if (code.len == 2) code else null;
    }
};

const GenrePage = struct {
    @"genre-count": usize = 0,
    genres: []const struct { id: []const u8, name: []const u8 } = &.{},
};

const ArtistSearch = struct {
    artists: []const struct {
        id: []const u8,
        name: []const u8,
        country: ?[]const u8 = null,
        tags: []const Genre = &.{},
    } = &.{},
};

/// How long to wait after the given number of earlier failures: 5 s doubling to a day.
const backoff = "now() + least(interval '5 seconds' * power(2, least(enrich_attempts, 20)), interval '24 hours')";

pub const Enricher = struct {
    app: *App,
    client: musicbrainz.Client,
    /// Genre work that failed is not retried before this.
    genres_after: ?std.Io.Timestamp = null,
    /// Finding the next genre to seed reads every play, so it waits until this.
    seed_after: ?std.Io.Timestamp = null,
    /// Where an interrupted import of the genre list continues.
    genre_offset: usize = 0,
    /// Lookups that failed because MusicBrainz was busy or unreachable, since the last report.
    put_off: usize = 0,
    reported: ?std.Io.Timestamp = null,

    pub fn init(app: *App) Enricher {
        return .{ .app = app, .client = .{
            .io = app.io,
            .http = &app.http_client,
            .mirror_url = app.config.mb_mirror_url,
            .public_url = app.config.mb_public_url,
            .min_interval = .fromMilliseconds(app.values().musicbrainz_interval_ms),
        } };
    }

    /// One round: the genre list if stale, then one track, one artist and one genre to seed.
    /// False when there was nothing to do.
    pub fn tick(enricher: *Enricher, arena: Allocator) !bool {
        enricher.reportOutage();
        enricher.client.min_interval = .fromMilliseconds(enricher.app.values().musicbrainz_interval_ms);
        var worked = false;
        if (enricher.reached(enricher.genres_after)) {
            worked = enricher.syncGenres(arena) catch |err| try enricher.delayGenres(err);
        }
        if (try enricher.enrichTrack(arena)) worked = true;
        if (try enricher.enrichArtist(arena)) worked = true;
        if (enricher.reached(enricher.genres_after) and enricher.reached(enricher.seed_after)) {
            enricher.seed_after = std.Io.Timestamp.now(enricher.app.io, .awake).addDuration(.fromSeconds(60));
            if (enricher.seedGenre(arena) catch |err| try enricher.delayGenres(err)) worked = true;
        }
        return worked;
    }

    fn reached(enricher: *Enricher, time: ?std.Io.Timestamp) bool {
        const after = time orelse return true;
        return after.untilNow(enricher.app.io, .awake).nanoseconds >= 0;
    }

    /// Counts a failure on MusicBrainz's side for the next report. False for any other error.
    fn isOutage(enricher: *Enricher, err: anyerror) bool {
        if (err != error.Busy and err != error.Unavailable) return false;
        enricher.put_off += 1;
        return true;
    }

    /// One line per five minutes, however many lookups failed.
    fn reportOutage(enricher: *Enricher) void {
        if (enricher.put_off == 0) return;
        if (enricher.reported) |at| {
            if (at.untilNow(enricher.app.io, .awake).toMilliseconds() < 5 * 60 * 1000) return;
        }
        log.warn("MusicBrainz is busy or unreachable, lookups put off: {d}", .{enricher.put_off});
        enricher.put_off = 0;
        enricher.reported = .now(enricher.app.io, .awake);
    }

    fn delayGenres(enricher: *Enricher, err: anyerror) !bool {
        if (err == error.Canceled) return error.Canceled;
        if (!enricher.isOutage(err)) log.warn("genre work failed: {t}", .{err});
        enricher.genres_after = std.Io.Timestamp.now(enricher.app.io, .awake).addDuration(.fromSeconds(30));
        return false;
    }

    fn getJson(enricher: *Enricher, comptime T: type, arena: Allocator, path: []const u8) !T {
        const body = try enricher.client.get(arena, path);
        return std.json.parseFromSliceLeaky(T, arena, body, .{ .ignore_unknown_fields = true }) catch |err| switch (err) {
            error.OutOfMemory => error.OutOfMemory,
            else => error.BadResponse,
        };
    }

    /// Imports the genre list when it is missing or 30 days old.
    fn syncGenres(enricher: *Enricher, arena: Allocator) !bool {
        const app = enricher.app;
        const Fresh = struct { fresh: bool };
        {
            const conn = try app.pool.acquire();
            defer app.pool.release(conn);
            const state = try db.one(Fresh, conn, arena, "select exists(select 1 from sync_state where key = 'genres' and done_at > now() - interval '30 days')", .{});
            if (state.?.fresh) return false;
        }
        // The public service answers 503 often enough that twenty pages in a row rarely succeed,
        // so each page is stored as it arrives and a failure resumes there.
        while (true) {
            const page = try enricher.getJson(GenrePage, arena, try std.fmt.allocPrint(arena, "/ws/2/genre/all?limit=100&offset={d}&fmt=json", .{enricher.genre_offset}));
            const names = try arena.alloc([]const u8, page.genres.len);
            const mbids = try arena.alloc([]const u8, page.genres.len);
            for (page.genres, names, mbids) |genre, *name, *mbid| {
                name.* = genre.name;
                mbid.* = genre.id;
            }
            const conn = try app.pool.acquire();
            defer app.pool.release(conn);
            _ = try conn.exec("insert into genres (name, mbid) select * from unnest($1::text[], $2::uuid[]) on conflict do nothing", .{ names, mbids });
            enricher.genre_offset += page.genres.len;
            if (page.genres.len == 0 or enricher.genre_offset >= page.@"genre-count") {
                _ = try conn.exec("insert into sync_state (key, done_at) values ('genres', now()) on conflict (key) do update set done_at = now()", .{});
                enricher.genre_offset = 0;
                return true;
            }
        }
    }

    /// Imports the artists MusicBrainz tags with the most played genre not seeded in 90 days, so
    /// there is something to recommend while few people are here. Known artists are left alone.
    fn seedGenre(enricher: *Enricher, arena: Allocator) !bool {
        const app = enricher.app;
        const Due = struct { id: i64, name: []const u8 };
        const genre = blk: {
            const conn = try app.pool.acquire();
            defer app.pool.release(conn);
            break :blk try db.one(Due, conn, arena,
                \\select g.id, g.name from genres g
                \\join track_genres tg on tg.genre_id = g.id
                \\join scrobbles s on s.track_id = tg.track_id
                \\where g.seeded_at is null or g.seeded_at < now() - interval '90 days'
                \\group by g.id order by count(*) desc, g.id limit 1
            , .{}) orelse return false;
        };
        var query: std.ArrayList(u8) = .empty;
        try phrase(arena, &query, "tag", genre.name);
        const search = try enricher.getJson(ArtistSearch, arena, try searchPath(arena, "artist", query.items, 100));

        const conn = try app.pool.acquire();
        defer app.pool.release(conn);
        try conn.begin();
        errdefer db.rollback(conn);
        for (search.artists) |found| {
            const name = catalog.cleanText(found.name) orelse continue;
            if (found.id.len != 36) continue;
            const country = if (found.country) |code| if (code.len == 2) code else null else null;
            var row = try conn.row(
                \\insert into artists (name, name_key, mbid, country, enrich_state) values ($1, text_key($1), $2, $3,
                \\  -- Here under another name already: the lookup of this one joins them.
                \\  case when exists(select 1 from artists where mbid = $2) then 'pending' else 'done' end)
                \\on conflict (name_key) do nothing returning id
            , .{ name, found.id, country }) orelse continue;
            const artist_id = try row.get(i64, 0);
            try row.deinit();

            var names: std.ArrayList([]const u8) = .empty;
            var votes: std.ArrayList(i32) = .empty;
            for (found.tags) |tag| {
                if (tag.count <= 0 or catalog.cleanText(tag.name) == null) continue;
                try names.append(arena, tag.name);
                try votes.append(arena, std.math.cast(i32, tag.count) orelse std.math.maxInt(i32));
            }
            // Only tags that are genres we know.
            _ = try conn.exec(
                \\insert into artist_genres
                \\select $1, g.id, v.votes from unnest($2::text[], $3::int[]) as v(name, votes)
                \\join genres g on g.name = v.name order by v.votes desc, v.name limit 10
                \\on conflict do nothing
            , .{ artist_id, names.items, votes.items });
        }
        _ = try conn.exec("update genres set seeded_at = now() where id = $1", .{genre.id});
        try conn.commit();
        return true;
    }

    const DueTrack = struct {
        id: i64,
        title: []const u8,
        artist_id: i64,
        artist: []const u8,
        /// What most of its plays say.
        duration_ms: ?i32,
        mbid: ?[]const u8,
        album_id: ?i64,
        album: ?[]const u8,
    };

    const Match = struct { recording: Recording, date: []const u8 };

    fn enrichTrack(enricher: *Enricher, arena: Allocator) !bool {
        const app = enricher.app;
        const track = blk: {
            const conn = try app.pool.acquire();
            defer app.pool.release(conn);
            break :blk try db.one(DueTrack, conn, arena,
                \\select t.id, t.title, a.id, a.name, (select mode() within group (order by duration_ms) from scrobbles where track_id = t.id), t.mbid::text, al.id, al.title
                \\from tracks t
                \\join artists a on a.id = t.artist_id
                \\left join lateral (
                \\  select al.id, al.title from scrobbles s join albums al on al.id = s.album_id
                \\  where s.track_id = t.id limit 1) al on true
                \\where t.enrich_state in ('pending', 'no_match') and t.enrich_after <= now()
                \\order by t.enrich_after limit 1
            , .{}) orelse return false;
        };
        enricher.matchTrack(arena, track) catch |err| {
            if (err == error.Canceled) return error.Canceled;
            if (!enricher.isOutage(err)) log.warn("track {d}: {t}", .{ track.id, err });
            _ = try app.pool.exec("update tracks set enrich_after = " ++ backoff ++ ", enrich_attempts = enrich_attempts + 1 where id = $1", .{track.id});
        };
        return true;
    }

    fn find(enricher: *Enricher, arena: Allocator, track: DueTrack) !?Match {
        const app = enricher.app;
        const wanted: Wanted = .{ .title = track.title, .artist = track.artist, .album = track.album, .duration_ms = track.duration_ms };
        if (track.mbid) |mbid| {
            // A client's recording id is trusted only when its names agree with ours.
            const found = enricher.getJson(Recording, arena, try lookupPath(arena, "recording", mbid, recording_includes)) catch |err| switch (err) {
                error.NotFound => null,
                else => return err,
            };
            if (found) |recording| {
                const conn = try app.pool.acquire();
                defer app.pool.release(conn);
                if (try isOurs(conn, arena, track, recording)) return .{ .recording = recording, .date = recording.@"first-release-date" };
            }
        }
        var albums: [2]?[]const u8 = .{ track.album, null };
        for (albums[if (track.album == null) 1 else 0..]) |album| {
            var query: std.ArrayList(u8) = .empty;
            try phrase(arena, &query, "recording", track.title);
            try query.appendSlice(arena, " AND ");
            try phrase(arena, &query, "artist", track.artist);
            if (album) |title| {
                try query.appendSlice(arena, " AND ");
                try phrase(arena, &query, "release", title);
            }
            const search = try enricher.getJson(Search, arena, try searchPath(arena, "recording", query.items, 25));
            const picked = blk: {
                const conn = try app.pool.acquire();
                defer app.pool.release(conn);
                break :blk try pickFrom(conn, arena, wanted, search.recordings) orelse continue;
            };
            const hit = search.recordings[picked];
            const recording = try enricher.getJson(Recording, arena, try lookupPath(arena, "recording", hit.id, recording_includes));
            return .{ .recording = recording, .date = hit.@"first-release-date" };
        }
        return null;
    }

    fn matchTrack(enricher: *Enricher, arena: Allocator, track: DueTrack) !void {
        const found = try enricher.find(arena, track);
        const conn = try enricher.app.pool.acquire();
        defer enricher.app.pool.release(conn);
        try conn.begin();
        errdefer db.rollback(conn);
        // An admin who merges or renames takes the same rows in another order.
        _ = try conn.exec("select pg_advisory_xact_lock_shared(72181)", .{});
        // The users first, as in every write.
        _ = try conn.exec(taste.holding("select user_id from scrobbles where track_id = $1 union select user_id from loves where kind = 'tracks' and item_id = $1") ++
            "update users u set taste_dirty = true from held where u.id = held.id", .{track.id});
        // An admin may have set or merged it while MusicBrainz was asked.
        if (try conn.exec("select 1 from tracks where id = $1 and enrich_state <> 'fixed' for update", .{track.id}) != 1) return conn.rollback();
        if (found) |match| {
            try storeMatch(conn, arena, track, match);
        } else {
            // What an earlier lookup or a client said was wrong.
            _ = try conn.exec("delete from track_genres where track_id = $1", .{track.id});
            _ = try conn.exec("update tracks set enrich_state = 'no_match', mbid = null, duration_ms = null, release_year = null, enrich_attempts = 0, enrich_after = now() + interval '90 days' where id = $1", .{track.id});
            _ = try conn.exec("insert into track_genres select $1, genre_id, votes from artist_genres where artist_id = $2 on conflict do nothing", .{ track.id, track.artist_id });
        }
        try conn.commit();
    }

    fn storeMatch(conn: *pg.Conn, arena: Allocator, track: DueTrack, match: Match) !void {
        const recording = match.recording;
        // The release group of our album, if the recording is on it.
        var album_group: ?ReleaseGroup = null;
        if (track.album) |album| {
            var titles: std.ArrayList([]const u8) = .empty;
            try titles.append(arena, album);
            for (recording.releases) |release| try titles.append(arena, if (release.@"release-group") |group| group.title else "");
            const keys = try matchKeys(conn, arena, titles.items);
            for (recording.releases, keys[1..]) |release, key| {
                if (release.@"release-group" != null and std.mem.eql(u8, key, keys[0])) {
                    album_group = release.@"release-group";
                    break;
                }
            }
        }

        var date = match.date;
        if (date.len == 0) date = recording.@"first-release-date";
        if (date.len == 0) if (album_group) |group| {
            date = group.@"first-release-date";
        };
        _ = try conn.exec(
            \\update tracks set mbid = $2, duration_ms = $3, release_year = $4,
            \\  enrich_state = 'done', enrich_attempts = 0 where id = $1
        , .{ track.id, recording.id, scrobbles.validDuration(recording.length), year(date) });
        if (album_group) |group| {
            _ = try conn.exec("update albums set mbid = $2, release_year = coalesce($3, release_year) where id = $1 and not fixed", .{ track.album_id.?, group.id, year(group.@"first-release-date") });
        }

        if (recording.@"artist-credit".len > 0) {
            const credit = recording.@"artist-credit"[0];
            const keys = try matchKeys(conn, arena, &.{ credit.name, credit.artist.name, track.artist });
            if (std.mem.eql(u8, keys[0], keys[2]) or std.mem.eql(u8, keys[1], keys[2])) {
                _ = try conn.exec(
                    \\update artists set mbid = $2, enrich_state = 'pending', enrich_after = now()
                    \\where id = $1 and enrich_state in ('waiting', 'no_match')
                , .{ track.artist_id, credit.artist.id });
            }
        }

        // The recording's genres, else a release group's, else the artist's.
        var genres = recording.genres;
        if (!voted(genres)) if (album_group) |group| {
            genres = group.genres;
        };
        if (!voted(genres)) for (recording.releases) |release| {
            const group = release.@"release-group" orelse continue;
            if (voted(group.genres)) {
                genres = group.genres;
                break;
            }
        };
        _ = try conn.exec("delete from track_genres where track_id = $1", .{track.id});
        if (voted(genres)) {
            try storeGenres(conn, arena, "track_genres", track.id, genres);
        } else {
            _ = try conn.exec("insert into track_genres select $1, genre_id, votes from artist_genres where artist_id = $2", .{ track.id, track.artist_id });
        }
    }

    fn enrichArtist(enricher: *Enricher, arena: Allocator) !bool {
        const app = enricher.app;
        const Due = struct { id: i64, mbid: []const u8 };
        const artist = blk: {
            const conn = try app.pool.acquire();
            defer app.pool.release(conn);
            break :blk try db.one(Due, conn, arena,
                \\select id, mbid::text from artists
                \\where enrich_state in ('pending', 'no_match') and enrich_after <= now() and mbid is not null
                \\order by enrich_after limit 1
            , .{}) orelse return false;
        };
        enricher.storeArtist(arena, artist.id, artist.mbid) catch |err| switch (err) {
            error.Canceled => return error.Canceled,
            error.NotFound => _ = try app.pool.exec("update artists set enrich_state = 'no_match', enrich_after = now() + interval '90 days' where id = $1 and enrich_state <> 'fixed'", .{artist.id}),
            else => {
                if (!enricher.isOutage(err)) log.warn("artist {d}: {t}", .{ artist.id, err });
                _ = try app.pool.exec("update artists set enrich_after = " ++ backoff ++ ", enrich_attempts = enrich_attempts + 1 where id = $1", .{artist.id});
            },
        };
        return true;
    }

    fn storeArtist(enricher: *Enricher, arena: Allocator, asked_id: i64, asked_mbid: []const u8) !void {
        const info = try enricher.getJson(ArtistInfo, arena, try lookupPath(arena, "artist", asked_mbid, "?inc=aliases+genres&fmt=json"));
        const conn = try enricher.app.pool.acquire();
        defer enricher.app.pool.release(conn);
        // MusicBrainz answers with another id when it has merged two artists.
        const mbid = scrobbles.validMbid(info.id) orelse asked_mbid;
        _ = try conn.exec("update artists set mbid = $2 where id = $1 and mbid <> $2 and enrich_state <> 'fixed'", .{ asked_id, mbid });
        const aliases = try arena.alloc([]const u8, info.aliases.len);
        for (info.aliases, aliases) |alias, *name| name.* = alias.name;
        // Before the artist counts as done, so a failure is tried again.
        try redirects.join(conn, arena, mbid, info.name, aliases);

        try conn.begin();
        errdefer db.rollback(conn);
        _ = try conn.exec("select pg_advisory_xact_lock_shared(72181)", .{});
        const id = try catalog.followArtist(conn, asked_id);
        // The users first, as in every write.
        _ = try conn.exec(taste.holding(
            \\select s.user_id from scrobbles s join tracks t on t.id = s.track_id where t.artist_id = $1
            \\union select user_id from loves where kind = 'artists' and item_id = $1
            \\union select l.user_id from loves l join albums al on al.id = l.item_id where l.kind = 'albums' and al.artist_id = $1
            \\union select l.user_id from loves l join tracks t on t.id = l.item_id where l.kind = 'tracks' and t.artist_id = $1
        ) ++ "update users u set taste_dirty = true from held where u.id = held.id", .{id});
        // What an admin has set stays, also when this artist became another name of one like that.
        if (try conn.exec("update artists set country = $2, enrich_state = 'done', enrich_attempts = 0 where id = $1 and enrich_state <> 'fixed'", .{ id, info.countryCode() }) != 1) return conn.rollback();
        _ = try conn.exec("delete from artist_genres where artist_id = $1", .{id});
        try storeGenres(conn, arena, "artist_genres", id, info.genres);
        _ = try conn.exec(
            \\insert into track_genres
            \\select t.id, ag.genre_id, ag.votes from tracks t join artist_genres ag on ag.artist_id = t.artist_id
            \\where t.artist_id = $1 and not exists (select 1 from track_genres tg where tg.track_id = t.id)
        , .{id});
        try conn.commit();
    }
};

fn voted(genres: []const Genre) bool {
    for (genres) |genre| if (genre.count > 0) return true;
    return false;
}

/// Gives `id` the ten most voted genres, creating any the synced list does not have yet.
/// `table` is `track_genres` or `artist_genres`, whose rows must be absent.
fn storeGenres(conn: *pg.Conn, arena: Allocator, comptime table: []const u8, id: i64, genres: []const Genre) !void {
    var names: std.ArrayList([]const u8) = .empty;
    var votes: std.ArrayList(i32) = .empty;
    for (genres) |genre| {
        if (genre.count <= 0 or catalog.cleanText(genre.name) == null) continue;
        try names.append(arena, genre.name);
        try votes.append(arena, std.math.cast(i32, genre.count) orelse std.math.maxInt(i32));
    }
    if (names.items.len == 0) return;
    _ = try conn.exec("insert into genres (name) select unnest($1::text[]) on conflict do nothing", .{names.items});
    _ = try conn.exec("insert into " ++ table ++
        \\ select $1, g.id, v.votes from unnest($2::text[], $3::int[]) as v(name, votes)
        \\ join genres g on g.name = v.name order by v.votes desc, v.name limit 10
        \\ on conflict do nothing
    , .{ id, names.items, votes.items });
}
