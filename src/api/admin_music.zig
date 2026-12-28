//! Artists, albums and tracks, as owners change them for everyone. See curation.zig.
const std = @import("std");
const httpz = @import("httpz");
const pg = @import("pg");
const admins = @import("admin.zig");
const api = @import("common.zig");
const art = @import("../art.zig");
const catalog = @import("../catalog.zig");
const curation = @import("../curation.zig");
const db = @import("../db/db.zig");
const redirects = @import("../redirects.zig");
const scrobbles = @import("../scrobbles.zig");
const stats = @import("../stats.zig");
const RequestContext = @import("../app.zig").RequestContext;

const Kind = catalog.Kind;
const Handler = fn (*RequestContext, *httpz.Request, *httpz.Response) anyerror!void;

pub fn routes(router: anytype) void {
    router.get("/v1/admin/artists/:id", showArtist, .{});
    router.get("/v1/admin/albums/:id", showAlbum, .{});
    router.get("/v1/admin/tracks/:id", showTrack, .{});
    inline for (.{ Kind.artists, Kind.albums, Kind.tracks }) |kind| {
        const base = "/v1/admin/" ++ @tagName(kind) ++ "/:id";
        router.patch(base, edit(kind), .{});
        router.post(base ++ "/merge", merge(kind), .{});
        if (kind != .albums) router.post(base ++ "/lookup", lookUp(kind), .{});
        if (kind != .tracks) router.put(base ++ "/picture", setPicture(kind), .{});
        if (kind != .tracks) router.delete(base ++ "/picture", removePicture(kind), .{});
    }
    router.post("/v1/admin/artists/:id/split", split, .{});
}

inline fn one(comptime kind: Kind) []const u8 {
    return switch (kind) {
        .artists => "artist",
        .albums => "album",
        .tracks => "track",
    };
}

/// The `:id` of the route; nothing has the id 0.
fn idOf(req: *httpz.Request) i64 {
    return std.fmt.parseInt(i64, req.param("id").?, 10) catch 0;
}

fn text(arena: std.mem.Allocator, id: i64) ![]const u8 {
    return std.fmt.allocPrint(arena, "{d}", .{id});
}

const OtherName = struct { id: ?i64, name: []const u8 };

fn titles(conn: *pg.Conn, arena: std.mem.Allocator, comptime kind: Kind, id: i64) ![]OtherName {
    return db.all(OtherName, conn, arena, "select null::bigint, title from title_aliases where kind = '" ++ @tagName(kind) ++ "' and item_id = $1 order by title", .{id});
}

fn showArtist(context: *RequestContext, req: *httpz.Request, res: *httpz.Response) !void {
    _ = try admins.require(context, req, res, .owner) orelse return;
    const conn = try context.app.pool.acquire();
    defer context.app.pool.release(conn);
    const Row = struct { id: i64, name: []const u8, mbid: ?[]const u8, country: ?[]const u8, state: []const u8, plays: i64, has_picture: bool };
    const row = try db.one(Row, conn, req.arena, "select id, name, mbid::text, country::text, enrich_state, (select count(*) from scrobbles s join tracks t on t.id = s.track_id" ++ stats.public_plays ++ "where t.artist_id = a.id)," ++
        " exists(select 1 from item_pictures where kind = 'artists' and item_id = a.id) from artists a where id = $1", .{try catalog.followArtist(conn, idOf(req))}) orelse
        return api.fail(res, .not_found, "no such artist");
    try res.json(.{
        .id = row.id,
        .name = row.name,
        .mbid = row.mbid,
        .country = row.country,
        .genres = try curation.genresOf(conn, req.arena, .artists, row.id),
        .fixed = std.mem.eql(u8, row.state, "fixed"),
        .state = row.state,
        .plays = row.plays,
        .has_picture = row.has_picture,
        .other_names = try db.all(OtherName, conn, req.arena, "select id, name from artists where redirect_id = $1 order by name_key", .{row.id}),
    }, .{});
}

fn showAlbum(context: *RequestContext, req: *httpz.Request, res: *httpz.Response) !void {
    _ = try admins.require(context, req, res, .owner) orelse return;
    const conn = try context.app.pool.acquire();
    defer context.app.pool.release(conn);
    const Row = struct { id: i64, title: []const u8, artist_id: i64, artist: []const u8, mbid: ?[]const u8, release_year: ?i32, fixed: bool, plays: i64, has_picture: bool };
    const row = try db.one(Row, conn, req.arena, "select x.id, x.title, a.id, a.name, x.mbid::text, x.release_year::int, x.fixed, (select count(*) from scrobbles s" ++ stats.public_plays ++ "where s.album_id = x.id)," ++
        " exists(select 1 from item_pictures where kind = 'albums' and item_id = x.id) from albums x join artists a on a.id = x.artist_id where x.id = $1", .{idOf(req)}) orelse
        return api.fail(res, .not_found, "no such album");
    try res.json(.{
        .id = row.id,
        .title = row.title,
        .artist = .{ .id = row.artist_id, .name = row.artist },
        .mbid = row.mbid,
        .release_year = row.release_year,
        .fixed = row.fixed,
        .plays = row.plays,
        .has_picture = row.has_picture,
        .other_names = try titles(conn, req.arena, .albums, row.id),
    }, .{});
}

fn showTrack(context: *RequestContext, req: *httpz.Request, res: *httpz.Response) !void {
    _ = try admins.require(context, req, res, .owner) orelse return;
    const conn = try context.app.pool.acquire();
    defer context.app.pool.release(conn);
    const Row = struct { id: i64, title: []const u8, artist_id: i64, artist: []const u8, mbid: ?[]const u8, release_year: ?i32, duration_ms: ?i32, state: []const u8, plays: i64 };
    const row = try db.one(Row, conn, req.arena, "select x.id, x.title, a.id, a.name, x.mbid::text, x.release_year::int, x.duration_ms, x.enrich_state, (select count(*) from scrobbles s" ++ stats.public_plays ++ "where s.track_id = x.id)" ++
        " from tracks x join artists a on a.id = x.artist_id where x.id = $1", .{idOf(req)}) orelse
        return api.fail(res, .not_found, "no such track");
    try res.json(.{
        .id = row.id,
        .title = row.title,
        .artist = .{ .id = row.artist_id, .name = row.artist },
        .mbid = row.mbid,
        .release_year = row.release_year,
        .duration_ms = row.duration_ms,
        .genres = try curation.genresOf(conn, req.arena, .tracks, row.id),
        .fixed = std.mem.eql(u8, row.state, "fixed"),
        .state = row.state,
        .plays = row.plays,
        .other_names = try titles(conn, req.arena, .tracks, row.id),
    }, .{});
}

/// Answers for what was not done, or says which item has it all now.
fn answer(res: *httpz.Response, comptime kind: Kind, outcome: curation.Outcome) !?i64 {
    switch (outcome) {
        .done => |id| {
            try res.json(.{ .id = id }, .{});
            return id;
        },
        .missing => try api.fail(res, .not_found, "no such " ++ one(kind)),
        .taken => try api.fail(res, .conflict, "there is one with that name already, merge them instead"),
        .other_artist => try api.fail(res, .conflict, "they are by different artists, merge those first"),
        .same => try api.fail(res, .conflict, "that is the same one"),
    }
    return null;
}

fn edit(comptime kind: Kind) Handler {
    return struct {
        fn handle(context: *RequestContext, req: *httpz.Request, res: *httpz.Response) anyerror!void {
            const admin = try admins.require(context, req, res, .owner) orelse return;
            const Body = struct { name: ?[]const u8 = null, title: ?[]const u8 = null, country: ?[]const u8 = null, mbid: ?[]const u8 = null, release_year: ?i32 = null, duration_ms: ?i32 = null, genres: ?[]const []const u8 = null };
            const body = api.parseBody(Body, req) catch return api.fail(res, .invalid_request, "expected the fields to change");
            var changes: curation.Changes = .{ .mbid = body.mbid };
            if (if (kind == .artists) body.name else body.title) |name| changes.name = catalog.cleanText(name) orelse return api.fail(res, .invalid_request, "names are 1 to 800 bytes of text");
            if (body.mbid) |mbid| if (mbid.len > 0 and scrobbles.validMbid(mbid) == null) return api.fail(res, .invalid_request, "mbid is an id of MusicBrainz");
            if (kind == .artists) if (body.country) |code| {
                // Also codes that only MusicBrainz has, such as XW.
                if (code.len != 0 and (code.len != 2 or !std.ascii.isUpper(code[0]) or !std.ascii.isUpper(code[1]))) return api.fail(res, .invalid_request, "a country is a code of two capital letters, such as SE");
                changes.country = code;
            };
            if (kind != .artists) if (body.release_year) |year| {
                if (year != 0 and (year < 1000 or year > 2100)) return api.fail(res, .invalid_request, "release_year is 1000 to 2100");
                changes.release_year = year;
            };
            if (kind == .tracks) if (body.duration_ms) |length| {
                if (length != 0 and scrobbles.validDuration(length) == null) return api.fail(res, .invalid_request, "duration_ms is at most a day");
                changes.duration_ms = length;
            };
            if (kind != .albums) if (body.genres) |genres| {
                if (genres.len > curation.max_genres) return api.fail(res, .invalid_request, "at most 10 genres");
                const clean = try req.arena.alloc([]const u8, genres.len);
                for (genres, clean) |genre, *out| {
                    out.* = catalog.cleanText(genre) orelse "";
                    if (out.len == 0 or out.len > 100) return api.fail(res, .invalid_request, "a genre is 1 to 100 bytes of text");
                }
                changes.genres = clean;
            };
            var fields: std.ArrayList([]const u8) = .empty;
            inline for (@typeInfo(curation.Changes).@"struct".field_names) |name| if (@field(changes, name) != null) try fields.append(req.arena, name);
            if (fields.items.len == 0) return api.fail(res, .invalid_request, "expected the fields to change");

            const conn = try context.app.pool.acquire();
            defer context.app.pool.release(conn);
            const Before = struct { name: []const u8 };
            const id = if (kind == .artists) try catalog.followArtist(conn, idOf(req)) else idOf(req);
            const before = try db.one(Before, conn, req.arena, "select " ++ (if (kind == .artists) "name" else "title") ++ " from " ++ @tagName(kind) ++ " where id = $1", .{id});
            const outcome = if (kind == .artists) try curation.editArtist(conn, req.arena, id, changes) else try curation.editTitle(conn, req.arena, kind, id, changes);
            const now = try answer(res, kind, outcome) orelse return;
            const detail = if (changes.name) |name|
                try std.fmt.allocPrint(req.arena, "{s} is now {s}", .{ if (before) |old| old.name else "it", name })
            else
                try std.mem.join(req.arena, ", ", fields.items);
            try admins.record(conn, admin, one(kind) ++ ".edit", try text(req.arena, now), detail);
        }
    }.handle;
}

fn merge(comptime kind: Kind) Handler {
    return struct {
        fn handle(context: *RequestContext, req: *httpz.Request, res: *httpz.Response) anyerror!void {
            const admin = try admins.require(context, req, res, .owner) orelse return;
            const body = api.parseBody(struct { into: i64 }, req) catch return api.fail(res, .invalid_request, "expected into, an id");
            const conn = try context.app.pool.acquire();
            defer context.app.pool.release(conn);
            const id = idOf(req);
            const outcome = if (kind == .artists) try curation.mergeArtist(conn, req.arena, id, body.into) else try curation.mergeTitle(conn, req.arena, kind, id, body.into);
            const now = try answer(res, kind, outcome) orelse return;
            try admins.record(conn, admin, one(kind) ++ ".merge", try text(req.arena, id), try text(req.arena, now));
        }
    }.handle;
}

fn split(context: *RequestContext, req: *httpz.Request, res: *httpz.Response) !void {
    const admin = try admins.require(context, req, res, .owner) orelse return;
    const conn = try context.app.pool.acquire();
    defer context.app.pool.release(conn);
    const id = idOf(req);
    if (!try redirects.split(conn, req.arena, id)) return api.fail(res, .not_found, "this is not another name of an artist");
    try admins.record(conn, admin, "artist.split", try text(req.arena, id), null);
    res.status = 204;
}

fn lookUp(comptime kind: Kind) Handler {
    return struct {
        fn handle(context: *RequestContext, req: *httpz.Request, res: *httpz.Response) anyerror!void {
            const admin = try admins.require(context, req, res, .owner) orelse return;
            const conn = try context.app.pool.acquire();
            defer context.app.pool.release(conn);
            const id = idOf(req);
            if (!try curation.lookUp(conn, kind, id)) return api.fail(res, .not_found, "no such " ++ one(kind));
            try admins.record(conn, admin, one(kind) ++ ".lookup", try text(req.arena, id), null);
            res.status = 204;
        }
    }.handle;
}

/// The body is the image itself.
fn setPicture(comptime kind: Kind) Handler {
    return struct {
        fn handle(context: *RequestContext, req: *httpz.Request, res: *httpz.Response) anyerror!void {
            const admin = try admins.require(context, req, res, .owner) orelse return;
            const image = req.body() orelse "";
            if (image.len > 1024 * 1024) return api.fail(res, .invalid_request, "a picture is at most 1 MB");
            if (art.imageType(image) == null) return api.fail(res, .invalid_request, "send a JPEG, PNG or WebP image");
            const conn = try context.app.pool.acquire();
            defer context.app.pool.release(conn);
            const id = if (kind == .artists) try catalog.followArtist(conn, idOf(req)) else idOf(req);
            // shortcut: always in the database, as admins set few; move to the bucket like covers.zig when they grow to gigabytes.
            if (try conn.exec("insert into item_pictures (kind, item_id, image) select '" ++ @tagName(kind) ++ "', id, $2 from " ++ @tagName(kind) ++ " where id = $1" ++
                " on conflict (kind, item_id) do update set image = excluded.image", .{ id, image }) != 1) return api.fail(res, .not_found, "no such " ++ one(kind));
            try admins.record(conn, admin, one(kind) ++ ".picture", try text(req.arena, id), "set");
            res.status = 204;
        }
    }.handle;
}

fn removePicture(comptime kind: Kind) Handler {
    return struct {
        fn handle(context: *RequestContext, req: *httpz.Request, res: *httpz.Response) anyerror!void {
            const admin = try admins.require(context, req, res, .owner) orelse return;
            const conn = try context.app.pool.acquire();
            defer context.app.pool.release(conn);
            const id = if (kind == .artists) try catalog.followArtist(conn, idOf(req)) else idOf(req);
            if (try conn.exec("delete from item_pictures where kind = '" ++ @tagName(kind) ++ "' and item_id = $1", .{id}) == 1)
                try admins.record(conn, admin, one(kind) ++ ".picture", try text(req.arena, id), "removed");
            res.status = 204;
        }
    }.handle;
}
