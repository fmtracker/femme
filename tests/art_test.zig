const std = @import("std");
const femme = @import("femme");
const harness = @import("harness.zig");
const fake = @import("fake.zig");

const TestApp = harness.TestApp;
const Fake = fake.Fake;
const allocator = std.testing.allocator;
const expect = std.testing.expect;
const expectEqual = std.testing.expectEqual;
const expectString = std.testing.expectEqualStrings;

const png = "\x89PNG\r\n\x1a\n-pixels";
const jpeg = "\xff\xd8\xff-pixels";
const webp = "RIFF\x04\x00\x00\x00WEBP";
const release_group = "48140466-cff6-3222-bd55-63c27e43190d";

const Ids = struct { album: []const u8, artist: []const u8 };

/// An album and artist whose names need escaping in a query string.
fn catalogue(t: *TestApp) !Ids {
    const conn = try t.pool.acquire();
    defer t.pool.release(conn);
    _ = try femme.catalog.resolve(conn, .{ .artist = "Björk", .title = "T", .album = "Me & You", .listened_at = 0 });
    _ = try conn.exec("update albums set mbid = $1", .{release_group});
    const arena = t.arena.allocator();
    return .{
        .album = try std.fmt.allocPrint(arena, "/v1/art/albums/{d}", .{try t.count("select id from albums")}),
        .artist = try std.fmt.allocPrint(arena, "/v1/art/artists/{d}", .{try t.count("select id from artists")}),
    };
}

fn art(t: *TestApp, path: []const u8) !harness.Response {
    const response = try t.request(.GET, path, &.{}, null);
    try expectEqual(200, response.status);
    try expectString("nosniff", response.header("x-content-type-options").?);
    return response;
}

fn expectPlaceholder(response: harness.Response) !void {
    try expectString("placeholder", response.header("x-art-source").?);
    try expectString("image/svg+xml", response.header("content-type").?);
    try expectString("public, max-age=300", response.header("cache-control").?);
    try expect(std.mem.startsWith(u8, response.body, "<svg"));
}

test "liebe answers for albums and artists" {
    const liebe = try Fake.start(allocator, &.{
        .{ .match = "/art/album?artist=Bj%C3%B6rk&album=Me%20%26%20You&size=medium", .body = png, .content_type = "image/png" },
        .{ .match = "/art/artist?artist=Bj%C3%B6rk&size=small", .body = webp, .content_type = "image/webp" },
    });
    defer liebe.deinit();
    const t = try TestApp.start(allocator, .{ .liebe_url = liebe.url });
    defer t.deinit();
    const ids = try catalogue(t);

    const album = try art(t, ids.album);
    try expectString("liebe", album.header("x-art-source").?);
    try expectString("image/png", album.header("content-type").?);
    try expectString("public, max-age=86400", album.header("cache-control").?);
    try expectString(png, album.body);

    const artist = try art(t, try std.fmt.allocPrint(t.arena.allocator(), "{s}?size=small", .{ids.artist}));
    try expectString(webp, artist.body);
}

test "the Cover Art Archive is asked when liebe has nothing" {
    const liebe = try Fake.start(allocator, &.{});
    defer liebe.deinit();
    const archive = try Fake.start(allocator, &.{.{ .match = "/release-group/" ++ release_group ++ "/front-1200", .body = jpeg, .content_type = "image/jpeg" }});
    defer archive.deinit();
    const t = try TestApp.start(allocator, .{ .liebe_url = liebe.url, .caa_url = archive.url });
    defer t.deinit();
    const ids = try catalogue(t);

    const response = try art(t, try std.fmt.allocPrint(t.arena.allocator(), "{s}?size=large", .{ids.album}));
    try expectString("coverartarchive", response.header("x-art-source").?);
    try expectString(jpeg, response.body);
    try expectEqual(1, try liebe.count("/art/album"));
    // The archive has no artist images.
    try expectPlaceholder(try art(t, ids.artist));
    try expectEqual(1, archive.requests().len);
}

test "with every source down there is still an image" {
    const t = try TestApp.start(allocator, .{});
    defer t.deinit();
    const ids = try catalogue(t);
    try expectPlaceholder(try art(t, ids.album));
    try expectPlaceholder(try art(t, ids.artist));
}

test "a slow source is abandoned" {
    const liebe = try Fake.start(allocator, &.{.{ .match = "/art/", .body = png, .content_type = "image/png", .delay_ms = 1500 }});
    defer liebe.deinit();
    const t = try TestApp.start(allocator, .{ .liebe_url = liebe.url });
    defer t.deinit();
    const ids = try catalogue(t);
    t.app.art_timeout = .fromMilliseconds(100);
    try expectPlaceholder(try art(t, ids.artist));
}

test "only real images are passed on" {
    const liebe = try Fake.start(allocator, &.{
        .{ .match = "/art/artist", .body = "<html><script>alert(1)</script>", .content_type = "image/jpeg", .times = 1 },
        .{ .match = "/art/artist", .body = "<svg/>", .content_type = "image/svg+xml", .times = 1 },
        .{ .match = "/art/artist", .body = png, .content_type = "text/html", .times = 1 },
    });
    defer liebe.deinit();
    const t = try TestApp.start(allocator, .{ .liebe_url = liebe.url });
    defer t.deinit();
    const ids = try catalogue(t);
    for (0..3) |_| try expectPlaceholder(try art(t, ids.artist));
}

test "a full house answers at once, unknown things are 404" {
    const liebe = try Fake.start(allocator, &.{.{ .match = "/art/", .body = png, .content_type = "image/png" }});
    defer liebe.deinit();
    const t = try TestApp.start(allocator, .{ .liebe_url = liebe.url });
    defer t.deinit();
    const ids = try catalogue(t);

    t.app.art_fetches.addresses = @splat(1);
    for ([_][]const u8{ ids.artist, ids.album }) |path| {
        const full = try art(t, path);
        try expectString("placeholder", full.header("x-art-source").?);
        // A browser that kept it would go on showing it instead of the real image.
        try expectString("no-store", full.header("cache-control").?);
    }
    try expectEqual(0, liebe.requests().len);
    // Each gives its place back.
    t.app.art_fetches.addresses[3] = null;
    for ([_][]const u8{ ids.artist, ids.album }) |path| try expectString("liebe", (try art(t, path)).header("x-art-source").?);

    for ([_][]const u8{ "/v1/art/albums/999999", "/v1/art/artists/x" }) |path| {
        try expectEqual(404, (try t.request(.GET, path, &.{}, null)).status);
    }
    const bad = try std.fmt.allocPrint(t.arena.allocator(), "{s}?size=huge", .{ids.artist});
    try expectEqual(400, (try t.request(.GET, bad, &.{}, null)).status);
}

/// Answers one request on each connection and then closes it, though it said it would keep it.
fn hangUp(server: *std.Io.net.Server) void {
    const io = std.testing.io;
    while (true) {
        const stream = server.accept(io) catch return;
        defer stream.close(io);
        var read_buffer: [4096]u8 = undefined;
        var reader = stream.reader(io, &read_buffer);
        while (reader.interface.takeDelimiterInclusive('\n') catch null) |line| {
            if (line.len <= 2) break;
        }
        var write_buffer: [256]u8 = undefined;
        var writer = stream.writer(io, &write_buffer);
        writer.interface.print("HTTP/1.1 200 OK\r\nContent-Type: image/png\r\nContent-Length: {d}\r\n\r\n{s}", .{ png.len, png }) catch return;
        writer.interface.flush() catch return;
    }
}

test "a connection the source has closed since does not lose the image" {
    const io = std.testing.io;
    const address: std.Io.net.IpAddress = .{ .ip4 = .loopback(0) };
    var server = try address.listen(io, .{});
    defer server.deinit(io);
    var serving = try io.concurrent(hangUp, .{&server});
    defer serving.cancel(io);
    const url = try std.fmt.allocPrint(allocator, "http://127.0.0.1:{d}", .{server.socket.address.getPort()});
    defer allocator.free(url);

    const t = try TestApp.start(allocator, .{ .liebe_url = url });
    defer t.deinit();
    const ids = try catalogue(t);

    for (0..3) |_| try expectString("liebe", (try art(t, ids.album)).header("x-art-source").?);
}
