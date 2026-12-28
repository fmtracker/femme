//! A user's avatar and banner, and shouts: short public messages on a profile.
const std = @import("std");
const httpz = @import("httpz");
const api = @import("common.zig");
const auth = @import("../auth.zig");
const db = @import("../db/db.zig");
const profiles = @import("../profiles.zig");
const users = @import("users.zig");
const RequestContext = @import("../app.zig").RequestContext;

pub fn routes(router: anytype) void {
    router.put("/v1/me/avatar", setPicture(.avatar), .{});
    router.delete("/v1/me/avatar", removePicture(.avatar), .{});
    router.put("/v1/me/banner", setPicture(.banner), .{});
    router.delete("/v1/me/banner", removePicture(.banner), .{});
    router.get("/v1/users/:username/shouts", listShouts, .{});
    router.post("/v1/users/:username/shouts", shout, .{});
    router.delete("/v1/shouts/:id", deleteShout, .{});
}

const Handler = fn (*RequestContext, *httpz.Request, *httpz.Response) anyerror!void;

/// The body is the image itself.
fn setPicture(comptime picture: profiles.Picture) Handler {
    return struct {
        fn handle(context: *RequestContext, req: *httpz.Request, res: *httpz.Response) anyerror!void {
            const caller = try context.require(req, res, .session) orelse return;
            const values = context.app.values();
            if (!values.pictures) return api.turnedOff(res, "new pictures");
            switch (try profiles.set(context.app, req.arena, caller.user_id, picture, req.body() orelse "")) {
                .stored => res.status = 204,
                .not_image => try api.fail(res, .invalid_request, "send a JPEG, PNG or WebP image"),
                .too_large => try api.failWith(res, .invalid_request, "a picture is at most {d} KB", .{values.picture_bytes / 1024}),
                .unavailable => try api.fail(res, .internal, "images cannot be stored right now, try again later"),
                .too_many => try api.failWith(res, .rate_limited, "at most {d} new pictures an hour, try again later", .{values.pictures_per_hour}),
            }
        }
    }.handle;
}

fn removePicture(comptime picture: profiles.Picture) Handler {
    return struct {
        fn handle(context: *RequestContext, req: *httpz.Request, res: *httpz.Response) anyerror!void {
            const caller = try context.require(req, res, .session) orelse return;
            _ = try context.app.pool.exec("delete from profile_images where user_id = $1 and kind = $2", .{ caller.user_id, @tagName(picture) });
            res.status = 204;
        }
    }.handle;
}

const Row = struct { id: i64, username: []const u8, display_name: ?[]const u8, avatar: ?[]const u8, body: []const u8, created_at: i64 };
const row_columns = "s.id, " ++ profiles.person("u") ++ ", s.body, extract(epoch from s.created_at)::bigint";

const Shout = struct {
    id: i64,
    author: struct { username: []const u8, display_name: ?[]const u8, avatar: ?[]const u8 },
    body: []const u8,
    created_at: i64,

    fn from(row: Row) Shout {
        return .{
            .id = row.id,
            .author = .{ .username = row.username, .display_name = row.display_name, .avatar = row.avatar },
            .body = row.body,
            .created_at = row.created_at,
        };
    }
};

/// Newest first. What a private user wrote shows only to that user, as nobody else may know there is one.
fn listShouts(context: *RequestContext, req: *httpz.Request, res: *httpz.Response) !void {
    const user = try users.loadVisibleUser(context, req, res) orelse return;
    const query = try req.query();
    const limit = api.intParam(u32, query.get("limit"), 20, 1, 100) catch return api.fail(res, .invalid_request, "limit is 1 to 100");
    const before = api.intParam(i64, query.get("before"), std.math.maxInt(i64), 1, std.math.maxInt(i64)) catch return api.fail(res, .invalid_request, "invalid cursor");
    const viewer = users.viewer(try context.identify(req, "Bearer"));
    const conn = try context.app.pool.acquire();
    defer context.app.pool.release(conn);
    // One extra row tells whether another page exists.
    var rows = try db.all(Row, conn, req.arena, "select " ++ row_columns ++ " from shouts s join users u on u.id = s.author_id" ++
        " where s.profile_id = $1 and (not u.is_private or u.id = $2::bigint) and s.id < $3 order by s.id desc limit $4", .{ user.id, viewer, before, limit + 1 });
    var next: ?i64 = null;
    if (rows.len > limit) {
        rows = rows[0..limit];
        next = rows[rows.len - 1].id;
    }
    const items = try req.arena.alloc(Shout, rows.len);
    for (rows, items) |row, *item| item.* = .from(row);
    try res.json(.{ .items = items, .next = next }, .{});
}

fn shout(context: *RequestContext, req: *httpz.Request, res: *httpz.Response) !void {
    const caller = try context.require(req, res, .session) orelse return;
    const values = context.app.values();
    if (!values.shouts) return api.turnedOff(res, "new shouts");
    const user = try users.loadVisibleUser(context, req, res) orelse return;
    const sent = api.parseBody(struct { body: []const u8 }, req) catch return api.fail(res, .invalid_request, "expected body");
    const body = try profiles.cleanBlock(req.arena, sent.body, values.shout_length) orelse "";
    if (body.len == 0) return api.failWith(res, .invalid_request, "a shout is 1 to {d} characters", .{values.shout_length});
    const conn = try context.app.pool.acquire();
    defer context.app.pool.release(conn);
    if (try auth.hit(conn, try std.fmt.allocPrint(req.arena, "shout:{d}", .{caller.user_id}), 60 * 60) > values.shouts_per_hour)
        return api.failWith(res, .rate_limited, "at most {d} shouts an hour, try again later", .{values.shouts_per_hour});
    const row = try db.one(Row, conn, req.arena, "with s as (insert into shouts (profile_id, author_id, body)" ++
        " select $1, id, $3 from users where id = $2 and (not is_private or id = $1) returning *)" ++
        " select " ++ row_columns ++ " from s join users u on u.id = s.author_id", .{ user.id, caller.user_id, body }) orelse
        return api.fail(res, .forbidden, "a private profile cannot shout at others, who would not see it");
    res.status = 201;
    try res.json(Shout.from(row), .{});
}

/// For who wrote it and whose profile it is on.
fn deleteShout(context: *RequestContext, req: *httpz.Request, res: *httpz.Response) !void {
    const caller = try context.require(req, res, .session) orelse return;
    const id = std.fmt.parseInt(i64, req.param("id").?, 10) catch return api.fail(res, .not_found, "no such shout");
    if (try context.app.pool.exec("delete from shouts where id = $1 and (author_id = $2 or profile_id = $2)", .{ id, caller.user_id }) != 1)
        return api.fail(res, .not_found, "no such shout");
    res.status = 204;
}
