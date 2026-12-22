//! What is known about one artist, album or track.
const std = @import("std");
const httpz = @import("httpz");
const pg = @import("pg");
const api = @import("common.zig");
const db = @import("../db/db.zig");
const RequestContext = @import("../app.zig").RequestContext;

pub fn routes(router: anytype) void {
    router.get("/v1/artists/:id", artist, .{});
    router.get("/v1/albums/:id", album, .{});
    router.get("/v1/tracks/:id", track, .{});
}

const Genre = struct { id: i64, name: []const u8, votes: i64 };

fn pathId(req: *httpz.Request) ?i64 {
    return std.fmt.parseInt(i64, req.param("id").?, 10) catch null;
}

/// Totals over everyone, private users included: they name nobody.
const totals = "count(*), count(distinct s.user_id)";

fn artist(context: *RequestContext, req: *httpz.Request, res: *httpz.Response) !void {
    const id = pathId(req) orelse return api.fail(res, .not_found, "no such artist");
    const conn = try context.app.pool.acquire();
    defer context.app.pool.release(conn);
    const Info = struct { id: i64, name: []const u8, mbid: ?[]const u8, country: ?[]const u8 };
    const info = try db.one(Info, conn, req.arena, "select id, name, mbid::text, country::text from artists where id = $1", .{id}) orelse
        return api.fail(res, .not_found, "no such artist");
    const genres = try db.all(Genre, conn, req.arena, "select g.id, g.name, ag.votes::bigint from artist_genres ag join genres g on g.id = ag.genre_id where ag.artist_id = $1 order by ag.votes desc, g.name", .{id});
    const counts = try listened(conn, req, "select " ++ totals ++ " from scrobbles s join tracks t on t.id = s.track_id where t.artist_id = $1", id);
    try res.json(.{ .id = info.id, .name = info.name, .mbid = info.mbid, .country = info.country, .genres = genres, .plays = counts.plays, .listeners = counts.listeners }, .{});
}

const Named = struct { id: i64, name: []const u8 };

fn album(context: *RequestContext, req: *httpz.Request, res: *httpz.Response) !void {
    const id = pathId(req) orelse return api.fail(res, .not_found, "no such album");
    const conn = try context.app.pool.acquire();
    defer context.app.pool.release(conn);
    const Info = struct { id: i64, title: []const u8, artist_id: i64, artist: []const u8, mbid: ?[]const u8, release_year: ?i16 };
    const info = try db.one(Info, conn, req.arena, "select al.id, al.title, a.id, a.name, al.mbid::text, al.release_year from albums al join artists a on a.id = al.artist_id where al.id = $1", .{id}) orelse
        return api.fail(res, .not_found, "no such album");
    // Albums have no genres of their own: these are the votes of the tracks played from it.
    const genres = try db.all(Genre, conn, req.arena,
        \\select g.id, g.name, sum(tg.votes)::bigint from track_genres tg join genres g on g.id = tg.genre_id
        \\where tg.track_id in (select track_id from scrobbles where album_id = $1)
        \\group by g.id order by 3 desc, g.name limit 10
    , .{id});
    const counts = try listened(conn, req, "select " ++ totals ++ " from scrobbles s where s.album_id = $1", id);
    try res.json(.{
        .id = info.id,
        .title = info.title,
        .artist = Named{ .id = info.artist_id, .name = info.artist },
        .mbid = info.mbid,
        .release_year = info.release_year,
        .genres = genres,
        .plays = counts.plays,
        .listeners = counts.listeners,
    }, .{});
}

fn track(context: *RequestContext, req: *httpz.Request, res: *httpz.Response) !void {
    const id = pathId(req) orelse return api.fail(res, .not_found, "no such track");
    const conn = try context.app.pool.acquire();
    defer context.app.pool.release(conn);
    const Info = struct { id: i64, title: []const u8, artist_id: i64, artist: []const u8, mbid: ?[]const u8, duration_ms: ?i32, release_year: ?i16 };
    const info = try db.one(Info, conn, req.arena, "select t.id, t.title, a.id, a.name, t.mbid::text, t.duration_ms, t.release_year from tracks t join artists a on a.id = t.artist_id where t.id = $1", .{id}) orelse
        return api.fail(res, .not_found, "no such track");
    const genres = try db.all(Genre, conn, req.arena, "select g.id, g.name, tg.votes::bigint from track_genres tg join genres g on g.id = tg.genre_id where tg.track_id = $1 order by tg.votes desc, g.name", .{id});
    const counts = try listened(conn, req, "select " ++ totals ++ " from scrobbles s where s.track_id = $1", id);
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
    }, .{});
}

const Listened = struct { plays: i64, listeners: i64 };

fn listened(conn: *pg.Conn, req: *httpz.Request, sql: []const u8, id: i64) !Listened {
    return (try db.one(Listened, conn, req.arena, sql, .{id})).?;
}
