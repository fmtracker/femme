const std = @import("std");
const femme = @import("femme");
const harness = @import("harness.zig");

const TestApp = harness.TestApp;
const allocator = std.testing.allocator;
const expect = std.testing.expect;
const expectEqual = std.testing.expectEqual;
const expectString = std.testing.expectEqualStrings;

const png = "\x89PNG\r\n\x1a\n-pixels";
const jpeg = "\xff\xd8\xff-pixels";

const History = struct { scrobbles: []const struct { track: struct { title: []const u8 }, cover: ?[]const u8 } };

fn encode(t: *TestApp, image: []const u8) ![]const u8 {
    const encoder = std.base64.standard.Encoder;
    return encoder.encode(try t.arena.allocator().alloc(u8, encoder.calcSize(image.len)), image);
}

/// The address of the cover on the user's latest play.
fn cover(t: *TestApp, name: []const u8, token: ?[]const u8) !?[]const u8 {
    const path = try std.fmt.allocPrint(t.arena.allocator(), "/v1/users/{s}/scrobbles", .{name});
    return (try t.parse(History, try t.json(.GET, path, token, null))).scrobbles[0].cover;
}

fn put(t: *TestApp, path: []const u8, token: []const u8, image: []const u8) !harness.Response {
    const bearer = try std.fmt.allocPrint(t.arena.allocator(), "Bearer {s}", .{token});
    return t.request(.PUT, path, &.{ .{ .name = "authorization", .value = bearer }, .{ .name = "content-type", .value = "image/png" } }, image);
}

test "a cover sent with a play shows on that user's plays only" {
    const t = try TestApp.start(allocator, .{ .public_url = "https://api.example" });
    defer t.deinit();
    const user = try t.user("rae");
    const other = try t.user("sam");
    const play = .{ .artist = "Unknown", .title = "Demo", .listened_at = 1_700_000_000 };
    const sent = try t.json(.POST, "/v1/scrobbles", user.token, .{ .scrobbles = .{.{ .artist = "Unknown", .title = "Demo", .listened_at = 1_700_000_000, .cover = try encode(t, png) }} });
    try expectEqual(200, sent.status);
    try expectEqual(0, (try t.parse(struct { covers_refused: u32 }, sent)).covers_refused);
    try expectEqual(200, (try t.json(.POST, "/v1/scrobbles", other.token, .{ .scrobbles = .{play} })).status);

    const path = (try cover(t, "rae", null)).?;
    const image = try t.request(.GET, path, &.{}, null);
    try expectEqual(200, image.status);
    try expectString(png, image.body);
    try expectString("image/png", image.header("content-type").?);
    try expectString("nosniff", image.header("x-content-type-options").?);
    try expectString("user", image.header("x-art-source").?);
    try expectEqual(null, try cover(t, "sam", null));

    const Recent = struct { recenttracks: struct { track: []const struct { image: []const struct { @"#text": []const u8 } } } };
    const recent = try t.parse(Recent, try t.request(.GET, "/2.0/?api_key=any&format=json&method=user.getRecentTracks&user=rae", &.{}, null));
    for (recent.recenttracks.track[0].image) |size| try expectString(try std.mem.concat(t.arena.allocator(), u8, &.{ "https://api.example", path }), size.@"#text");
}

test "a cover can come with what is playing, change and go" {
    const t = try TestApp.start(allocator, .{});
    defer t.deinit();
    const user = try t.user("tia");
    const playing = .{ .artist = "Unknown", .title = "Demo", .cover = try encode(t, jpeg) };
    const Profile = struct { now_playing: struct { cover: ?[]const u8 } };
    try expectEqual(204, (try t.json(.PUT, "/v1/now-playing", user.token, playing)).status);
    const first = (try t.parse(Profile, try t.request(.GET, "/v1/users/tia", &.{}, null))).now_playing.cover.?;
    // The same image keeps its address, so browsers keep their copy.
    try expectEqual(204, (try t.json(.PUT, "/v1/now-playing", user.token, playing)).status);
    try expectString(first, (try t.parse(Profile, try t.request(.GET, "/v1/users/tia", &.{}, null))).now_playing.cover.?);

    try expectEqual(204, (try put(t, "/v1/me/covers/1", user.token, png)).status);
    const second = (try t.parse(Profile, try t.request(.GET, "/v1/users/tia", &.{}, null))).now_playing.cover.?;
    try expectString(png, (try t.request(.GET, second, &.{}, null)).body);
    try expectEqual(404, (try t.request(.GET, first, &.{}, null)).status);

    for (0..2) |_| try expectEqual(204, (try t.json(.DELETE, "/v1/me/covers/1", user.token, null)).status);
    try expectEqual(404, (try t.request(.GET, second, &.{}, null)).status);
    try expectEqual(null, (try t.parse(Profile, try t.request(.GET, "/v1/users/tia", &.{}, null))).now_playing.cover);
}

test "a bad cover is refused and its play is kept" {
    const t = try TestApp.start(allocator, .{});
    defer t.deinit();
    const user = try t.user("uli");
    const large = try t.arena.allocator().alloc(u8, femme.covers.max_image + 1);
    @memset(large, 0);
    @memcpy(large[0..jpeg.len], jpeg);
    for ([_][]const u8{ "not base64!", try encode(t, "<svg onload=alert(1)>"), try encode(t, large), "" }, 0..) |bad, i| {
        const sent = try t.json(.POST, "/v1/scrobbles", user.token, .{ .scrobbles = .{.{ .artist = "A", .title = "T", .listened_at = 1_700_000_000 + @as(i64, @intCast(i)), .cover = bad }} });
        const result = try t.parse(struct { accepted: u32, covers_refused: u32 }, sent);
        try expectEqual(1, result.accepted);
        try expectEqual(1, result.covers_refused);
    }
    // The largest allowed image fits in a request, encoded too.
    const largest = large[0..femme.covers.max_image];
    try expectEqual(204, (try t.json(.PUT, "/v1/now-playing", user.token, .{ .artist = "A", .title = "T", .cover = try encode(t, largest) })).status);
    const stored = try t.request(.GET, (try cover(t, "uli", null)).?, &.{}, null);
    try expect(std.mem.eql(u8, largest, stored.body));

    try expectEqual(400, (try put(t, "/v1/me/covers/1", user.token, "<svg/>")).status);
    try expectEqual(400, (try put(t, "/v1/me/covers/1", user.token, large)).status);
    try expectEqual(404, (try put(t, "/v1/me/covers/99", user.token, png)).status);
    try expectEqual(401, (try t.request(.PUT, "/v1/me/covers/1", &.{}, png)).status);
    try expectEqual(404, (try t.request(.GET, "/v1/art/covers/00000000000000000000000000000000", &.{}, null)).status);
    try expectEqual(404, (try t.request(.GET, "/v1/art/covers/x", &.{}, null)).status);
}

test "one request stores at most 50 covers, and every play" {
    const t = try TestApp.start(allocator, .{});
    defer t.deinit();
    const user = try t.user("uma");
    const Play = struct { artist: []const u8 = "A", title: []const u8, listened_at: i64 = 1_700_000_000, cover: []const u8 };
    const plays = try t.arena.allocator().alloc(Play, 51);
    for (plays, 0..) |*play, i| play.* = .{ .title = try std.fmt.allocPrint(t.arena.allocator(), "T{d}", .{i}), .cover = try encode(t, png) };
    const result = try t.parse(struct { accepted: u32, covers_refused: u32 }, try t.json(.POST, "/v1/scrobbles", user.token, .{ .scrobbles = plays }));
    try expectEqual(51, result.accepted);
    try expectEqual(1, result.covers_refused);
    try expectEqual(50, try t.count("select count(*) from covers"));
}

test "a user's covers have a total size, and go with the account" {
    const t = try TestApp.start(allocator, .{});
    defer t.deinit();
    const user = try t.user("vic");
    const other = try t.user("wes");
    const conn = try t.pool.acquire();
    for ([_][]const u8{ "One", "Two" }) |title| _ = try femme.catalog.resolve(conn, .{ .artist = "A", .title = title, .listened_at = 0 });
    // 100 MB less one byte, on the first track.
    _ = try conn.exec("insert into covers (user_id, track_id, key, size, digest) values ($1, 1, 'full', 104857599, '')", .{user.id});
    t.pool.release(conn);
    try expectEqual(400, (try put(t, "/v1/me/covers/2", user.token, png)).status);
    try expectEqual(204, (try put(t, "/v1/me/covers/2", other.token, png)).status);
    // Replacing the big one frees its space.
    try expectEqual(204, (try put(t, "/v1/me/covers/1", user.token, png)).status);
    try expectEqual(204, (try put(t, "/v1/me/covers/2", user.token, png)).status);
    // New images are counted by the hour; the one already there is not new.
    _ = try t.pool.exec("update rate_limits set count = 500 where bucket = 'cover:' || $1::bigint", .{user.id});
    try expectEqual(429, (try put(t, "/v1/me/covers/1", user.token, jpeg)).status);
    try expectEqual(204, (try put(t, "/v1/me/covers/1", user.token, png)).status);
    try expectEqual(204, (try put(t, "/v1/me/covers/1", other.token, jpeg)).status);
    _ = try t.pool.exec("delete from users where username = 'vic'", .{});
    try expectEqual(2, try t.count("select count(*) from covers"));
}
