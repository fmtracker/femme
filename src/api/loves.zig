//! Loving artists, albums and tracks, and the lists of what a user loves.
const std = @import("std");
const httpz = @import("httpz");
const api = @import("common.zig");
const db = @import("../db/db.zig");
const loves = @import("../loves.zig");
const users = @import("users.zig");
const Cursor = @import("scrobbles.zig").Cursor;
const Kind = @import("../catalog.zig").Kind;
const RequestContext = @import("../app.zig").RequestContext;

pub fn routes(router: anytype) void {
    router.put("/v1/me/loves/:kind/:id", love, .{});
    router.delete("/v1/me/loves/:kind/:id", unlove, .{});
    router.get("/v1/users/:username/loves", list, .{});
}

fn love(context: *RequestContext, req: *httpz.Request, res: *httpz.Response) !void {
    try set(context, req, res, true);
}

fn unlove(context: *RequestContext, req: *httpz.Request, res: *httpz.Response) !void {
    try set(context, req, res, false);
}

fn set(context: *RequestContext, req: *httpz.Request, res: *httpz.Response, loved: bool) !void {
    const caller = try context.require(req, res, .scrobble) orelse return;
    const kind = std.meta.stringToEnum(Kind, req.param("kind").?) orelse return api.fail(res, .not_found, "only artists, albums and tracks can be loved");
    const id = std.fmt.parseInt(i64, req.param("id").?, 10) catch return api.fail(res, .not_found, "no such item");
    const conn = try context.app.pool.acquire();
    defer context.app.pool.release(conn);
    if (!try loves.set(conn, req.arena, caller.user_id, kind, id, loved, null)) return api.fail(res, .not_found, "no such item");
    res.status = 204;
}

fn list(context: *RequestContext, req: *httpz.Request, res: *httpz.Response) !void {
    const user = try users.loadVisibleUser(context, req, res) orelse return;
    const query = try req.query();
    const kind = std.meta.stringToEnum(Kind, query.get("kind") orelse "") orelse return api.fail(res, .invalid_request, "kind is artists, albums or tracks");
    const limit = api.intParam(u32, query.get("limit"), 50, 1, 200) catch return api.fail(res, .invalid_request, "limit is 1 to 200");
    const before: ?Cursor = if (query.get("before")) |text| Cursor.parse(text) catch return api.fail(res, .invalid_request, "invalid cursor") else null;

    const Row = struct { id: i64, name: []const u8, artist: ?[]const u8, micros: i64 };
    const page = " where l.user_id = $1 and ($2::timestamptz is null or (l.loved_at, l.item_id) < ($2::timestamptz, $3::bigint)) order by l.loved_at desc, l.item_id desc limit $4";
    const sql: []const u8 = switch (kind) {
        .artists => "select a.id, a.name, null::text, l.loved_at from loves l join artists a on l.kind = 'artists' and a.id = l.item_id" ++ page,
        inline .albums, .tracks => |known| "select x.id, x.title, a.name, l.loved_at from loves l join " ++ @tagName(known) ++
            " x on l.kind = '" ++ @tagName(known) ++ "' and x.id = l.item_id join artists a on a.id = x.artist_id" ++ page,
    };
    const conn = try context.app.pool.acquire();
    defer context.app.pool.release(conn);
    // One extra row tells whether another page exists.
    var rows = try db.all(Row, conn, req.arena, sql, .{ user.id, if (before) |c| c.listened_at else null, if (before) |c| c.id else null, limit + 1 });
    var next: ?[]const u8 = null;
    if (rows.len > limit) {
        rows = rows[0..limit];
        const last = rows[rows.len - 1];
        next = try std.fmt.allocPrint(req.arena, "{d}_{d}", .{ last.micros, last.id });
    }

    const Entry = struct { id: i64, name: []const u8, artist: ?[]const u8, loved_at: i64 };
    const entries = try req.arena.alloc(Entry, rows.len);
    for (rows, entries) |row, *entry| entry.* = .{ .id = row.id, .name = row.name, .artist = row.artist, .loved_at = @divFloor(row.micros, std.time.us_per_s) };
    try res.json(.{ .items = entries, .next = next }, .{});
}
