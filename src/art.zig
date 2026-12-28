//! Cover art from liebe, then the Cover Art Archive, then a placeholder: a known album or artist
//! always has an image. Nothing of it is stored here; liebe caches. Covers users supplied for their
//! own plays and profiles come from where `objects` keeps them.
const std = @import("std");
const httpz = @import("httpz");
const pg = @import("pg");
const api = @import("api/common.zig");
const auth = @import("auth.zig");
const catalog = @import("catalog.zig");
const corrections = @import("corrections.zig");
const covers = @import("covers.zig");
const db = @import("db/db.zig");
const objects = @import("objects.zig");
const upstream = @import("upstream.zig");
const App = @import("app.zig").App;
const RequestContext = @import("app.zig").RequestContext;

const log = std.log.scoped(.art);
const Allocator = std.mem.Allocator;

const max_image = 10 * 1024 * 1024;
/// Requests that ask upstream. They hold request threads, so only a few may wait at once.
pub const Fetches = struct {
    mutex: std.Io.Mutex = .init,
    /// Hashes of the clients' addresses.
    addresses: [16]?u64 = @splat(null),

    const max_per_address = 8;

    /// The place taken, or null when there is none left for this address.
    fn take(fetches: *Fetches, io: std.Io, address: u64) !?*?u64 {
        try fetches.mutex.lock(io);
        defer fetches.mutex.unlock(io);
        var free: ?*?u64 = null;
        var same: usize = 0;
        for (&fetches.addresses) |*place| {
            if (place.* == null) free = place;
            if (place.* == address) same += 1;
        }
        if (same >= max_per_address) return null;
        (free orelse return null).* = address;
        return free;
    }

    fn give(fetches: *Fetches, io: std.Io, place: *?u64) void {
        fetches.mutex.lockUncancelable(io);
        defer fetches.mutex.unlock(io);
        place.* = null;
    }
};

test "one address leaves art fetches for others" {
    const io = std.testing.io;
    var fetches: Fetches = .{};
    var first: ?*?u64 = null;
    for (0..8) |_| first = (try fetches.take(io, 100)).?;
    try std.testing.expectEqual(null, try fetches.take(io, 100));
    for (0..8) |i| try std.testing.expect(try fetches.take(io, 200 + i) != null);
    try std.testing.expectEqual(null, try fetches.take(io, 300));
    fetches.give(io, first.?);
    try std.testing.expect(try fetches.take(io, 100) != null);
}
const placeholder = @embedFile("placeholder.svg");

pub fn routes(router: anytype) void {
    router.get("/v1/art/albums/:id", albumArt, .{});
    router.get("/v1/art/artists/:id", artistArt, .{});
    router.get("/v1/art/covers/:key", userImage(.covers), .{});
    router.get("/v1/art/profiles/:key", userImage(.profile_images), .{});
    router.put("/v1/me/covers/:track", setCover, .{});
    router.delete("/v1/me/covers/:track", removeCover, .{});
}

const Size = enum {
    small,
    medium,
    large,

    /// The Cover Art Archive's thumbnail widths.
    fn pixels(size: Size) []const u8 {
        return switch (size) {
            .small => "250",
            .medium => "500",
            .large => "1200",
        };
    }
};

const Image = struct { source: []const u8, content_type: []const u8, body: []const u8 };

/// What the bytes are, whatever the server called them; null for anything but JPEG, PNG and WebP.
pub fn imageType(body: []const u8) ?[]const u8 {
    if (std.mem.startsWith(u8, body, "\xff\xd8\xff")) return "image/jpeg";
    if (std.mem.startsWith(u8, body, "\x89PNG\r\n\x1a\n")) return "image/png";
    if (body.len >= 12 and std.mem.eql(u8, body[0..4], "RIFF") and std.mem.eql(u8, body[8..12], "WEBP")) return "image/webp";
    return null;
}

/// The image at `url`, or null when the source does not have a usable one.
fn fetch(app: *App, arena: Allocator, source: []const u8, url: []const u8) !?Image {
    const response = upstream.get(app.io, &app.http_client, arena, url, .{ .timeout = app.art_timeout, .max_body = max_image }) catch |err| switch (err) {
        error.NotFound => return null,
        error.OutOfMemory, error.Canceled => return err,
        error.Busy, error.Unavailable, error.BadResponse => {
            log.warn("{s}: {t}", .{ source, err });
            return null;
        },
    };
    const content_type = imageType(response.body) orelse return null;
    // Both the label and the bytes must say image.
    if (!std.ascii.startsWithIgnoreCase(response.content_type, content_type)) return null;
    return .{ .source = source, .content_type = content_type, .body = response.body };
}

fn send(res: *httpz.Response, image: ?Image) void {
    res.header("X-Content-Type-Options", "nosniff");
    if (image) |found| {
        res.header("X-Art-Source", found.source);
        res.header("Content-Type", found.content_type);
        res.header("Cache-Control", "public, max-age=86400");
        res.body = found.body;
    } else {
        // Short, so real art shows up soon after a source recovers.
        sendPlaceholder(res, "public, max-age=300");
    }
}

fn sendPlaceholder(res: *httpz.Response, cache_control: []const u8) void {
    res.header("X-Art-Source", "placeholder");
    res.header("Content-Type", "image/svg+xml");
    res.header("Cache-Control", cache_control);
    res.body = placeholder;
}

/// A place for asking upstream. Without one, this has answered with a placeholder nobody keeps,
/// since the image may well exist, and returns null.
fn takePlace(context: *RequestContext, req: *httpz.Request, res: *httpz.Response) !?*?u64 {
    const address = std.hash.Wyhash.hash(0, try context.clientIp(req));
    if (try context.app.art_fetches.take(context.app.io, address)) |place| return place;
    res.header("X-Content-Type-Options", "nosniff");
    sendPlaceholder(res, "no-store");
    return null;
}

fn sizeParam(req: *httpz.Request, res: *httpz.Response) !?Size {
    const name = (try req.query()).get("size") orelse return .medium;
    if (std.meta.stringToEnum(Size, name)) |size| return size;
    try api.fail(res, .invalid_request, "size is small, medium or large");
    return null;
}

/// `<liebe>/art/<kind>?artist=..[&album=..]&size=..`
fn liebeUrl(arena: Allocator, base: []const u8, artist: []const u8, album: ?[]const u8, size: Size) ![]const u8 {
    var url: std.ArrayList(u8) = .empty;
    try url.print(arena, "{s}/art/{s}?artist=", .{ base, if (album == null) "artist" else "album" });
    try upstream.encode(arena, &url, artist);
    if (album) |title| {
        try url.appendSlice(arena, "&album=");
        try upstream.encode(arena, &url, title);
    }
    try url.print(arena, "&size={t}", .{size});
    return url.items;
}

/// Answers with the picture an admin gave the item, if there is one.
fn chosen(conn: *pg.Conn, res: *httpz.Response, comptime kind: catalog.Kind, id: i64) !bool {
    const Stored = struct { image: []const u8 };
    const item = if (kind == .artists) try catalog.followArtist(conn, id) else id;
    const stored = try db.one(Stored, conn, res.arena, "select image from item_pictures where kind = '" ++ @tagName(kind) ++ "' and item_id = $1", .{item}) orelse return false;
    send(res, .{ .source = "admin", .content_type = imageType(stored.image) orelse return error.NotAnImage, .body = stored.image });
    return true;
}

fn albumArt(context: *RequestContext, req: *httpz.Request, res: *httpz.Response) !void {
    const app = context.app;
    const id = std.fmt.parseInt(i64, req.param("id").?, 10) catch return api.fail(res, .not_found, "no such album");
    const size = try sizeParam(req, res) orelse return;
    const Album = struct { artist: []const u8, title: []const u8, mbid: ?[]const u8 };
    const album = blk: {
        const conn = try app.pool.acquire();
        defer app.pool.release(conn);
        if (try chosen(conn, res, .albums, id)) return;
        break :blk try db.one(Album, conn, req.arena, "select a.name, al.title, al.mbid::text from albums al join artists a on a.id = al.artist_id where al.id = $1", .{id}) orelse
            return api.fail(res, .not_found, "no such album");
    };
    const place = try takePlace(context, req, res) orelse return;
    defer app.art_fetches.give(app.io, place);
    var image = try fetch(app, res.arena, "liebe", try liebeUrl(res.arena, app.config.liebe_url, album.artist, album.title, size));
    if (image == null) if (album.mbid) |mbid| {
        const url = try std.fmt.allocPrint(res.arena, "{s}/release-group/{s}/front-{s}", .{ app.config.caa_url, mbid, size.pixels() });
        image = try fetch(app, res.arena, "coverartarchive", url);
    };
    send(res, image);
}

/// Whoever has the address may see it: pages load images without a token.
fn userImage(comptime table: objects.Table) fn (*RequestContext, *httpz.Request, *httpz.Response) anyerror!void {
    return struct {
        fn handle(context: *RequestContext, req: *httpz.Request, res: *httpz.Response) anyerror!void {
            const key = req.param("key").?;
            if (auth.parseSecret(key) == null) return api.fail(res, .not_found, "no such image");
            const Stored = struct { key: []const u8, image: ?[]const u8 };
            const stored = found: {
                const conn = try context.app.pool.acquire();
                defer context.app.pool.release(conn);
                break :found try db.one(Stored, conn, res.arena, "select key, image from " ++ @tagName(table) ++ " where key = $1", .{key}) orelse
                    return api.fail(res, .not_found, "no such image");
            };
            const image = objects.load(context.app, res.arena, table, stored.key, stored.image) catch |err| {
                if (!objects.isOutage(err)) return err;
                return api.fail(res, .internal, "this image cannot be read right now");
            };
            send(res, .{ .source = "user", .content_type = imageType(image) orelse return error.NotAnImage, .body = image });
        }
    }.handle;
}

/// The body is the image itself.
fn setCover(context: *RequestContext, req: *httpz.Request, res: *httpz.Response) !void {
    const caller = try context.require(req, res, .scrobble) orelse return;
    const track_id = std.fmt.parseInt(i64, req.param("track").?, 10) catch return api.fail(res, .not_found, "no such track");
    switch (try covers.set(context.app, req.arena, caller.user_id, track_id, req.body() orelse "")) {
        .stored => res.status = 204,
        .no_track => try api.fail(res, .not_found, "no such track"),
        .not_image => try api.fail(res, .invalid_request, "send a JPEG, PNG or WebP image"),
        .too_large => try api.fail(res, .invalid_request, "a cover is at most 1 MB"),
        .turned_off => try api.turnedOff(res, "new pictures"),
        .full => try api.failWith(res, .invalid_request, "your covers use all of their {d} MB, remove some first", .{context.app.values().covers_bytes / (1024 * 1024)}),
        .unavailable => try api.fail(res, .internal, "images cannot be stored right now, try again later"),
        .too_many => try api.failWith(res, .rate_limited, "at most {d} new covers an hour, try again later", .{context.app.values().covers_per_hour}),
    }
}

fn removeCover(context: *RequestContext, req: *httpz.Request, res: *httpz.Response) !void {
    const caller = try context.require(req, res, .scrobble) orelse return;
    const track_id = std.fmt.parseInt(i64, req.param("track").?, 10) catch return api.fail(res, .not_found, "no such track");
    const conn = try context.app.pool.acquire();
    defer context.app.pool.release(conn);
    const current = try corrections.current(conn, req.arena, caller.user_id, .tracks, track_id) orelse track_id;
    _ = try conn.exec("delete from covers where user_id = $1 and track_id = $2", .{ caller.user_id, current });
    res.status = 204;
}

fn artistArt(context: *RequestContext, req: *httpz.Request, res: *httpz.Response) !void {
    const app = context.app;
    const id = std.fmt.parseInt(i64, req.param("id").?, 10) catch return api.fail(res, .not_found, "no such artist");
    const size = try sizeParam(req, res) orelse return;
    const Artist = struct { name: []const u8 };
    const artist = blk: {
        const conn = try app.pool.acquire();
        defer app.pool.release(conn);
        if (try chosen(conn, res, .artists, id)) return;
        break :blk try db.one(Artist, conn, req.arena, "select a.name from artists x join artists a on a.id = coalesce(x.redirect_id, x.id) where x.id = $1", .{id}) orelse
            return api.fail(res, .not_found, "no such artist");
    };
    const place = try takePlace(context, req, res) orelse return;
    defer app.art_fetches.give(app.io, place);
    send(res, try fetch(app, res.arena, "liebe", try liebeUrl(res.arena, app.config.liebe_url, artist.name, null, size)));
}
