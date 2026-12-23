//! Public user pages, all behind the one visibility rule.
const std = @import("std");
const httpz = @import("httpz");
const api = @import("common.zig");
const db = @import("../db/db.zig");
const RequestContext = @import("../app.zig").RequestContext;

pub const PublicUser = struct { id: i64, username: []const u8, is_private: bool, created_at: i64 };

/// The `:username` of a `/v1/users/...` route. A private profile answers like a missing one to
/// everyone but its owner; in both cases this has already answered 404 and returns null.
pub fn loadVisibleUser(context: *RequestContext, req: *httpz.Request, res: *httpz.Response) !?PublicUser {
    const caller = try context.identify(req, "Bearer");
    const conn = try context.app.pool.acquire();
    defer context.app.pool.release(conn);
    const found = try db.one(PublicUser, conn, req.arena, "select id, username, is_private, extract(epoch from created_at)::bigint from users where username_key = lower($1)", .{req.param("username").?});
    if (found) |user| {
        const own = if (caller) |identity| identity.user_id == user.id and (identity.kind != .app or identity.scopes.read_private) else false;
        if (!user.is_private or own) return user;
    }
    try api.fail(res, .not_found, "no such user");
    return null;
}
