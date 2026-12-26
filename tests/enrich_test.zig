const std = @import("std");
const femme = @import("femme");
const harness = @import("harness.zig");
const fake = @import("fake.zig");

const TestApp = harness.TestApp;
const Fake = fake.Fake;
const Enricher = femme.enrich.Enricher;
const Candidate = femme.enrich.Candidate;
const allocator = std.testing.allocator;
const io = std.testing.io;
const expect = std.testing.expect;
const expectEqual = std.testing.expectEqual;
const expectString = std.testing.expectEqualStrings;

const hyperballad = @embedFile("fixtures/musicbrainz/search-hyperballad-post.json");

/// Real responses; see scripts/record-musicbrainz.sh. The last route answers any other genre page.
const roads = [_]fake.Route{
    .{ .match = "/ws/2/genre/all?limit=100&offset=0&", .body = @embedFile("fixtures/musicbrainz/genres.json") },
    .{ .match = "/ws/2/genre/all", .body = "{\"genres\":[],\"genre-count\":2232}" },
    .{ .match = "/ws/2/recording/8a49dba0-253a-4535-b87f-78bb035336ce", .body = @embedFile("fixtures/musicbrainz/recording-roads.json") },
    .{ .match = "/ws/2/recording?", .body = @embedFile("fixtures/musicbrainz/search-roads-dummy.json") },
    .{ .match = "/ws/2/artist/8f6bd1e4-fbe1-4f50-aa9b-94c450ec0f11", .body = @embedFile("fixtures/musicbrainz/artist-portishead.json") },
    .{ .match = "/ws/2/artist?", .body = @embedFile("fixtures/musicbrainz/search-tag-trip-hop.json") },
};

fn playRoads(t: *TestApp) !TestApp.User {
    const user = try t.user("mel");
    _ = try femme.scrobbles.submit(&t.app, t.arena.allocator(), user.id, .native, &.{
        .{ .artist = "Portishead", .title = "Roads", .album = "Dummy", .listened_at = 1_700_000_000 },
    });
    return user;
}

fn settle(t: *TestApp, enricher: *Enricher) !void {
    var arena: std.heap.ArenaAllocator = .init(allocator);
    defer arena.deinit();
    var ticks: usize = 0;
    while (try enricher.tick(arena.allocator())) : (ticks += 1) {
        if (ticks > 40) return error.WorkerNeverIdle;
        _ = arena.reset(.retain_capacity);
    }
    _ = t;
}

test "the recorded search picks the album version, not the top hit" {
    const t = try TestApp.start(allocator, .{});
    defer t.deinit();
    const found = try std.json.parseFromSliceLeaky(femme.enrich.Search, t.arena.allocator(), hyperballad, .{ .ignore_unknown_fields = true });
    // The first result is a 1995 BBC live take with score 100.
    try expectString("7fb3ad99-7c1e-4cb5-81d5-32021ebecf4d", found.recordings[0].id);

    const conn = try t.pool.acquire();
    defer t.pool.release(conn);
    const picked = try femme.enrich.pickFrom(conn, t.arena.allocator(), .{ .artist = "Björk", .title = "Hyperballad", .album = "Post" }, found.recordings);
    try expectString("0c2d646a-83c2-4a46-adb0-3f89e9670768", found.recordings[picked.?].id);
}

test "candidates are ranked by album, duration, disambiguation, date and score" {
    const pick = femme.enrich.pickRecording;
    const wanted: femme.enrich.Wanted = .{ .title = "song", .artist = "band", .album = "lp", .duration_ms = 200_000 };
    const base: Candidate = .{ .title = "song", .credit = "band", .first_artist = "band" };

    var other_title = base;
    other_title.title = "songlive";
    var other_artist = base;
    other_artist.credit = "cover";
    other_artist.first_artist = "cover";
    try expectEqual(null, pick(wanted, &.{ other_title, other_artist }));
    var featuring = base;
    featuring.credit = "bandfeatguest";
    try expectEqual(0, pick(wanted, &.{featuring}).?);

    var on_album = base;
    on_album.albums = &.{ "other", "lp" };
    var close = base;
    close.duration_ms = 205_000;
    var far = base;
    far.duration_ms = 205_001;
    var absurd = close;
    absurd.duration_ms = std.math.minInt(i64);
    try expectEqual(1, femme.enrich.pickRecording(wanted, &.{ absurd, close }));
    var plain = base;
    var noted = base;
    noted.disambiguation = "live";
    var early = base;
    early.first_release_date = "1990-01-01";
    var late = base;
    late.first_release_date = "1991";
    var scored = base;
    scored.score = 90;
    plain.score = 10;

    try expectEqual(1, pick(wanted, &.{ close, on_album }).?);
    try expectEqual(1, pick(wanted, &.{ noted, close }).?);
    try expectEqual(1, pick(wanted, &.{ far, close }).?);
    try expectEqual(1, pick(wanted, &.{ noted, plain }).?);
    try expectEqual(1, pick(wanted, &.{ late, early }).?);
    // A missing date is the latest.
    try expectEqual(1, pick(wanted, &.{ plain, late }).?);
    try expectEqual(1, pick(wanted, &.{ plain, scored }).?);
}

test "a scrobble gains its year, duration, country and genres" {
    const upstream = try Fake.start(allocator, &roads);
    defer upstream.deinit();
    const t = try TestApp.start(allocator, .{ .mb_public_url = upstream.url });
    defer t.deinit();
    const user = try playRoads(t);
    _ = try t.pool.exec("update users set taste_dirty = false", .{});

    var enricher: Enricher = .init(&t.app);
    try settle(t, &enricher);

    try expectEqual(1, try t.count("select count(*) from tracks where enrich_state = 'done' and mbid = '8a49dba0-253a-4535-b87f-78bb035336ce' and release_year = 1994 and duration_ms = 305173"));
    try expectEqual(1, try t.count("select count(*) from artists where name = 'Portishead' and enrich_state = 'done' and mbid = '8f6bd1e4-fbe1-4f50-aa9b-94c450ec0f11' and country = 'GB'"));
    try expectEqual(1, try t.count("select count(*) from albums where title = 'Dummy' and mbid = '48140466-cff6-3222-bd55-63c27e43190d' and release_year = 1994"));
    try expectEqual(1, try t.count("select count(*) from track_genres tg join genres g on g.id = tg.genre_id where g.name = 'trip hop' and tg.votes > 0"));
    try expect(try t.count("select count(*) from track_genres") <= 10);
    try expectEqual(1, try t.count("select count(*) from users where taste_dirty"));
    try expectEqual(1, try upstream.count("/ws/2/recording?"));
    for (upstream.requests()) |seen| try expectString("femme/0.1.0 ( https://github.com/fmtracker/femme )", seen.user_agent);

    const Metadata = struct { mbid: ?[]const u8, duration_ms: ?i64, release_year: ?i64, genres: []const struct { name: []const u8 }, plays: i64, listeners: i64 };
    const id = try t.count("select id from tracks");
    const track = try t.parse(Metadata, try t.json(.GET, try std.fmt.allocPrint(t.arena.allocator(), "/v1/tracks/{d}", .{id}), null, null));
    try expectEqual(1994, track.release_year.?);
    try expect(track.genres.len > 0);
    try expectEqual(1, track.plays);
    try expectEqual(1, track.listeners);

    const Artist = struct { name: []const u8, country: ?[]const u8, plays: i64, listeners: i64 };
    const artist_path = try std.fmt.allocPrint(t.arena.allocator(), "/v1/artists/{d}", .{try t.count("select id from artists where name = 'Portishead'")});
    try expectString("GB", (try t.parse(Artist, try t.json(.GET, artist_path, null, null))).country.?);
    const Album = struct { title: []const u8, release_year: ?i64, artist: struct { name: []const u8 }, plays: i64 };
    const album_path = try std.fmt.allocPrint(t.arena.allocator(), "/v1/albums/{d}", .{try t.count("select id from albums")});
    try expectString("Portishead", (try t.parse(Album, try t.json(.GET, album_path, null, null))).artist.name);
    try expectEqual(404, (try t.json(.GET, "/v1/tracks/999999", null, null)).status);

    const Top = struct { items: []const struct { name: []const u8, plays: i64 } };
    const genres = (try t.parse(Top, try t.json(.GET, try std.fmt.allocPrint(t.arena.allocator(), "/v1/users/{s}/top/genres", .{user.name}), null, null))).items;
    try expect(genres.len > 0);
    for (genres) |genre| try expectEqual(1, genre.plays);
}

test "a client's recording id counts only with the right artist, and its length never" {
    const theirs = "0f1bd5d1-8c5f-4c5b-9d5b-6d0e3f3f5a11";
    const routes = [_]fake.Route{.{ .match = "/ws/2/recording/" ++ theirs, .body = "{\"id\":\"" ++ theirs ++ "\",\"title\":\"Roads\",\"length\":1000,\"artist-credit\":[{\"name\":\"Somebody Else\",\"artist\":{\"id\":\"" ++ theirs ++ "\",\"name\":\"Somebody Else\"}}],\"genres\":[{\"name\":\"polka\",\"count\":9}]}" }} ++ roads;
    const upstream = try Fake.start(allocator, &routes);
    defer upstream.deinit();
    const t = try TestApp.start(allocator, .{ .mb_public_url = upstream.url });
    defer t.deinit();
    const user = try t.user("mel");
    _ = try femme.scrobbles.submit(&t.app, t.arena.allocator(), user.id, .native, &.{
        .{ .artist = "Portishead", .title = "Roads", .album = "Dummy", .listened_at = 1_700_000_000, .duration_ms = 86_400_000, .recording_mbid = theirs },
    });
    var enricher: Enricher = .init(&t.app);
    try settle(t, &enricher);
    try expectEqual(1, try upstream.count("/ws/2/recording/" ++ theirs));
    const right = "select count(*) from tracks where mbid = '8a49dba0-253a-4535-b87f-78bb035336ce' and duration_ms = 305173";
    try expectEqual(1, try t.count(right));
    try expectEqual(0, try t.count("select count(*) from genres where name = 'polka'"));

    // The right id is taken without a search, and puts a wrong length right.
    _ = try t.pool.exec("update tracks set enrich_state = 'pending', enrich_after = now(), duration_ms = 86400000", .{});
    const searches = try upstream.count("/ws/2/recording?");
    try settle(t, &enricher);
    try expectEqual(searches, try upstream.count("/ws/2/recording?"));
    try expectEqual(1, try t.count(right));
}

test "genres that arrive later reach users who only love the music" {
    const upstream = try Fake.start(allocator, &roads);
    defer upstream.deinit();
    const t = try TestApp.start(allocator, .{ .mb_public_url = upstream.url });
    defer t.deinit();
    _ = try playRoads(t);
    for ([_][2][]const u8{ .{ "by-track", "tracks" }, .{ "by-album", "albums" }, .{ "by-artist", "artists" } }) |entry| {
        const user = try t.user(entry[0]);
        const path = try std.fmt.allocPrint(t.arena.allocator(), "/v1/me/loves/{s}/1", .{entry[1]});
        try expectEqual(204, (try t.json(.PUT, path, user.token, null)).status);
    }
    _ = try t.user("nobody");
    _ = try t.pool.exec("update users set taste_dirty = false", .{});
    var enricher: Enricher = .init(&t.app);
    try settle(t, &enricher);
    try expectEqual(3, try t.count("select count(*) from users where taste_dirty and username like 'by-%'"));
    try expectEqual(0, try t.count("select count(*) from users where taste_dirty and username = 'nobody'"));
}

test "a busy MusicBrainz is tried again later" {
    const routes = [_]fake.Route{.{ .match = "/ws/2/recording?", .status = 503, .times = 5 }} ++ roads;
    const upstream = try Fake.start(allocator, &routes);
    defer upstream.deinit();
    const t = try TestApp.start(allocator, .{ .mb_public_url = upstream.url });
    defer t.deinit();
    _ = try playRoads(t);

    var enricher: Enricher = .init(&t.app);
    try settle(t, &enricher);
    try expectEqual(1, try t.count("select count(*) from tracks where enrich_state = 'pending' and enrich_attempts = 1 and enrich_after > now() + interval '2 seconds' and enrich_after < now() + interval '1 minute'"));

    _ = try t.pool.exec("update tracks set enrich_after = now()", .{});
    try settle(t, &enricher);
    try expectEqual(1, try t.count("select count(*) from tracks where enrich_state = 'done' and enrich_attempts = 0"));
}

test "a failure between the fetch and the commit leaves the track pending" {
    const upstream = try Fake.start(allocator, &roads);
    defer upstream.deinit();
    const t = try TestApp.start(allocator, .{ .mb_public_url = upstream.url });
    defer t.deinit();
    _ = try playRoads(t);
    _ = try t.pool.exec("create function boom() returns trigger language plpgsql as $$ begin raise exception 'boom'; end $$", .{});
    _ = try t.pool.exec("create trigger boom before insert on track_genres for each row execute function boom()", .{});

    var enricher: Enricher = .init(&t.app);
    try settle(t, &enricher);
    try expectEqual(1, try t.count("select count(*) from tracks where enrich_state = 'pending' and mbid is null and release_year is null and enrich_after > now()"));
}

test "an unmatched track is set aside for 90 days" {
    const upstream = try Fake.start(allocator, &.{
        .{ .match = "/ws/2/genre/all", .body = "{\"genres\":[],\"genre-count\":0}" },
        .{ .match = "/ws/2/recording?", .body = "{\"recordings\":[]}" },
    });
    defer upstream.deinit();
    const t = try TestApp.start(allocator, .{ .mb_public_url = upstream.url });
    defer t.deinit();
    _ = try playRoads(t);

    var enricher: Enricher = .init(&t.app);
    try settle(t, &enricher);
    try expectEqual(1, try t.count("select count(*) from tracks where enrich_state = 'no_match' and enrich_after > now() + interval '89 days'"));
    // With the album, then without it.
    try expectEqual(2, try upstream.count("/ws/2/recording?"));
}

test "two workers make one set of calls" {
    const upstream = try Fake.start(allocator, &roads);
    defer upstream.deinit();
    const t = try TestApp.start(allocator, .{ .mb_public_url = upstream.url });
    defer t.deinit();
    _ = try playRoads(t);

    const options: femme.worker.Options = .{ .idle = .fromMilliseconds(20), .lock_retry = .fromMilliseconds(20) };
    var first = try io.concurrent(femme.worker.run, .{ &t.app, options });
    var second = try io.concurrent(femme.worker.run, .{ &t.app, options });
    var waited: usize = 0;
    while (try t.count("select count(*) from artists where enrich_state = 'done' and country = 'GB'") == 0) : (waited += 1) {
        if (waited > 500) break;
        try io.sleep(.fromMilliseconds(20), .awake);
    }
    try io.sleep(.fromMilliseconds(200), .awake);
    try std.testing.expectError(error.Canceled, first.cancel(io));
    try std.testing.expectError(error.Canceled, second.cancel(io));

    try expectEqual(1, try upstream.count("/ws/2/genre/all?limit=100&offset=0&"));
    try expectEqual(1, try upstream.count("/ws/2/recording?"));
    try expectEqual(1, try upstream.count("/ws/2/artist/"));
}

test "public calls are spaced out and the mirror is preferred" {
    const public = try Fake.start(allocator, &.{.{ .match = "/", .body = "public" }});
    defer public.deinit();
    const mirror = try Fake.start(allocator, &.{
        .{ .match = "/broken", .status = 500 },
        .{ .match = "/missing", .status = 404 },
        .{ .match = "/", .body = "mirror" },
    });
    defer mirror.deinit();
    var http: std.http.Client = .{ .io = io, .allocator = allocator };
    defer http.deinit();
    var arena: std.heap.ArenaAllocator = .init(allocator);
    defer arena.deinit();
    const a = arena.allocator();

    var client: femme.musicbrainz.Client = .{ .io = io, .http = &http, .mirror_url = null, .public_url = public.url, .min_interval = .fromMilliseconds(150) };
    for (0..3) |_| try expectString("public", try client.get(a, "/x"));
    const calls = public.requests();
    // Starts are 150 ms apart; allow the server a little jitter in noticing them.
    try expect(calls[0].at.durationTo(calls[2].at).toMilliseconds() >= 290);

    client.mirror_url = mirror.url;
    try expectString("mirror", try client.get(a, "/x"));
    try expectEqual(3, public.requests().len);
    try expectString("public", try client.get(a, "/broken"));
    try std.testing.expectError(error.NotFound, client.get(a, "/missing"));
    client.mirror_url = "http://127.0.0.1:1";
    try expectString("public", try client.get(a, "/x"));
    try expectEqual(5, public.requests().len);
}

test "a busy public service is asked again, at the same pace, a few times" {
    const public = try Fake.start(allocator, &.{
        .{ .match = "/short", .status = 503, .times = 2 },
        .{ .match = "/limited", .status = 429, .times = 1 },
        .{ .match = "/long", .status = 503 },
        .{ .match = "/broken", .status = 500 },
        .{ .match = "/", .body = "public" },
    });
    defer public.deinit();
    var http: std.http.Client = .{ .io = io, .allocator = allocator };
    defer http.deinit();
    var arena: std.heap.ArenaAllocator = .init(allocator);
    defer arena.deinit();
    const a = arena.allocator();

    var client: femme.musicbrainz.Client = .{ .io = io, .http = &http, .mirror_url = null, .public_url = public.url, .min_interval = .fromMilliseconds(150) };
    try expectString("public", try client.get(a, "/short"));
    const calls = public.requests();
    try expectEqual(3, calls.len);
    try expect(calls[0].at.durationTo(calls[2].at).toMilliseconds() >= 290);
    client.min_interval = .zero;
    try expectString("public", try client.get(a, "/limited"));
    try std.testing.expectError(error.Busy, client.get(a, "/long"));
    try expectEqual(5, try public.count("/long"));
    try std.testing.expectError(error.Unavailable, client.get(a, "/broken"));
    try expectEqual(1, try public.count("/broken"));
}

test "a server that never answers is given up on" {
    var address: std.Io.net.IpAddress = .{ .ip4 = .loopback(0) };
    // Listening without accepting: the connection succeeds and nothing ever comes back.
    var silent = try address.listen(io, .{});
    defer silent.deinit(io);
    var url_buffer: [32]u8 = undefined;
    const url = try std.fmt.bufPrint(&url_buffer, "http://127.0.0.1:{d}", .{silent.socket.address.ip4.port});
    var http: std.http.Client = .{ .io = io, .allocator = allocator };
    defer http.deinit();
    var arena: std.heap.ArenaAllocator = .init(allocator);
    defer arena.deinit();

    var client: femme.musicbrainz.Client = .{ .io = io, .http = &http, .mirror_url = null, .public_url = url, .min_interval = .zero, .timeout = .fromMilliseconds(200) };
    const started: std.Io.Timestamp = .now(io, .awake);
    try std.testing.expectError(error.Unavailable, client.get(arena.allocator(), "/x"));
    try expect(started.untilNow(io, .awake).toMilliseconds() < 5000);
}

test "an interrupted genre import resumes where it stopped" {
    const upstream = try Fake.start(allocator, &.{
        .{ .match = "offset=0&", .body = "{\"genre-count\":4,\"genres\":[{\"id\":\"00000000-0000-0000-0000-000000000001\",\"name\":\"a\"},{\"id\":\"00000000-0000-0000-0000-000000000002\",\"name\":\"b\"}]}" },
        .{ .match = "offset=2&", .status = 503, .times = 5 },
        .{ .match = "offset=2&", .body = "{\"genre-count\":4,\"genres\":[{\"id\":\"00000000-0000-0000-0000-000000000003\",\"name\":\"c\"},{\"id\":\"00000000-0000-0000-0000-000000000004\",\"name\":\"d\"}]}" },
    });
    defer upstream.deinit();
    const t = try TestApp.start(allocator, .{ .mb_public_url = upstream.url });
    defer t.deinit();

    var enricher: Enricher = .init(&t.app);
    _ = try enricher.tick(t.arena.allocator());
    try expectEqual(2, try t.count("select count(*) from genres"));
    try expectEqual(0, try t.count("select count(*) from sync_state"));
    // As if the retry delay had passed.
    enricher.genres_after = null;
    try expect(try enricher.tick(t.arena.allocator()));
    try expectEqual(4, try t.count("select count(*) from genres"));
    try expectEqual(1, try t.count("select count(*) from sync_state"));
    try expectEqual(1, try upstream.count("offset=0&"));
}

test "a certificate renewed while the server runs is accepted" {
    const upstream = try Fake.start(allocator, &.{.{ .match = "/" }});
    defer upstream.deinit();
    var http: std.http.Client = .{ .io = io, .allocator = allocator };
    defer http.deinit();
    // The time the client compares certificates with, as it was at the first call two hours ago.
    const start: std.Io.Timestamp = .now(io, .real);
    http.now = start.subDuration(.fromSeconds(2 * 60 * 60));
    var client: femme.musicbrainz.Client = .{ .io = io, .http = &http, .mirror_url = null, .public_url = upstream.url, .min_interval = .zero };
    var arena: std.heap.ArenaAllocator = .init(allocator);
    defer arena.deinit();
    _ = try client.get(arena.allocator(), "/");
    try expect(http.now.?.nanoseconds >= start.nanoseconds);
}
