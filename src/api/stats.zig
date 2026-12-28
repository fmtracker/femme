//! Public profiles and statistics.
const std = @import("std");
const httpz = @import("httpz");
const pg = @import("pg");
const api = @import("common.zig");
const db = @import("../db/db.zig");
const live = @import("../live.zig");
const profiles = @import("../profiles.zig");
const stats = @import("../stats.zig");
const users = @import("users.zig");
const RequestContext = @import("../app.zig").RequestContext;

pub fn routes(router: anytype) void {
    router.get("/v1/users/:username", profile, .{});
    router.get("/v1/users/:username/now-playing", stream, .{});
    router.get("/v1/users/:username/stats/summary", summary, .{});
    router.get("/v1/users/:username/stats/activity", activity, .{});
    router.get("/v1/users/:username/top/:kind", top, .{});
}

/// The `from`, `to` and `tz` parameters; answers 400 itself and returns null when they are wrong.
fn range(req: *httpz.Request, res: *httpz.Response, conn: *pg.Conn) !?stats.Range {
    const query = try req.query();
    var out: stats.Range = .{};
    out.from = api.timeParam(query.get("from")) catch {
        try api.fail(res, .invalid_request, "from is a Unix time in seconds");
        return null;
    };
    out.to = api.timeParam(query.get("to")) catch {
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

fn profile(context: *RequestContext, req: *httpz.Request, res: *httpz.Response) !void {
    const user = try users.loadVisibleUser(context, req, res) orelse return;
    const conn = try context.app.pool.acquire();
    defer context.app.pool.release(conn);
    const totals = try stats.totals(conn, req.arena, user.id, .{});
    const current = try live.current(conn, req.arena, &.{user.id});
    const last = try live.last(conn, req.arena, &.{user.id});
    const Look = struct { display_name: ?[]const u8, avatar: ?[]const u8, banner: ?[]const u8, about: ?[]const u8, accent_color: ?[]const u8, country: ?[]const u8, widget_color: []const u8, widget_visualizer: []const u8, widget_background: []const u8, widget_cover: bool, widget_client: bool };
    const look = try db.one(Look, conn, req.arena, "select display_name, " ++ profiles.address(.avatar, "users.id") ++ ", " ++
        profiles.address(.banner, "users.id") ++ ", about, case accent when 'banner' then " ++ profiles.banner_color ++ " else accent end, country, " ++ profiles.widget_columns ++ " from users where id = $1", .{user.id}) orelse return api.fail(res, .not_found, "no such user");
    const Shown = struct { service: []const u8, name: []const u8, url: ?[]const u8 };
    const shown = try db.all(Shown, conn, req.arena, "select service, account_name, account_url from connections where user_id = $1 and shown order by id", .{user.id});
    const viewer = users.viewer(try context.identify(req, "Bearer"));
    const Circle = struct { followers: i64, following: i64, follows: bool, followed_by: bool };
    const circle = (try db.one(Circle, conn, req.arena, "select (select count(*) from follows f join users u on u.id = f.follower_id and not u.is_private where f.followed_id = $1)," ++
        " (select count(*) from follows f join users u on u.id = f.followed_id and not u.is_private where f.follower_id = $1)," ++
        " exists(select 1 from follows where follower_id = $2::bigint and followed_id = $1), exists(select 1 from follows where follower_id = $1 and followed_id = $2::bigint)", .{ user.id, viewer })).?;
    const You = struct { follows: bool, followed_by: bool };
    try res.json(.{
        .username = user.username,
        .display_name = look.display_name,
        .avatar = look.avatar,
        .banner = look.banner,
        .about = look.about,
        .accent_color = look.accent_color,
        .country = look.country,
        .widget = .{ .color = look.widget_color, .visualizer = look.widget_visualizer, .background = look.widget_background, .cover = look.widget_cover, .client = look.widget_client },
        .connections = shown,
        .created_at = user.created_at,
        .plays = totals.plays,
        .listening_ms = totals.listening_ms,
        .unknown_duration_plays = totals.unknown_duration_plays,
        .followers = circle.followers,
        .following = circle.following,
        .you = if (viewer != null and viewer != user.id) You{ .follows = circle.follows, .followed_by = circle.followed_by } else null,
        .now_playing = if (current.len > 0) current[0].seenBy(viewer == user.id) else null,
        .last_played = if (last.len > 0) last[0].seenBy(viewer == user.id) else null,
    }, .{});
}

/// The first event says what is playing, and each later one what changed.
fn stream(context: *RequestContext, req: *httpz.Request, res: *httpz.Response) !void {
    const user = try users.loadVisibleUser(context, req, res) orelse return;
    const caller = try context.identify(req, "Bearer");
    const current = current: {
        const conn = try context.app.pool.acquire();
        defer context.app.pool.release(conn);
        break :current try live.current(conn, req.arena, &.{user.id});
    };
    // nginx would hold events back otherwise.
    res.header("X-Accel-Buffering", "no");
    const viewer: live.Live.Viewer = .{
        .user_id = user.id,
        .owner_token = if (users.isOwner(user, caller)) caller.?.token_id else null,
        .address = try context.clientIp(req),
    };
    if (try context.app.live.join(context.app, res, viewer, if (current.len > 0) current[0].seenBy(viewer.owner_token != null) else null)) return;
    res.header("Retry-After", "60");
    try api.fail(res, .rate_limited, "too many open streams, try again later");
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
