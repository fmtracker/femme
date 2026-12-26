//! Top lists, listeners, charts and user search. Every expected number is worked out by hand.
const std = @import("std");
const femme = @import("femme");
const harness = @import("harness.zig");

const TestApp = harness.TestApp;
const Submission = femme.scrobbles.Submission;
const allocator = std.testing.allocator;
const expectEqual = std.testing.expectEqual;
const expectString = std.testing.expectEqualStrings;

const day = 86_400;

fn now() i64 {
    return std.Io.Clock.real.now(std.testing.io).toSeconds();
}

/// `times` plays of one track, ten minutes apart and ending `ago` seconds before now.
fn listen(t: *TestApp, user: TestApp.User, artist: []const u8, title: []const u8, album: ?[]const u8, times: u32, ago: i64) !void {
    const arena = t.arena.allocator();
    const items = try arena.alloc(Submission, times);
    for (items, 0..) |*item, i| item.* = .{ .artist = artist, .title = title, .album = album, .listened_at = now() - ago - @as(i64, @intCast(i)) * 600 };
    _ = try femme.scrobbles.submit(&t.app, arena, user.id, .native, items);
}

fn get(t: *TestApp, comptime T: type, url: []const u8) !T {
    const response = try t.request(.GET, url, &.{}, null);
    expectEqual(200, response.status) catch |err| {
        std.debug.print("{s}: {s}\n", .{ url, response.body });
        return err;
    };
    return t.parse(T, response);
}

fn path(t: *TestApp, comptime format: []const u8, args: anytype) ![]const u8 {
    return std.fmt.allocPrint(t.arena.allocator(), format, args);
}

const Item = struct { id: i64 = 0, name: []const u8 = "", title: []const u8 = "", username: []const u8 = "", artist: ?[]const u8 = null, plays: i64, listeners: i64 = 0 };
const Items = struct { items: []const Item };

fn expectRow(item: Item, name: []const u8, plays: i64, listeners: i64) !void {
    try expectString(name, item.name);
    try expectEqual(plays, item.plays);
    try expectEqual(listeners, item.listeners);
}

/// Ann: One from X three times, Two from X once, Three without an album once.
/// Bob: Two from X once, Three without an album once, One from Y once.
fn history(t: *TestApp) !struct { ann: TestApp.User, bob: TestApp.User } {
    const ann = try t.user("ann");
    const bob = try t.user("bob");
    try listen(t, ann, "A", "One", "X", 3, 1000);
    try listen(t, ann, "A", "Two", "X", 1, 10_000);
    try listen(t, ann, "A", "Three", null, 1, 20_000);
    try listen(t, bob, "A", "Two", "X", 1, 30_000);
    try listen(t, bob, "A", "Three", null, 1, 40_000);
    try listen(t, bob, "A", "One", "Y", 1, 50_000);
    return .{ .ann = ann, .bob = bob };
}

test "artist top lists and album tracks add up the hand-worked history" {
    const t = try TestApp.start(allocator, .{});
    defer t.deinit();
    _ = try history(t);
    const artist = try t.count("select id from artists where name_key = 'a'");
    const x = try t.count("select id from albums where title_key = 'x'");

    const tracks = (try get(t, Items, try path(t, "/v1/artists/{d}/top/tracks", .{artist}))).items;
    try expectEqual(3, tracks.len);
    try expectRow(tracks[0], "One", 4, 2);
    // Equal plays are ordered by title.
    try expectRow(tracks[1], "Three", 2, 2);
    try expectRow(tracks[2], "Two", 2, 2);
    const rest = (try get(t, Items, try path(t, "/v1/artists/{d}/top/tracks?limit=1&offset=2", .{artist}))).items;
    try expectEqual(1, rest.len);
    try expectString("Two", rest[0].name);

    const albums = (try get(t, Items, try path(t, "/v1/artists/{d}/top/albums", .{artist}))).items;
    try expectEqual(2, albums.len);
    try expectRow(albums[0], "X", 5, 2);
    try expectRow(albums[1], "Y", 1, 1);

    const Track = struct { title: []const u8, artist: struct { name: []const u8 }, duration_ms: ?i64, plays: i64, listeners: i64 };
    const on_x = (try get(t, struct { items: []const Track }, try path(t, "/v1/albums/{d}/tracks", .{x}))).items;
    try expectEqual(2, on_x.len);
    try expectString("One", on_x[0].title);
    try expectString("A", on_x[0].artist.name);
    try expectEqual(null, on_x[0].duration_ms);
    try expectEqual(3, on_x[0].plays);
    try expectEqual(1, on_x[0].listeners);
    try expectString("Two", on_x[1].title);
    try expectEqual(2, on_x[1].plays);
    try expectEqual(2, on_x[1].listeners);
}

test "private listeners are neither counted nor named" {
    const t = try TestApp.start(allocator, .{});
    defer t.deinit();
    _ = try history(t);
    const eve = try t.user("eve");
    try listen(t, eve, "A", "One", "X", 5, 60_000);
    try listen(t, eve, "Hidden", "Alone", "Secret", 4, 70_000);
    _ = try t.pool.exec("insert into genres (name) values ('rock')", .{});
    _ = try t.pool.exec("insert into artist_genres select a.id, g.id, 1 from artists a, genres g where a.name in ('A', 'Hidden')", .{});
    _ = try t.pool.exec("update users set is_private = true where username = 'eve'", .{});

    const Case = struct { kind: []const u8, sql: []const u8, ann: i64, bob: i64 };
    for ([_]Case{
        .{ .kind = "artists", .sql = "select id from artists where name_key = 'a'", .ann = 5, .bob = 3 },
        .{ .kind = "albums", .sql = "select id from albums where title_key = 'x'", .ann = 4, .bob = 1 },
        .{ .kind = "tracks", .sql = "select id from tracks where title_key = 'one'", .ann = 3, .bob = 1 },
    }) |case| {
        const id = try t.count(case.sql);
        const named = (try get(t, Items, try path(t, "/v1/{s}/{d}/listeners", .{ case.kind, id }))).items;
        try expectEqual(2, named.len);
        try expectString("ann", named[0].username);
        try expectEqual(case.ann, named[0].plays);
        try expectString("bob", named[1].username);
        try expectEqual(case.bob, named[1].plays);
        const totals = try get(t, struct { plays: i64, listeners: i64 }, try path(t, "/v1/{s}/{d}", .{ case.kind, id }));
        try expectEqual(case.ann + case.bob, totals.plays);
        try expectEqual(2, totals.listeners);
        for ((try get(t, Items, try path(t, "/v1/charts/{s}?days=30", .{case.kind}))).items) |item| {
            for ([_][]const u8{ "Hidden", "Secret", "Alone" }) |name| try std.testing.expect(!std.mem.eql(u8, name, item.name));
            try std.testing.expect(item.listeners <= 2);
        }
    }

    const hidden = try t.count("select id from artists where name = 'Hidden'");
    const secret = try t.count("select id from albums where title = 'Secret'");
    for ([_][]const u8{
        try path(t, "/v1/artists/{d}/top/tracks", .{hidden}),
        try path(t, "/v1/artists/{d}/top/albums", .{hidden}),
        try path(t, "/v1/albums/{d}/tracks", .{secret}),
    }) |url| try expectEqual(0, (try get(t, Items, url)).items.len);
    const Genre = struct { top_artists: []const struct { name: []const u8, plays: i64 } };
    for ((try get(t, Genre, try path(t, "/v1/genres/{d}", .{try t.count("select id from genres")}))).top_artists) |artist| {
        try expectEqual(@as(i64, if (std.mem.eql(u8, artist.name, "A")) 8 else 0), artist.plays);
    }

    // On Last.fm's API too, where the user still reads their own count.
    const Info = struct { track: struct { playcount: []const u8, listeners: []const u8, userplaycount: ?[]const u8 = null } };
    const info = "/2.0/?api_key=any&format=json&method=track.getInfo&artist=Hidden&track=Alone";
    const stranger = (try get(t, Info, info)).track;
    try expectString("0", stranger.playcount);
    try expectString("0", stranger.listeners);
    const own = (try get(t, Info, try path(t, "{s}&username=eve&sk={s}", .{ info, eve.token }))).track;
    try expectString("0", own.playcount);
    try expectString("4", own.userplaycount.?);

    // Nor does the order of anything tell: one public play goes before four private ones.
    const ann = try t.count("select id from users where username = 'ann'");
    try listen(t, .{ .id = ann, .name = "ann", .token = "" }, "Zed", "Alone", null, 1, 80_000);
    const Found = struct { tracks: []const struct { artist: struct { name: []const u8 } } };
    try expectString("Zed", (try get(t, Found, "/v1/search?q=alone&kind=tracks")).tracks[0].artist.name);
    try listen(t, .{ .id = ann, .name = "ann", .token = "" }, "Hidden", "Alone", "Public", 1, 90_000);
    const On = struct { track: struct { album: struct { title: []const u8 } } };
    try expectString("Public", (try get(t, On, info)).track.album.title);
}

test "charts put listeners before plays and keep to their days" {
    const t = try TestApp.start(allocator, .{});
    defer t.deinit();
    const ann = try t.user("ann");
    const bob = try t.user("bob");
    try listen(t, ann, "Crowd", "Sing", "Choir", 1, 1000);
    try listen(t, bob, "Crowd", "Sing", "Choir", 1, 2000);
    try listen(t, ann, "Heavy", "Again", "Loop", 10, 3000);
    try listen(t, ann, "Old", "Gone", null, 1, 8 * day);

    const week = (try get(t, Items, "/v1/charts/artists")).items;
    try expectEqual(2, week.len);
    try expectRow(week[0], "Crowd", 2, 2);
    try expectEqual(null, week[0].artist);
    try expectRow(week[1], "Heavy", 10, 1);
    const month = (try get(t, Items, "/v1/charts/artists?days=30")).items;
    try expectEqual(3, month.len);
    try expectString("Old", month[2].name);

    const albums = (try get(t, Items, "/v1/charts/albums")).items;
    try expectEqual(2, albums.len);
    try expectRow(albums[0], "Choir", 2, 2);
    try expectString("Crowd", albums[0].artist.?);
    const tracks = (try get(t, Items, "/v1/charts/tracks?limit=1&offset=1")).items;
    try expectEqual(1, tracks.len);
    try expectRow(tracks[0], "Again", 10, 1);
    try expectString("Heavy", tracks[0].artist.?);
}

test "user search finds public names by their start" {
    const t = try TestApp.start(allocator, .{});
    defer t.deinit();
    for ([_][]const u8{ "Ann", "anna", "ann_b", "annXbc", "annie", "bob" }) |name| _ = try t.user(name);
    _ = try t.pool.exec("update users set is_private = true where username = 'annie'", .{});

    const Users = struct { users: []const struct { username: []const u8, created_at: i64 } };
    const found = (try get(t, Users, "/v1/users?q=AN")).users;
    try expectEqual(4, found.len);
    try expectString("Ann", found[0].username);
    try expectString("anna", found[1].username);
    try expectString("ann_b", found[2].username);
    try expectString("annXbc", found[3].username);

    const literal = (try get(t, Users, "/v1/users?q=ann_")).users;
    try expectEqual(1, literal.len);
    try expectString("ann_b", literal[0].username);
    for ([_][]const u8{ "/v1/users?q=%25", "/v1/users", "/v1/users?q=abcdefghijklmnopqrstuvwxyz1234567" }) |empty| {
        try expectEqual(0, (try get(t, Users, empty)).users.len);
    }
}

test "new reads refuse unknown items and bad numbers" {
    const t = try TestApp.start(allocator, .{});
    defer t.deinit();
    _ = try history(t);
    const artist = try t.count("select id from artists where name_key = 'a'");

    for ([_][]const u8{
        "/v1/artists/999999/top/tracks",
        "/v1/artists/999999/listeners",
        "/v1/albums/999999/listeners",
        "/v1/tracks/999999/listeners",
        "/v1/albums/999999/tracks",
        "/v1/charts/genres",
        try path(t, "/v1/artists/{d}/top/genres", .{artist}),
    }) |missing| try expectEqual(404, (try t.request(.GET, missing, &.{}, null)).status);
    for ([_][]const u8{
        "/v1/charts/artists?days=31",
        "/v1/charts/artists?limit=0",
        "/v1/users?q=a&limit=0",
        try path(t, "/v1/artists/{d}/top/tracks?limit=0", .{artist}),
        try path(t, "/v1/artists/{d}/listeners?limit=0", .{artist}),
    }) |bad| try expectEqual(400, (try t.request(.GET, bad, &.{}, null)).status);
}
