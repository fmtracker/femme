const std = @import("std");
const femme = @import("femme");
const harness = @import("harness.zig");

const TestApp = harness.TestApp;
const Submission = femme.scrobbles.Submission;
const Outcome = femme.scrobbles.Outcome;
const allocator = std.testing.allocator;
const expectEqual = std.testing.expectEqual;
const expectString = std.testing.expectEqualStrings;

fn submit(t: *TestApp, user: TestApp.User, items: []const Submission) ![]Outcome {
    return femme.scrobbles.submit(&t.app, t.arena.allocator(), user.id, .native, items);
}

fn now() i64 {
    return std.Io.Clock.real.now(std.testing.io).toSeconds();
}

test "a play counts after half the track or four minutes, and never for 30 seconds or less" {
    const t = try TestApp.start(allocator, .{});
    defer t.deinit();
    const user = try t.user("ann");

    const cases = [_]struct { duration: ?i32, played: ?i32, want: Outcome }{
        .{ .duration = 30_000, .played = 30_000, .want = .too_short },
        .{ .duration = 30_001, .played = 15_000, .want = .too_short },
        .{ .duration = 30_001, .played = 15_001, .want = .accepted },
        .{ .duration = 600_000, .played = 239_999, .want = .too_short },
        .{ .duration = 600_000, .played = 240_000, .want = .accepted },
        // With either duration unknown the player has already decided.
        .{ .duration = null, .played = 1, .want = .accepted },
        .{ .duration = 10_000, .played = null, .want = .accepted },
    };
    for (cases, 0..) |case, i| {
        const outcomes = try submit(t, user, &.{.{ .artist = "A", .title = "T", .listened_at = 1_700_000_000 + @as(i64, @intCast(i)), .duration_ms = case.duration, .played_ms = case.played }});
        try expectEqual(case.want, outcomes[0]);
    }
    const trusted = try submit(t, user, &.{.{ .artist = "A", .title = "T", .listened_at = 1_700_000_100, .duration_ms = 600_000, .played_ms = 1, .rule = .client }});
    try expectEqual(Outcome.accepted, trusted[0]);
}

test "bad names and impossible times are reported per item" {
    const t = try TestApp.start(allocator, .{});
    defer t.deinit();
    const user = try t.user("ben");

    const outcomes = try submit(t, user, &.{
        .{ .artist = "  ", .title = "T", .listened_at = 1_700_000_000 },
        .{ .artist = "A", .title = "line\nbreak", .listened_at = 1_700_000_000 },
        .{ .artist = "A", .title = "\xff", .listened_at = 1_700_000_000 },
        .{ .artist = "A", .title = &@as([801]u8, @splat('x')), .listened_at = 1_700_000_000 },
        .{ .artist = "A", .title = "T", .listened_at = 1_033_430_399 },
        .{ .artist = "A", .title = "T", .listened_at = 1_033_430_400 },
        .{ .artist = "A", .title = "T", .listened_at = now() + 700 },
        .{ .artist = "A", .title = "T", .listened_at = now() + 500 },
    });
    try std.testing.expectEqualSlices(Outcome, &.{ .bad_artist, .bad_track, .bad_track, .bad_track, .too_old, .accepted, .too_new, .accepted }, outcomes);
    try expectEqual(2, try t.count("select count(*) from scrobbles"));
}

test "invalid optional values are stored as null" {
    const t = try TestApp.start(allocator, .{});
    defer t.deinit();
    const user = try t.user("cat");

    const outcomes = try submit(t, user, &.{.{ .artist = "A", .title = "T", .album = " ", .listened_at = 1_700_000_000, .duration_ms = 0, .played_ms = 86_400_001, .recording_mbid = "not-a-uuid" }});
    try expectEqual(Outcome.accepted, outcomes[0]);
    try expectEqual(1, try t.count("select count(*) from scrobbles where duration_ms is null and played_ms is null and album_id is null"));
    try expectEqual(1, try t.count("select count(*) from tracks where mbid is null"));
}

test "sending a batch again adds nothing" {
    const t = try TestApp.start(allocator, .{});
    defer t.deinit();
    const user = try t.user("dan");
    const batch = [_]Submission{
        .{ .artist = "A", .title = "One", .listened_at = 1_700_000_000 },
        .{ .artist = "A", .title = "Two", .listened_at = 1_700_000_300 },
    };

    try std.testing.expectEqualSlices(Outcome, &.{ .accepted, .accepted }, try submit(t, user, &batch));
    try std.testing.expectEqualSlices(Outcome, &.{ .duplicate, .duplicate }, try submit(t, user, &batch));
    try expectEqual(2, try t.count("select count(*) from scrobbles"));
    try expectEqual(1, try t.count("select count(*) from users where taste_dirty"));
}

test "a database error in the middle of a batch stores nothing" {
    const t = try TestApp.start(allocator, .{});
    defer t.deinit();
    const user = try t.user("eve");
    _ = try t.pool.exec("create function boom() returns trigger language plpgsql as $$ begin raise exception 'boom'; end $$", .{});
    _ = try t.pool.exec("create trigger boom before insert on scrobbles for each row when (new.client = 'boom') execute function boom()", .{});

    try std.testing.expectError(error.PG, submit(t, user, &.{
        .{ .artist = "A", .title = "One", .listened_at = 1_700_000_000 },
        .{ .artist = "A", .title = "Two", .listened_at = 1_700_000_300, .client = "boom" },
    }));
    try expectEqual(0, try t.count("select count(*) from scrobbles"));
    try expectEqual(0, try t.count("select count(*) from users where taste_dirty"));
}

test "now playing expires with the track, within limits" {
    const t = try TestApp.start(allocator, .{});
    defer t.deinit();
    const user = try t.user("fay");
    const seconds = "select round(extract(epoch from expires_at - started_at))::bigint from now_playing";

    try femme.scrobbles.setNowPlaying(&t.app, t.arena.allocator(), user.id, .{ .artist = "A", .title = "T", .listened_at = 0, .duration_ms = 90_000 });
    try expectEqual(90, try t.count(seconds));
    try femme.scrobbles.setNowPlaying(&t.app, t.arena.allocator(), user.id, .{ .artist = "A", .title = "T", .listened_at = 0 });
    try expectEqual(600, try t.count(seconds));
    try femme.scrobbles.setNowPlaying(&t.app, t.arena.allocator(), user.id, .{ .artist = "A", .title = "T", .listened_at = 0, .duration_ms = 86_400_000 });
    try expectEqual(21_600, try t.count(seconds));
    try expectEqual(1, try t.count("select count(*) from now_playing"));
    try std.testing.expectError(error.BadArtist, femme.scrobbles.setNowPlaying(&t.app, t.arena.allocator(), user.id, .{ .artist = "", .title = "T", .listened_at = 0 }));
}

const Listed = struct {
    scrobbles: []const struct {
        id: i64,
        listened_at: i64,
        artist: struct { name: []const u8 },
        track: struct { title: []const u8 },
        album: ?struct { title: []const u8 },
        source: []const u8,
    },
    next: ?[]const u8,
};

const Batch = struct { accepted: u32, duplicates: u32, ignored: u32, results: []const []const u8 };

test "the native API stores a batch and reports each item" {
    const t = try TestApp.start(allocator, .{});
    defer t.deinit();
    const user = try t.user("gil");
    const player = try t.newToken(user.id, .api);

    const body =
        \\{"scrobbles":[
        \\ {"artist":"Björk","title":"Hyperballad","album":"Post","listened_at":1700000000,"duration_ms":321000,"played_ms":200000,"client":"test","unknown_field":1},
        \\ {"artist":"Björk","title":"Hyperballad","listened_at":1700000000},
        \\ {"artist":"","title":"x","listened_at":1700000000},
        \\ {"artist":"Björk","title":"Joga","listened_at":1700000400,"duration_ms":305000,"played_ms":1000,"rule":"client"}
        \\]}
    ;
    const headers = [_]std.http.Header{.{ .name = "authorization", .value = try std.fmt.allocPrint(t.arena.allocator(), "Bearer {s}", .{player}) }};
    const response = try t.request(.POST, "/v1/scrobbles", &headers, body);
    try expectEqual(200, response.status);
    const batch = try t.parse(Batch, response);
    try expectEqual(1, batch.accepted);
    try expectEqual(1, batch.duplicates);
    try expectEqual(2, batch.ignored);
    for ([_][]const u8{ "accepted", "duplicate", "bad_artist", "too_short" }, batch.results) |want, got| try expectString(want, got);

    const listed = try t.parse(Listed, try t.json(.GET, "/v1/users/GIL/scrobbles", null, null));
    try expectEqual(1, listed.scrobbles.len);
    try expectString("Björk", listed.scrobbles[0].artist.name);
    try expectString("Hyperballad", listed.scrobbles[0].track.title);
    try expectString("Post", listed.scrobbles[0].album.?.title);
    try expectString("native", listed.scrobbles[0].source);
    try expectEqual(1_700_000_000, listed.scrobbles[0].listened_at);
    try expectEqual(null, listed.next);
}

test "a malformed or oversized batch stores nothing" {
    const t = try TestApp.start(allocator, .{});
    defer t.deinit();
    const user = try t.user("hal");

    const item = "{\"artist\":\"A\",\"title\":\"T\",\"listened_at\":1700000000},";
    var too_many: std.ArrayList(u8) = .empty;
    const arena = t.arena.allocator();
    try too_many.appendSlice(arena, "{\"scrobbles\":[");
    for (0..1001) |_| try too_many.appendSlice(arena, item);
    too_many.items.len -= 1;
    try too_many.appendSlice(arena, "]}");

    const bearer = [_]std.http.Header{.{ .name = "authorization", .value = try std.fmt.allocPrint(arena, "Bearer {s}", .{user.token}) }};
    for ([_][]const u8{ too_many.items, "{\"scrobbles\":[]}", "{\"scrobbles\":[{\"artist\":\"A\"}]}", "nope" }) |body| {
        try expectEqual(400, (try t.request(.POST, "/v1/scrobbles", &bearer, body)).status);
    }
    try expectEqual(401, (try t.request(.POST, "/v1/scrobbles", &.{}, "{\"scrobbles\":[]}")).status);
    try expectEqual(0, try t.count("select count(*) from scrobbles"));
}

test "now playing can be set and cleared over HTTP" {
    const t = try TestApp.start(allocator, .{});
    defer t.deinit();
    const user = try t.user("ida");

    try expectEqual(204, (try t.json(.PUT, "/v1/now-playing", user.token, .{ .artist = "A", .title = "T" })).status);
    try expectEqual(1, try t.count("select count(*) from now_playing"));
    try expectEqual(400, (try t.json(.PUT, "/v1/now-playing", user.token, .{ .artist = "A", .title = "" })).status);
    try expectEqual(204, (try t.json(.DELETE, "/v1/now-playing", user.token, null)).status);
    try expectEqual(0, try t.count("select count(*) from now_playing"));
}

test "only the owner's session can delete a scrobble" {
    const t = try TestApp.start(allocator, .{});
    defer t.deinit();
    const owner = try t.user("jan");
    const stranger = try t.user("kim");
    _ = try submit(t, owner, &.{.{ .artist = "A", .title = "T", .listened_at = 1_700_000_000 }});
    const path = try std.fmt.allocPrint(t.arena.allocator(), "/v1/scrobbles/{d}", .{try t.count("select id from scrobbles")});
    _ = try t.pool.exec("update users set taste_dirty = false", .{});

    try expectEqual(403, (try t.json(.DELETE, path, try t.newToken(owner.id, .api), null)).status);
    try expectEqual(404, (try t.json(.DELETE, path, stranger.token, null)).status);
    try expectEqual(0, try t.count("select count(*) from users where taste_dirty"));
    try expectEqual(204, (try t.json(.DELETE, path, owner.token, null)).status);
    try expectEqual(0, try t.count("select count(*) from scrobbles"));
    try expectEqual(1, try t.count("select count(*) from users where taste_dirty and username = 'jan'"));
}

test "paging through plays with equal timestamps loses and repeats none" {
    const t = try TestApp.start(allocator, .{});
    defer t.deinit();
    const user = try t.user("lee");
    var items: [7]Submission = undefined;
    const titles = [_][]const u8{ "a", "b", "c", "d", "e", "f", "g" };
    for (&items, titles, 0..) |*item, title, i| item.* = .{ .artist = "A", .title = title, .listened_at = if (i < 5) 1_700_000_000 else 1_700_000_001 };
    _ = try submit(t, user, &items);

    var seen: std.ArrayList(i64) = .empty;
    var path: []const u8 = "/v1/users/lee/scrobbles?limit=2";
    var pages: usize = 0;
    while (true) : (pages += 1) {
        const page = try t.parse(Listed, try t.json(.GET, path, null, null));
        for (page.scrobbles) |scrobble| {
            for (seen.items) |id| try std.testing.expect(id != scrobble.id);
            try seen.append(t.arena.allocator(), scrobble.id);
        }
        const next = page.next orelse break;
        path = try std.fmt.allocPrint(t.arena.allocator(), "/v1/users/lee/scrobbles?limit=2&before={s}", .{next});
    }
    try expectEqual(7, seen.items.len);
    try expectEqual(3, pages);
    for ([_][]const u8{ "limit=0", "limit=201", "limit=x", "before=junk", "from=x", "to=1.5" }) |query| {
        const url = try std.fmt.allocPrint(t.arena.allocator(), "/v1/users/lee/scrobbles?{s}", .{query});
        try expectEqual(400, (try t.json(.GET, url, null, null)).status);
    }
}

test "a private profile looks like a missing one to everyone but its owner" {
    const t = try TestApp.start(allocator, .{});
    defer t.deinit();
    const owner = try t.user("mia");
    const stranger = try t.user("noa");
    _ = try t.pool.exec("update users set is_private = true where username = 'mia'", .{});

    const missing = try t.json(.GET, "/v1/users/nobody/scrobbles", null, null);
    try expectEqual(404, missing.status);
    for ([_]?[]const u8{ null, stranger.token }) |token| {
        const hidden = try t.json(.GET, "/v1/users/mia/scrobbles", token, null);
        try expectEqual(404, hidden.status);
        try expectString(missing.body, hidden.body);
    }
    try expectEqual(200, (try t.json(.GET, "/v1/users/mia/scrobbles", owner.token, null)).status);
}
