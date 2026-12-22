//! Public profiles and statistics.
const std = @import("std");
const httpz = @import("httpz");
const pg = @import("pg");
const api = @import("common.zig");
const db = @import("../db/db.zig");
const stats = @import("../stats.zig");
const users = @import("users.zig");
const RequestContext = @import("../app.zig").RequestContext;

pub fn routes(router: anytype) void {
    router.get("/v1/users/:username", profile, .{});
    router.get("/v1/users/:username/stats/summary", summary, .{});
    router.get("/v1/users/:username/stats/activity", activity, .{});
    router.get("/v1/users/:username/top/:kind", top, .{});
}

fn timestamp(text: ?[]const u8) error{InvalidRequest}!?i64 {
    // Well inside what a timestamp column can hold.
    const max = api.max_unix_seconds;
    if (text == null) return null;
    return try api.intParam(i64, text, 0, -max, max);
}

/// The `from`, `to` and `tz` parameters; answers 400 itself and returns null when they are wrong.
fn range(req: *httpz.Request, res: *httpz.Response, conn: *pg.Conn) !?stats.Range {
    const query = try req.query();
    var out: stats.Range = .{};
    out.from = timestamp(query.get("from")) catch {
        try api.fail(res, .invalid_request, "from is a Unix time in seconds");
        return null;
    };
    out.to = timestamp(query.get("to")) catch {
        try api.fail(res, .invalid_request, "to is a Unix time in seconds");
        return null;
    };
    const tz = query.get("tz") orelse return out;
    // The view reads the time zone files, so skip it for the default.
    if (std.mem.eql(u8, tz, "UTC")) return out;
    const Found = struct { found: bool };
    const known = std.unicode.utf8ValidateSlice(tz) and std.mem.findScalar(u8, tz, 0) == null and
        (try db.one(Found, conn, req.arena, "select exists(select 1 from pg_timezone_names where name = $1)", .{tz})).?.found;
    if (!known) {
        try api.fail(res, .invalid_request, "tz is an IANA time zone name");
        return null;
    }
    out.tz = tz;
    return out;
}

const Playing = struct {
    artist_id: i64,
    artist: []const u8,
    track_id: i64,
    title: []const u8,
    album_id: ?i64,
    album: ?[]const u8,
    client: ?[]const u8,
    started_at: i64,
};

fn profile(context: *RequestContext, req: *httpz.Request, res: *httpz.Response) !void {
    const user = try users.loadVisibleUser(context, req, res) orelse return;
    const conn = try context.app.pool.acquire();
    defer context.app.pool.release(conn);
    const totals = try stats.totals(conn, req.arena, user.id, .{});
    const playing = try db.one(Playing, conn, req.arena,
        \\select a.id, a.name, t.id, t.title, al.id, al.title, n.client, floor(extract(epoch from n.started_at))::bigint
        \\from now_playing n
        \\join tracks t on t.id = n.track_id
        \\join artists a on a.id = t.artist_id
        \\left join albums al on al.id = n.album_id
        \\where n.user_id = $1 and n.expires_at > now()
    , .{user.id});
    const NowPlaying = struct {
        artist: struct { id: i64, name: []const u8 },
        track: struct { id: i64, title: []const u8 },
        album: ?struct { id: i64, title: []const u8 },
        client: ?[]const u8,
        started_at: i64,
    };
    const now_playing: ?NowPlaying = if (playing) |row| .{
        .artist = .{ .id = row.artist_id, .name = row.artist },
        .track = .{ .id = row.track_id, .title = row.title },
        .album = if (row.album_id) |id| .{ .id = id, .title = row.album.? } else null,
        .client = row.client,
        .started_at = row.started_at,
    } else null;
    try res.json(.{
        .username = user.username,
        .created_at = user.created_at,
        .plays = totals.plays,
        .listening_ms = totals.listening_ms,
        .unknown_duration_plays = totals.unknown_duration_plays,
        .now_playing = now_playing,
    }, .{});
}

fn summary(context: *RequestContext, req: *httpz.Request, res: *httpz.Response) !void {
    const user = try users.loadVisibleUser(context, req, res) orelse return;
    const conn = try context.app.pool.acquire();
    defer context.app.pool.release(conn);
    const span = try range(req, res, conn) orelse return;
    try res.json(try stats.summary(conn, req.arena, user.id, span), .{});
}

fn top(context: *RequestContext, req: *httpz.Request, res: *httpz.Response) !void {
    const user = try users.loadVisibleUser(context, req, res) orelse return;
    const kind = std.meta.stringToEnum(stats.Kind, req.param("kind").?) orelse return api.fail(res, .not_found, "no such top list");
    const query = try req.query();
    const limit = api.intParam(u32, query.get("limit"), 50, 1, 200) catch return api.fail(res, .invalid_request, "limit is 1 to 200");
    const offset = api.intParam(u32, query.get("offset"), 0, 0, 1_000_000_000) catch return api.fail(res, .invalid_request, "offset is 0 or more");
    const conn = try context.app.pool.acquire();
    defer context.app.pool.release(conn);
    const span = try range(req, res, conn) orelse return;
    const items = try stats.top(conn, req.arena, user.id, span, kind, limit, offset);
    // Only albums and tracks have an artist.
    try res.json(.{ .items = items }, .{ .emit_null_optional_fields = false });
}

fn activity(context: *RequestContext, req: *httpz.Request, res: *httpz.Response) !void {
    const user = try users.loadVisibleUser(context, req, res) orelse return;
    const kind = std.meta.stringToEnum(stats.BucketKind, (try req.query()).get("bucket") orelse "") orelse
        return api.fail(res, .invalid_request, "bucket is day, week, month, hour_of_day or weekday");
    const conn = try context.app.pool.acquire();
    defer context.app.pool.release(conn);
    const span = try range(req, res, conn) orelse return;
    const buckets = try stats.activity(conn, req.arena, user.id, span, kind);
    if (!kind.isNumber()) return res.json(buckets, .{});

    const Numbered = struct { bucket: u8, plays: i64, listening_ms: i64, unknown_duration_plays: i64 };
    const numbered = try req.arena.alloc(Numbered, buckets.len);
    for (buckets, numbered) |bucket, *out| out.* = .{
        .bucket = try std.fmt.parseInt(u8, bucket.bucket, 10),
        .plays = bucket.plays,
        .listening_ms = bucket.listening_ms,
        .unknown_duration_plays = bucket.unknown_duration_plays,
    };
    try res.json(numbered, .{});
}
