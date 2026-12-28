//! Names the caller wants replaced in everything they play.
const std = @import("std");
const httpz = @import("httpz");
const api = @import("common.zig");
const corrections = @import("../corrections.zig");
const db = @import("../db/db.zig");
const Kind = @import("../catalog.zig").Kind;
const RequestContext = @import("../app.zig").RequestContext;

pub fn routes(router: anytype) void {
    router.post("/v1/me/corrections", add, .{});
    router.get("/v1/me/corrections", list, .{});
    router.delete("/v1/me/corrections/:id", remove, .{});
}

fn add(context: *RequestContext, req: *httpz.Request, res: *httpz.Response) !void {
    const caller = try context.require(req, res, .session) orelse return;
    const body = api.parseBody(struct { kind: Kind, from: corrections.Name, to: corrections.Name }, req) catch
        return api.fail(res, .invalid_request, "expected kind (artists, albums or tracks), from and to");
    const from = body.from.clean(body.kind);
    const to = body.to.clean(body.kind);
    if (from == null or to == null) return api.fail(res, .invalid_request, "names are 1 to 800 bytes of text; an album or track has an artist and a title, an artist has no title");
    switch (try corrections.add(context.app, req.arena, caller.user_id, body.kind, from.?, to.?)) {
        .same_name => return api.fail(res, .invalid_request, "that is the same name already; case and spaces make no difference"),
        .full => return api.fail(res, .invalid_request, try std.fmt.allocPrint(res.arena, "at most {d} corrections", .{context.app.values().corrections_per_user})),
        .added => |id| {
            const conn = try context.app.pool.acquire();
            defer context.app.pool.release(conn);
            // As stored: an artist corrected before is named by its right name.
            const rows = try db.all(Row, conn, req.arena, select ++ " and id = $2", .{ caller.user_id, id });
            if (rows.len == 0) return api.fail(res, .not_found, "the correction was removed meanwhile");
            res.status = 201;
            try res.json(rows[0].entry(), .{});
        },
    }
}

const Entry = struct { id: i64, kind: []const u8, from: corrections.Name, to: corrections.Name };
const Row = struct {
    id: i64,
    kind: []const u8,
    from_artist: []const u8,
    from_title: []const u8,
    to_artist: []const u8,
    to_title: []const u8,

    fn entry(row: Row) Entry {
        return .{
            .id = row.id,
            .kind = row.kind,
            .from = .{ .artist = row.from_artist, .title = row.from_title },
            .to = .{ .artist = row.to_artist, .title = row.to_title },
        };
    }
};
const select = "select id, kind, from_artist, from_title, to_artist, to_title from corrections where user_id = $1";

fn list(context: *RequestContext, req: *httpz.Request, res: *httpz.Response) !void {
    const caller = try context.require(req, res, .session) orelse return;
    const conn = try context.app.pool.acquire();
    defer context.app.pool.release(conn);
    const rows = try db.all(Row, conn, req.arena, select ++ " order by id", .{caller.user_id});
    const entries = try req.arena.alloc(Entry, rows.len);
    for (rows, entries) |row, *entry| entry.* = row.entry();
    try res.json(.{ .corrections = entries }, .{});
}

fn remove(context: *RequestContext, req: *httpz.Request, res: *httpz.Response) !void {
    const caller = try context.require(req, res, .session) orelse return;
    const id = std.fmt.parseInt(i64, req.param("id").?, 10) catch return api.fail(res, .not_found, "no such correction");
    const conn = try context.app.pool.acquire();
    defer context.app.pool.release(conn);
    if (!try corrections.remove(conn, caller.user_id, id)) return api.fail(res, .not_found, "no such correction");
    res.status = 204;
}
