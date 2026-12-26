//! Public user pages, all behind the one visibility rule.
const std = @import("std");
const httpz = @import("httpz");
const pg = @import("pg");
const api = @import("common.zig");
const auth = @import("../auth.zig");
const db = @import("../db/db.zig");
const profiles = @import("../profiles.zig");
const RequestContext = @import("../app.zig").RequestContext;

pub fn routes(router: anytype) void {
    router.get("/v1/users", search, .{});
}

/// Public users whose name starts with `q`. Text no name can start with finds nobody.
fn search(context: *RequestContext, req: *httpz.Request, res: *httpz.Response) !void {
    const query = try req.query();
    const limit = api.intParam(u32, query.get("limit"), 10, 1, 50) catch return api.fail(res, .invalid_request, "limit is 1 to 50");
    const q = query.get("q") orelse "";
    const Row = struct { username: []const u8, display_name: ?[]const u8, avatar: ?[]const u8, created_at: i64 };
    var found: []const Row = &.{};
    if (startsName(q)) {
        const conn = try context.app.pool.acquire();
        defer context.app.pool.release(conn);
        found = try db.all(Row, conn, req.arena, "select " ++ profiles.person("users") ++ ", extract(epoch from created_at)::bigint from users" ++
            " where not is_private and starts_with(username_key, lower($1)) order by length(username_key), username_key limit $2", .{ q, limit });
    }
    try res.json(.{ .users = found }, .{});
}

fn startsName(q: []const u8) bool {
    if (q.len == 0 or q.len > 32) return false;
    for (q) |c| if (!std.ascii.isAlphanumeric(c) and c != '_' and c != '-') return false;
    return true;
}

pub const PublicUser = struct { id: i64, username: []const u8, is_private: bool, created_at: i64 };

/// The user, or null when there is none or `caller` may not know there is one: a private profile
/// looks like a missing one to everyone but its owner.
pub fn findVisible(conn: *pg.Conn, arena: std.mem.Allocator, username: []const u8, caller: ?auth.Identity) !?PublicUser {
    if (!auth.validUsername(username)) return null;
    const user = try db.one(PublicUser, conn, arena, "select id, username, is_private, extract(epoch from created_at)::bigint from users where username_key = lower($1)", .{username}) orelse return null;
    return if (!user.is_private or isOwner(user, caller)) user else null;
}

/// Whether `caller` may see this user even when private.
pub fn isOwner(user: PublicUser, caller: ?auth.Identity) bool {
    return viewer(caller) == user.id;
}

/// Whose private data `caller` may see, if anyone's.
pub fn viewer(caller: ?auth.Identity) ?i64 {
    const identity = caller orelse return null;
    return if (identity.kind != .app or identity.scopes.read_private) identity.user_id else null;
}

/// The `:username` of a `/v1/users/...` route. Without one to show, this has already answered 404
/// and returns null.
pub fn loadVisibleUser(context: *RequestContext, req: *httpz.Request, res: *httpz.Response) !?PublicUser {
    const caller = try context.identify(req, "Bearer");
    const conn = try context.app.pool.acquire();
    defer context.app.pool.release(conn);
    if (try findVisible(conn, req.arena, req.param("username").?, caller)) |user| return user;
    try api.fail(res, .not_found, "no such user");
    return null;
}
