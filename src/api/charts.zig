//! What everyone played in the last days.
const std = @import("std");
const httpz = @import("httpz");
const api = @import("common.zig");
const db = @import("../db/db.zig");
const Kind = @import("../catalog.zig").Kind;
const RequestContext = @import("../app.zig").RequestContext;
const public_plays = @import("../stats.zig").public_plays;

pub fn routes(router: anytype) void {
    router.get("/v1/charts/:kind", chart, .{});
}

const counts = "count(*), count(distinct s.user_id) from scrobbles s" ++ public_plays ++ "join tracks t on t.id = s.track_id";
const window = " where s.listened_at >= now() - make_interval(days => $1)";
/// Listeners come first, so that one heavy listener cannot own the chart.
const order = " order by 5 desc, 4 desc, ";

fn chart(context: *RequestContext, req: *httpz.Request, res: *httpz.Response) !void {
    const kind = std.meta.stringToEnum(Kind, req.param("kind").?) orelse return api.fail(res, .not_found, "no such chart");
    const query = try req.query();
    const days = api.intParam(i32, query.get("days"), 7, 1, 30) catch return api.fail(res, .invalid_request, "days is 1 to 30");
    const limit = api.intParam(u32, query.get("limit"), 50, 1, 100) catch return api.fail(res, .invalid_request, "limit is 1 to 100");
    const offset = api.intParam(u32, query.get("offset"), 0, 0, 1_000_000_000) catch return api.fail(res, .invalid_request, "offset is 0 or more");
    const sql: []const u8 = switch (kind) {
        .artists => "select a.id, a.name, null::text, " ++ counts ++ " join artists a on a.id = t.artist_id" ++ window ++
            " group by a.id" ++ order ++ "a.name_key, a.id limit $2 offset $3",
        .albums => "select al.id, al.title, a.name, " ++ counts ++ " join albums al on al.id = s.album_id join artists a on a.id = al.artist_id" ++ window ++
            " group by al.id, a.id" ++ order ++ "al.title_key, al.id limit $2 offset $3",
        .tracks => "select t.id, t.title, a.name, " ++ counts ++ " join artists a on a.id = t.artist_id" ++ window ++
            " group by t.id, a.id" ++ order ++ "t.title_key, t.id limit $2 offset $3",
    };
    const conn = try context.app.pool.acquire();
    defer context.app.pool.release(conn);
    const Item = struct { id: i64, name: []const u8, artist: ?[]const u8, plays: i64, listeners: i64 };
    const items = try db.all(Item, conn, req.arena, sql, .{ days, limit, offset });
    // Artists have no artist.
    try res.json(.{ .items = items }, .{ .emit_null_optional_fields = false });
}
