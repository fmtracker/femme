//! Cover art from liebe, then the Cover Art Archive, then a placeholder: a known album or artist
//! always has an image. Nothing of it is stored here; liebe caches. Covers users supplied for their
//! own plays are served from the database.
const std = @import("std");
const httpz = @import("httpz");
const api = @import("api/common.zig");
const auth = @import("auth.zig");
const corrections = @import("corrections.zig");
const covers = @import("covers.zig");
const db = @import("db/db.zig");
const upstream = @import("upstream.zig");
const App = @import("app.zig").App;
const RequestContext = @import("app.zig").RequestContext;

const log = std.log.scoped(.art);
const Allocator = std.mem.Allocator;

const max_image = 10 * 1024 * 1024;
/// Upstream fetches hold request threads, so only a few may wait at once.
const max_fetches = 8;
const placeholder = @embedFile("placeholder.svg");

pub fn routes(router: anytype) void {
    router.get("/v1/art/albums/:id", albumArt, .{});
    router.get("/v1/art/artists/:id", artistArt, .{});
    router.get("/v1/art/covers/:key", coverArt, .{});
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
    if (app.art_fetches.fetchAdd(1, .monotonic) >= max_fetches) {
        _ = app.art_fetches.fetchSub(1, .monotonic);
        return null;
    }
    defer _ = app.art_fetches.fetchSub(1, .monotonic);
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
        res.header("X-Art-Source", "placeholder");
        res.header("Content-Type", "image/svg+xml");
        // Short, so real art shows up soon after a source recovers.
        res.header("Cache-Control", "public, max-age=300");
        res.body = placeholder;
    }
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

fn albumArt(context: *RequestContext, req: *httpz.Request, res: *httpz.Response) !void {
    const app = context.app;
    const id = std.fmt.parseInt(i64, req.param("id").?, 10) catch return api.fail(res, .not_found, "no such album");
    const size = try sizeParam(req, res) orelse return;
    const Album = struct { artist: []const u8, title: []const u8, mbid: ?[]const u8 };
    const album = blk: {
        const conn = try app.pool.acquire();
        defer app.pool.release(conn);
        break :blk try db.one(Album, conn, req.arena, "select a.name, al.title, al.mbid::text from albums al join artists a on a.id = al.artist_id where al.id = $1", .{id}) orelse
            return api.fail(res, .not_found, "no such album");
    };
    var image = try fetch(app, res.arena, "liebe", try liebeUrl(res.arena, app.config.liebe_url, album.artist, album.title, size));
    if (image == null) if (album.mbid) |mbid| {
        const url = try std.fmt.allocPrint(res.arena, "{s}/release-group/{s}/front-{s}", .{ app.config.caa_url, mbid, size.pixels() });
        image = try fetch(app, res.arena, "coverartarchive", url);
    };
    send(res, image);
}

/// Whoever has the address may see it: pages load images without a token.
fn coverArt(context: *RequestContext, req: *httpz.Request, res: *httpz.Response) !void {
    const key = req.param("key").?;
    if (auth.parseSecret(key) == null) return api.fail(res, .not_found, "no such cover");
    const Cover = struct { image: []const u8 };
    const conn = try context.app.pool.acquire();
    defer context.app.pool.release(conn);
    const cover = try db.one(Cover, conn, res.arena, "select image from covers where key = $1", .{key}) orelse
        return api.fail(res, .not_found, "no such cover");
    send(res, .{ .source = "user", .content_type = imageType(cover.image) orelse return error.NotAnImage, .body = cover.image });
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
        .full => try api.fail(res, .invalid_request, "your covers use all of their 100 MB, remove some first"),
        .too_many => try api.fail(res, .rate_limited, "at most 500 new covers an hour, try again later"),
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
        break :blk try db.one(Artist, conn, req.arena, "select a.name from artists x join artists a on a.id = coalesce(x.redirect_id, x.id) where x.id = $1", .{id}) orelse
            return api.fail(res, .not_found, "no such artist");
    };
    send(res, try fetch(app, res.arena, "liebe", try liebeUrl(res.arena, app.config.liebe_url, artist.name, null, size)));
}
