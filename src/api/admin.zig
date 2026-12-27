//! What only admins may do. `femme admin <username>` makes the first one.
const std = @import("std");
const httpz = @import("httpz");
const api = @import("common.zig");
const auth = @import("../auth.zig");
const db = @import("../db/db.zig");
const profiles = @import("../profiles.zig");
const RequestContext = @import("../app.zig").RequestContext;

pub fn routes(router: anytype) void {
    router.get("/v1/admin/overview", overview, .{});
    router.get("/v1/admin/admins", list, .{});
    router.put("/v1/admin/admins/:username", change(true), .{});
    router.delete("/v1/admin/admins/:username", change(false), .{});
}

const refusal = "only admins may do that";

/// The caller when it is an admin. Answers the request itself and returns null when not.
fn requireAdmin(context: *RequestContext, req: *httpz.Request, res: *httpz.Response) !?auth.Identity {
    const caller = try context.require(req, res, .session) orelse return null;
    if (try context.app.pool.exec("select 1 from users where id = $1 and is_admin", .{caller.user_id}) == 1) return caller;
    try api.fail(res, .forbidden, refusal);
    return null;
}

fn overview(context: *RequestContext, req: *httpz.Request, res: *httpz.Response) !void {
    _ = try requireAdmin(context, req, res) orelse return;
    const conn = try context.app.pool.acquire();
    defer context.app.pool.release(conn);
    const Overview = struct { users: i64, new_users: i64, active_users: i64, listening_now: i64, plays_day: i64, plays_week: i64, lookups_waiting: i64, imports_waiting: i64 };
    try res.json((try db.one(Overview, conn, req.arena,
        \\select (select count(*) from users), (select count(*) from users where created_at > now() - interval '7 days'),
        \\  week.listeners, (select count(*) from now_playing where expires_at > now()), week.day, week.plays,
        \\  (select count(*) from tracks where enrich_state = 'pending' and enrich_after <= now()),
        \\  (select count(*) from imports where finished_at is null)
        \\from (select count(*) as plays, count(*) filter (where listened_at > now() - interval '1 day') as day, count(distinct user_id) as listeners
        \\  from scrobbles where listened_at > now() - interval '7 days') week
    , .{})).?, .{});
}

fn list(context: *RequestContext, req: *httpz.Request, res: *httpz.Response) !void {
    _ = try requireAdmin(context, req, res) orelse return;
    const conn = try context.app.pool.acquire();
    defer context.app.pool.release(conn);
    const Admin = struct { username: []const u8, display_name: ?[]const u8, avatar: ?[]const u8 };
    const items = try db.all(Admin, conn, req.arena, "select " ++ profiles.person("u") ++ " from users u where u.is_admin order by u.username_key", .{});
    try res.json(.{ .items = items }, .{});
}

/// Makes someone an admin, or no longer one.
fn change(comptime admin: bool) fn (*RequestContext, *httpz.Request, *httpz.Response) anyerror!void {
    return struct {
        fn handle(context: *RequestContext, req: *httpz.Request, res: *httpz.Response) anyerror!void {
            const caller = try requireAdmin(context, req, res) orelse return;
            const name = req.param("username").?;
            if (!auth.validUsername(name)) return api.fail(res, .not_found, "no such user");
            const conn = try context.app.pool.acquire();
            defer context.app.pool.release(conn);
            try conn.begin();
            errdefer db.rollback(conn);
            // Every admin is locked, so two who remove each other cannot leave none.
            const Held = struct { id: i64, is_admin: bool, wanted: bool };
            const held = try db.all(Held, conn, req.arena, "select id, is_admin, username_key = lower($1) from users where is_admin or username_key = lower($1) order by id for no key update", .{name});
            var admins: usize = 0;
            var allowed = false;
            var target: ?Held = null;
            for (held) |one| {
                admins += @intFromBool(one.is_admin);
                if (one.id == caller.user_id) allowed = one.is_admin;
                if (one.wanted) target = one;
            }
            if (!allowed) {
                try conn.rollback();
                return api.fail(res, .forbidden, refusal);
            }
            const user = target orelse {
                try conn.rollback();
                return api.fail(res, .not_found, "no such user");
            };
            if (!admin and user.is_admin and admins == 1) {
                try conn.rollback();
                return api.fail(res, .conflict, "the last admin cannot be removed");
            }
            _ = try conn.exec("update users set is_admin = $2 where id = $1", .{ user.id, admin });
            try conn.commit();
            res.status = 204;
        }
    }.handle;
}
