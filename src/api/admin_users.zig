//! Accounts, as admins see and change them. Of a private one they see how much there is, never what.
const std = @import("std");
const httpz = @import("httpz");
const pg = @import("pg");
const accounts = @import("accounts.zig");
const admins = @import("admin.zig");
const api = @import("common.zig");
const auth = @import("../auth.zig");
const db = @import("../db/db.zig");
const profiles = @import("../profiles.zig");
const RequestContext = @import("../app.zig").RequestContext;

pub fn routes(router: anytype) void {
    router.get("/v1/admin/users", list, .{});
    router.get("/v1/admin/users/:username", show, .{});
    router.patch("/v1/admin/users/:username", edit, .{});
    router.delete("/v1/admin/users/:username", delete, .{});
    router.delete("/v1/admin/users/:username/avatar", removePicture(.avatar), .{});
    router.delete("/v1/admin/users/:username/banner", removePicture(.banner), .{});
    router.put("/v1/admin/users/:username/suspension", suspendUser, .{});
    router.delete("/v1/admin/users/:username/suspension", unsuspendUser, .{});
    router.post("/v1/admin/users/:username/sign-out", signOut, .{});
    router.post("/v1/admin/users/:username/reset", makeReset, .{});
}

/// Whether the user chose to be private, also while a suspension hides them.
const chose_private = "coalesce(u.private_before, u.is_private)";
const suspended_at = "extract(epoch from u.suspended_at)::bigint";

fn list(context: *RequestContext, req: *httpz.Request, res: *httpz.Response) !void {
    _ = try admins.require(context, req, res, .moderator) orelse return;
    const page = try admins.Page.of(req, res) orelse return;
    const Filter = enum { all, suspended, staff };
    const filter = std.meta.stringToEnum(Filter, (try req.query()).get("filter") orelse "all") orelse
        return api.fail(res, .invalid_request, "filter is all, suspended or staff");
    const conn = try context.app.pool.acquire();
    defer context.app.pool.release(conn);
    const Row = struct { id: i64, username: []const u8, display_name: ?[]const u8, avatar: ?[]const u8, role: ?[]const u8, is_private: bool, suspended_at: ?i64, created_at: i64 };
    const rows = try db.all(Row, conn, req.arena, "select u.id, " ++ profiles.person("u") ++ ", u.role, " ++ chose_private ++ ", " ++ suspended_at ++ ", extract(epoch from u.created_at)::bigint" ++
        " from users u where u.id < $1 and (starts_with(u.username_key, lower($2)) or strpos(lower(u.display_name), lower($2)) > 0)" ++
        " and ($3 = 'all' or ($3 = 'suspended' and u.suspended_at is not null) or ($3 = 'staff' and u.role is not null)) order by u.id desc limit $4", .{ page.before, page.q, @tagName(filter), page.limit + 1 });
    const cut = page.cut(rows);
    try res.json(.{ .items = cut.rows, .next = cut.next }, .{});
}

fn show(context: *RequestContext, req: *httpz.Request, res: *httpz.Response) !void {
    _ = try admins.require(context, req, res, .moderator) orelse return;
    const name = req.param("username").?;
    if (!auth.validUsername(name)) return api.fail(res, .not_found, "no such user");
    const conn = try context.app.pool.acquire();
    defer context.app.pool.release(conn);
    const User = struct {
        id: i64,
        username: []const u8,
        display_name: ?[]const u8,
        avatar: ?[]const u8,
        banner: ?[]const u8,
        about: ?[]const u8,
        accent: ?[]const u8,
        country: ?[]const u8,
        role: ?[]const u8,
        is_private: bool,
        suspended_at: ?i64,
        suspended_reason: ?[]const u8,
        created_at: i64,
        last_play_at: ?i64,
        plays: i64,
        shouts: i64,
        playlists: i64,
        followers: i64,
        following: i64,
        players: i64,
        sessions: i64,
        apps: i64,
        connections: i64,
    };
    const user = try db.one(User, conn, req.arena, "select u.id, " ++ profiles.person("u") ++ ", " ++ profiles.address(.banner, "u.id") ++ ", u.about, u.accent, u.country, u.role, " ++
        chose_private ++ ", " ++ suspended_at ++ ", u.suspended_reason, extract(epoch from u.created_at)::bigint," ++
        \\ (select extract(epoch from max(listened_at))::bigint from scrobbles where user_id = u.id),
        \\ (select count(*) from scrobbles where user_id = u.id), (select count(*) from shouts where author_id = u.id),
        \\ (select count(*) from playlists where owner_id = u.id), (select count(*) from follows where followed_id = u.id),
        \\ (select count(*) from follows where follower_id = u.id), (select count(*) from tokens where user_id = u.id and kind in ('api', 'lastfm')),
        \\ (select count(*) from tokens where user_id = u.id and kind = 'session' and expires_at > now()),
        \\ (select count(distinct app_id) from tokens where user_id = u.id and kind = 'app'), (select count(*) from connections where user_id = u.id)
        \\ from users u where u.username_key = lower($1)
    , .{name}) orelse return api.fail(res, .not_found, "no such user");
    try res.json(user, .{});
}

const Target = struct { id: i64, username: []const u8, role: ?[]const u8, is_suspended: bool, private_before: ?bool, is_private: bool };

const target = "select id, username, role, suspended_at is not null, private_before, is_private from users where ";

/// The user of the route. Answers the request itself and returns null when there is none.
fn find(conn: *pg.Conn, req: *httpz.Request, res: *httpz.Response) !?Target {
    const name = req.param("username").?;
    if (auth.validUsername(name)) if (try db.one(Target, conn, req.arena, target ++ "username_key = lower($1)", .{name})) |user| return user;
    try api.fail(res, .not_found, "no such user");
    return null;
}

fn edit(context: *RequestContext, req: *httpz.Request, res: *httpz.Response) !void {
    const admin = try admins.require(context, req, res, .owner) orelse return;
    const expected = "expected username, display_name, about, accent or country";
    const body = api.parseBody(accounts.ProfileChanges, req) catch return api.fail(res, .invalid_request, expected);
    var fields: std.ArrayList([]const u8) = .empty;
    inline for (@typeInfo(accounts.ProfileChanges).@"struct".field_names) |name| if (@field(body, name) != null) try fields.append(req.arena, name);
    if (fields.items.len == 0) return api.fail(res, .invalid_request, expected);
    const user = user: {
        const conn = try context.app.pool.acquire();
        defer context.app.pool.release(conn);
        break :user try find(conn, req, res) orelse return;
    };
    const checked = try accounts.checkProfile(context, req, res, body) orelse return;
    if (!try accounts.writeProfile(context, req, res, user.id, checked, null)) return;
    const conn = try context.app.pool.acquire();
    defer context.app.pool.release(conn);
    // Under the name it has now, which is where it is found.
    try admins.record(conn, admin, "user.edit", body.username orelse user.username, try std.mem.join(req.arena, ", ", fields.items));
    res.status = 204;
}

fn removePicture(comptime picture: profiles.Picture) fn (*RequestContext, *httpz.Request, *httpz.Response) anyerror!void {
    return struct {
        fn handle(context: *RequestContext, req: *httpz.Request, res: *httpz.Response) anyerror!void {
            const admin = try admins.require(context, req, res, .moderator) orelse return;
            const conn = try context.app.pool.acquire();
            defer context.app.pool.release(conn);
            const user = try find(conn, req, res) orelse return;
            if (user.role != null and admin.role != .owner) return api.fail(res, .forbidden, "only owners may do that to an admin");
            if (try conn.exec("delete from profile_images where user_id = $1 and kind = $2", .{ user.id, @tagName(picture) }) == 1)
                try admins.record(conn, admin, "user." ++ @tagName(picture), user.username, null);
            res.status = 204;
        }
    }.handle;
}

fn suspendUser(context: *RequestContext, req: *httpz.Request, res: *httpz.Response) !void {
    const admin = try admins.require(context, req, res, .moderator) orelse return;
    const body = api.parseBody(struct { reason: []const u8 = "" }, req) catch return api.fail(res, .invalid_request, "expected reason");
    const reason = if (std.mem.trim(u8, body.reason, " \t\r\n").len == 0) "" else profiles.cleanLine(body.reason, 200) orelse
        return api.fail(res, .invalid_request, "a reason is one line of at most 200 characters");
    try setSuspended(context, req, res, admin, reason);
}

fn unsuspendUser(context: *RequestContext, req: *httpz.Request, res: *httpz.Response) !void {
    const admin = try admins.require(context, req, res, .moderator) orelse return;
    try setSuspended(context, req, res, admin, null);
}

/// With a reason the account is hidden and nothing gets in with its tokens, which stay for when it
/// comes back. Without one it is as it was before.
fn setSuspended(context: *RequestContext, req: *httpz.Request, res: *httpz.Response, admin: admins.Admin, reason: ?[]const u8) !void {
    const conn = try context.app.pool.acquire();
    defer context.app.pool.release(conn);
    const id = (try find(conn, req, res) orelse return).id;
    try conn.begin();
    errdefer db.rollback(conn);
    try accounts.holdForPrivacy(conn, id);
    // Again, now that nothing can change it, and by its id: the name may be someone else's by now.
    const user = try db.one(Target, conn, req.arena, target ++ "id = $1", .{id}) orelse return admins.refuse(conn, res, .not_found, "no such user");
    // Two who suspend each other come one after the other, and the second one is an admin no more.
    if (try conn.exec("select 1 from users where id = $1 and role = $2 and suspended_at is null", .{ admin.id, @tagName(admin.role) }) != 1) return admins.refuse(conn, res, .forbidden, "only admins may do that");
    if (user.id == admin.id) return admins.refuse(conn, res, .conflict, "you cannot suspend yourself");
    if (user.role != null and admin.role != .owner) return admins.refuse(conn, res, .forbidden, "only owners may do that to an admin");
    if (reason) |text| {
        if (!user.is_suspended) try accounts.writePrivacy(conn, id, true);
        _ = try conn.exec("update users set suspended_at = coalesce(suspended_at, now()), private_before = coalesce(private_before, $3), suspended_reason = nullif($2, '') where id = $1", .{ id, text, user.is_private });
        // Nobody else can lift what they are listening to off the site meanwhile.
        _ = try conn.exec("delete from now_playing where user_id = $1", .{id});
        try admins.record(conn, admin, "user.suspend", user.username, if (text.len > 0) text else null);
    } else if (user.is_suspended) {
        try accounts.writePrivacy(conn, id, user.private_before.?);
        _ = try conn.exec("update users set suspended_at = null, private_before = null, suspended_reason = null where id = $1", .{id});
        try admins.record(conn, admin, "user.unsuspend", user.username, null);
    }
    try conn.commit();
    res.status = 204;
}

fn signOut(context: *RequestContext, req: *httpz.Request, res: *httpz.Response) !void {
    const admin = try admins.require(context, req, res, .owner) orelse return;
    const conn = try context.app.pool.acquire();
    defer context.app.pool.release(conn);
    const user = try find(conn, req, res) orelse return;
    try conn.begin();
    errdefer db.rollback(conn);
    // As a password change does, so no token is made at the same time.
    _ = try conn.exec("select 1 from users where id = $1 for no key update", .{user.id});
    try accounts.endAccess(conn, user.id, 0);
    try admins.record(conn, admin, "user.sign_out", user.username, null);
    try conn.commit();
    res.status = 204;
}

/// A link for someone who forgot the password. The admin hands it over, and never learns the password.
fn makeReset(context: *RequestContext, req: *httpz.Request, res: *httpz.Response) !void {
    const admin = try admins.require(context, req, res, .owner) orelse return;
    const secret = try auth.newSecret(context.app.io);
    const conn = try context.app.pool.acquire();
    defer context.app.pool.release(conn);
    const user = try find(conn, req, res) orelse return;
    const Made = struct { expires_at: i64 };
    const made = (try db.one(Made, conn, req.arena,
        \\insert into password_resets (user_id, token_hash, expires_at) values ($1, $2, now() + interval '24 hours')
        \\on conflict (user_id) do update set token_hash = excluded.token_hash, expires_at = excluded.expires_at
        \\returning extract(epoch from expires_at)::bigint
    , .{ user.id, &auth.tokenHash(secret) })).?;
    try admins.record(conn, admin, "user.reset", user.username, null);
    res.status = 201;
    try res.json(.{ .token = &std.fmt.bytesToHex(secret, .lower), .expires_at = made.expires_at }, .{});
}

fn delete(context: *RequestContext, req: *httpz.Request, res: *httpz.Response) !void {
    const admin = try admins.require(context, req, res, .owner) orelse return;
    const conn = try context.app.pool.acquire();
    defer context.app.pool.release(conn);
    const user = try find(conn, req, res) orelse return;
    if (user.id == admin.id) return api.fail(res, .conflict, "delete your own account in your settings");
    try conn.begin();
    errdefer db.rollback(conn);
    if (try conn.exec("delete from users where id = $1 and role is null", .{user.id}) != 1) return admins.refuse(conn, res, .conflict, "this is an admin, remove the role first");
    try admins.record(conn, admin, "user.delete", user.username, null);
    try conn.commit();
    res.status = 204;
}
