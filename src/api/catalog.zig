//! What is known about one artist, album or track, and finding them.
const std = @import("std");
const httpz = @import("httpz");
const pg = @import("pg");
const api = @import("common.zig");
const catalog = @import("../catalog.zig");
const db = @import("../db/db.zig");
const profiles = @import("../profiles.zig");
const scrobbles = @import("../scrobbles.zig");
const searching = @import("../search.zig");
const public_plays = @import("../stats.zig").public_plays;
const Kind = catalog.Kind;
const RequestContext = @import("../app.zig").RequestContext;

pub fn routes(router: anytype) void {
    router.get("/v1/artists/:id", artist, .{});
    router.get("/v1/albums/:id", album, .{});
    router.get("/v1/tracks/:id", track, .{});
    router.get("/v1/artists", artist, .{});
    router.get("/v1/albums", album, .{});
    router.get("/v1/tracks", track, .{});
    router.get("/v1/search", search, .{});
    router.get("/v1/artists/:id/top/:kind", artistTop, .{});
    router.get("/v1/albums/:id/tracks", albumTracks, .{});
    router.get("/v1/artists/:id/listeners", listeners(.artists), .{});
    router.get("/v1/albums/:id/listeners", listeners(.albums), .{});
    router.get("/v1/tracks/:id/listeners", listeners(.tracks), .{});
}

const Genre = struct { id: i64, name: []const u8, votes: i64 };

/// The item in the path, or else the one the query names by `mbid` or by name. Without one, this
/// has already answered and returns null.
fn itemId(conn: *pg.Conn, req: *httpz.Request, res: *httpz.Response, comptime kind: Kind) !?i64 {
    const missing = "no such " ++ switch (kind) {
        .artists => "artist",
        .albums => "album",
        .tracks => "track",
    };
    if (req.param("id")) |text| {
        if (std.fmt.parseInt(i64, text, 10)) |id| return if (kind == .artists) try catalog.followArtist(conn, id) else id else |_| {}
        try api.fail(res, .not_found, missing);
        return null;
    }
    const query = try req.query();
    const mbid = scrobbles.validMbid(query.get("mbid"));
    if (mbid) |text| if (try catalog.findByMbid(conn, kind, text)) |id| return id;
    const name = catalog.cleanText(query.get(if (kind == .artists) "name" else "artist") orelse "");
    const title: ?[]const u8 = if (kind == .artists) "" else catalog.cleanText(query.get("title") orelse "");
    if (name != null and title != null) {
        if (try catalog.findByName(conn, kind, name.?, title.?)) |id| return id;
    } else if (mbid == null) {
        try api.fail(res, .invalid_request, if (kind == .artists) "name or mbid is required" else "artist and title, or mbid, are required");
        return null;
    }
    try api.fail(res, .not_found, missing);
    return null;
}

/// The caller's own history with an item.
const You = struct { plays: i64, first_at: ?i64, last_at: ?i64, loved: bool };

/// Null unless the caller's token may read their listening.
fn personal(context: *RequestContext, conn: *pg.Conn, req: *httpz.Request, comptime kind: Kind, id: i64) !?You {
    const caller = try context.identify(req, "Bearer") orelse return null;
    if (!caller.allows(.read)) return null;
    return db.one(You, conn, req.arena, "select count(*), floor(extract(epoch from min(s.listened_at)))::bigint, floor(extract(epoch from max(s.listened_at)))::bigint," ++
        " exists(select 1 from loves where user_id = $1 and kind = '" ++ @tagName(kind) ++ "' and item_id = $2) from scrobbles s " ++ switch (kind) {
        .artists => "join tracks t on t.id = s.track_id where t.artist_id = $2",
        .albums => "where s.album_id = $2",
        .tracks => "where s.track_id = $2",
    } ++ " and s.user_id = $1", .{ caller.user_id, id });
}

/// Totals over every public user.
const totals = "count(*), count(distinct s.user_id)";

fn artist(context: *RequestContext, req: *httpz.Request, res: *httpz.Response) !void {
    const conn = try context.app.pool.acquire();
    defer context.app.pool.release(conn);
    const id = try itemId(conn, req, res, .artists) orelse return;
    const Info = struct { id: i64, name: []const u8, mbid: ?[]const u8, country: ?[]const u8 };
    const info = try db.one(Info, conn, req.arena, "select id, name, mbid::text, country::text from artists where id = $1", .{id}) orelse
        return api.fail(res, .not_found, "no such artist");
    const genres = try db.all(Genre, conn, req.arena, "select g.id, g.name, ag.votes::bigint from artist_genres ag join genres g on g.id = ag.genre_id where ag.artist_id = $1 order by ag.votes desc, g.name", .{id});
    const counts = try listened(conn, req, "select " ++ totals ++ " from scrobbles s" ++ public_plays ++ "join tracks t on t.id = s.track_id where t.artist_id = $1", id);
    try res.json(.{
        .id = info.id,
        .name = info.name,
        .mbid = info.mbid,
        .country = info.country,
        .genres = genres,
        .plays = counts.plays,
        .listeners = counts.listeners,
        .you = try personal(context, conn, req, .artists, id),
    }, .{});
}

const Named = struct { id: i64, name: []const u8 };

fn album(context: *RequestContext, req: *httpz.Request, res: *httpz.Response) !void {
    const conn = try context.app.pool.acquire();
    defer context.app.pool.release(conn);
    const id = try itemId(conn, req, res, .albums) orelse return;
    const Info = struct { id: i64, title: []const u8, artist_id: i64, artist: []const u8, mbid: ?[]const u8, release_year: ?i16 };
    const info = try db.one(Info, conn, req.arena, "select al.id, al.title, a.id, a.name, al.mbid::text, al.release_year from albums al join artists a on a.id = al.artist_id where al.id = $1", .{id}) orelse
        return api.fail(res, .not_found, "no such album");
    // Albums have no genres of their own: these are the votes of the tracks played from it.
    const genres = try db.all(Genre, conn, req.arena,
        \\select g.id, g.name, sum(tg.votes)::bigint from track_genres tg join genres g on g.id = tg.genre_id
        \\where tg.track_id in (select track_id from scrobbles where album_id = $1)
        \\group by g.id order by 3 desc, g.name limit 10
    , .{id});
    const counts = try listened(conn, req, "select " ++ totals ++ " from scrobbles s" ++ public_plays ++ "where s.album_id = $1", id);
    try res.json(.{
        .id = info.id,
        .title = info.title,
        .artist = Named{ .id = info.artist_id, .name = info.artist },
        .mbid = info.mbid,
        .release_year = info.release_year,
        .genres = genres,
        .plays = counts.plays,
        .listeners = counts.listeners,
        .you = try personal(context, conn, req, .albums, id),
    }, .{});
}

fn track(context: *RequestContext, req: *httpz.Request, res: *httpz.Response) !void {
    const conn = try context.app.pool.acquire();
    defer context.app.pool.release(conn);
    const id = try itemId(conn, req, res, .tracks) orelse return;
    const Info = struct { id: i64, title: []const u8, artist_id: i64, artist: []const u8, mbid: ?[]const u8, duration_ms: ?i32, release_year: ?i16 };
    const info = try db.one(Info, conn, req.arena, "select t.id, t.title, a.id, a.name, t.mbid::text, t.duration_ms, t.release_year from tracks t join artists a on a.id = t.artist_id where t.id = $1", .{id}) orelse
        return api.fail(res, .not_found, "no such track");
    const genres = try db.all(Genre, conn, req.arena, "select g.id, g.name, tg.votes::bigint from track_genres tg join genres g on g.id = tg.genre_id where tg.track_id = $1 order by tg.votes desc, g.name", .{id});
    const counts = try listened(conn, req, "select " ++ totals ++ " from scrobbles s" ++ public_plays ++ "where s.track_id = $1", id);
    try res.json(.{
        .id = info.id,
        .title = info.title,
        .artist = Named{ .id = info.artist_id, .name = info.artist },
        .mbid = info.mbid,
        .duration_ms = info.duration_ms,
        .release_year = info.release_year,
        .genres = genres,
        .plays = counts.plays,
        .listeners = counts.listeners,
        .you = try personal(context, conn, req, .tracks, id),
    }, .{});
}

fn search(context: *RequestContext, req: *httpz.Request, res: *httpz.Response) !void {
    const query = try req.query();
    const text = catalog.cleanText(query.get("q") orelse "") orelse return api.fail(res, .invalid_request, "q is 1 to 800 bytes of text");
    const by: ?[]const u8 = if (query.get("artist")) |name| catalog.cleanText(name) orelse return api.fail(res, .invalid_request, "artist is 1 to 800 bytes of text") else null;
    const only: ?Kind = if (query.get("kind")) |name| std.meta.stringToEnum(Kind, name) orelse return api.fail(res, .invalid_request, "kind is artists, albums or tracks") else null;
    const limit = api.intParam(u32, query.get("limit"), 10, 1, 50) catch return api.fail(res, .invalid_request, "limit is 1 to 50");

    const Found = struct { id: i64, name: []const u8, artist: ?Named, mbid: ?[]const u8 };
    var out: struct { artists: ?[]const Found = null, albums: ?[]const Found = null, tracks: ?[]const Found = null } = .{};
    const conn = try context.app.pool.acquire();
    defer context.app.pool.release(conn);
    inline for (.{ Kind.artists, Kind.albums, Kind.tracks }) |kind| if (only == null or only.? == kind) {
        const hits = try searching.search(conn, req.arena, kind, text, by, limit, 0);
        const found = try req.arena.alloc(Found, hits.len);
        for (hits, found) |hit, *entry| entry.* = .{
            .id = hit.id,
            .name = hit.name,
            .artist = if (kind == .artists) null else .{ .id = hit.artist_id, .name = hit.artist },
            .mbid = hit.mbid,
        };
        @field(out, @tagName(kind)) = found;
    };
    try res.json(out, .{ .emit_null_optional_fields = false });
}

/// The item in the path when it is there. Otherwise this has already answered 404 and returns null.
fn existing(conn: *pg.Conn, req: *httpz.Request, res: *httpz.Response, comptime kind: Kind) !?i64 {
    const id = try itemId(conn, req, res, kind) orelse return null;
    const Found = struct { id: i64 };
    if (try db.one(Found, conn, req.arena, "select id from " ++ @tagName(kind) ++ " where id = $1", .{id}) != null) return id;
    try api.fail(res, .not_found, switch (kind) {
        .artists => "no such artist",
        .albums => "no such album",
        .tracks => "no such track",
    });
    return null;
}

fn artistTop(context: *RequestContext, req: *httpz.Request, res: *httpz.Response) !void {
    const Of = enum { tracks, albums };
    const kind = std.meta.stringToEnum(Of, req.param("kind").?) orelse return api.fail(res, .not_found, "no such top list");
    const query = try req.query();
    const limit = api.intParam(u32, query.get("limit"), 50, 1, 200) catch return api.fail(res, .invalid_request, "limit is 1 to 200");
    const offset = api.intParam(u32, query.get("offset"), 0, 0, 1_000_000_000) catch return api.fail(res, .invalid_request, "offset is 0 or more");
    const conn = try context.app.pool.acquire();
    defer context.app.pool.release(conn);
    const id = try existing(conn, req, res, .artists) orelse return;
    const Item = struct { id: i64, name: []const u8, plays: i64, listeners: i64 };
    const sql: []const u8 = switch (kind) {
        .tracks => "select t.id, t.title, " ++ totals ++ " from tracks t join scrobbles s on s.track_id = t.id" ++ public_plays ++
            "where t.artist_id = $1 group by t.id order by 3 desc, t.title_key, t.id limit $2 offset $3",
        .albums => "select al.id, al.title, " ++ totals ++ " from albums al join scrobbles s on s.album_id = al.id" ++ public_plays ++
            "where al.artist_id = $1 group by al.id order by 3 desc, al.title_key, al.id limit $2 offset $3",
    };
    try res.json(.{ .items = try db.all(Item, conn, req.arena, sql, .{ id, limit, offset }) }, .{});
}

/// The tracks played from an album, most played first.
fn albumTracks(context: *RequestContext, req: *httpz.Request, res: *httpz.Response) !void {
    const conn = try context.app.pool.acquire();
    defer context.app.pool.release(conn);
    const id = try existing(conn, req, res, .albums) orelse return;
    const Row = struct { id: i64, title: []const u8, artist_id: i64, artist: []const u8, duration_ms: ?i32, plays: i64, listeners: i64 };
    const rows = try db.all(Row, conn, req.arena, "select t.id, t.title, a.id, a.name, t.duration_ms, " ++ totals ++
        " from scrobbles s" ++ public_plays ++ "join tracks t on t.id = s.track_id join artists a on a.id = t.artist_id" ++
        " where s.album_id = $1 group by t.id, a.id order by 6 desc, t.title_key, t.id limit 200", .{id});
    const Item = struct { id: i64, title: []const u8, artist: Named, duration_ms: ?i32, plays: i64, listeners: i64 };
    const items = try req.arena.alloc(Item, rows.len);
    for (rows, items) |row, *item| item.* = .{
        .id = row.id,
        .title = row.title,
        .artist = .{ .id = row.artist_id, .name = row.artist },
        .duration_ms = row.duration_ms,
        .plays = row.plays,
        .listeners = row.listeners,
    };
    try res.json(.{ .items = items }, .{});
}

/// Who played an item most. Private users are never named.
fn listeners(comptime kind: Kind) fn (*RequestContext, *httpz.Request, *httpz.Response) anyerror!void {
    return struct {
        fn handle(context: *RequestContext, req: *httpz.Request, res: *httpz.Response) anyerror!void {
            const query = try req.query();
            const limit = api.intParam(u32, query.get("limit"), 10, 1, 50) catch return api.fail(res, .invalid_request, "limit is 1 to 50");
            const conn = try context.app.pool.acquire();
            defer context.app.pool.release(conn);
            const id = try existing(conn, req, res, kind) orelse return;
            const Item = struct { username: []const u8, display_name: ?[]const u8, avatar: ?[]const u8, plays: i64 };
            const items = try db.all(Item, conn, req.arena, "select " ++ profiles.person("u") ++ ", count(*) from scrobbles s" ++ public_plays ++ switch (kind) {
                .artists => "join tracks t on t.id = s.track_id where t.artist_id = $1",
                .albums => "where s.album_id = $1",
                .tracks => "where s.track_id = $1",
            } ++ " group by u.id order by 4 desc, u.username_key limit $2", .{ id, limit });
            try res.json(.{ .items = items }, .{});
        }
    }.handle;
}

const Listened = struct { plays: i64, listeners: i64 };

fn listened(conn: *pg.Conn, req: *httpz.Request, sql: []const u8, id: i64) !Listened {
    return (try db.one(Listened, conn, req.arena, sql, .{id})).?;
}
