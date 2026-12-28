//! What only admins may do. `femme admin <username>` makes the first owner. Moderators look after
//! content and suspensions; everything else is for owners. Nobody sees what a private user plays.
const std = @import("std");
const httpz = @import("httpz");
const pg = @import("pg");
const api = @import("common.zig");
const auth = @import("../auth.zig");
const db = @import("../db/db.zig");
const profiles = @import("../profiles.zig");
const settings = @import("../settings.zig");
const RequestContext = @import("../app.zig").RequestContext;

pub fn routes(router: anytype) void {
    router.get("/v1/admin/overview", overview, .{});
    router.get("/v1/admin/admins", listAdmins, .{});
    router.put("/v1/admin/admins/:username", setAdmin, .{});
    router.delete("/v1/admin/admins/:username", removeAdmin, .{});
    router.get("/v1/admin/settings", listSettings, .{});
    router.patch("/v1/admin/settings", changeSettings, .{});
    router.get("/v1/admin/log", listLog, .{});
    @import("admin_users.zig").routes(router);
    @import("admin_content.zig").routes(router);
    @import("admin_music.zig").routes(router);
}

pub const Role = enum { moderator, owner };
pub const Admin = struct { id: i64, username: []const u8, role: Role };
pub const Person = struct { username: []const u8, display_name: ?[]const u8, avatar: ?[]const u8 };

/// The caller when it has at least the role `least`. Answers the request itself and returns null when not.
pub fn require(context: *RequestContext, req: *httpz.Request, res: *httpz.Response, least: Role) !?Admin {
    const caller = try context.require(req, res, .session) orelse return null;
    const conn = try context.app.pool.acquire();
    defer context.app.pool.release(conn);
    const Row = struct { role: ?[]const u8 };
    const row = try db.one(Row, conn, req.arena, "select role from users where id = $1", .{caller.user_id});
    const role: ?Role = if (row) |user| if (user.role) |name| std.meta.stringToEnum(Role, name) else null else null;
    if (role) |has| if (has == .owner or least == .moderator) return .{ .id = caller.user_id, .username = caller.username, .role = has };
    try api.fail(res, .forbidden, if (role == null) "only admins may do that" else "only owners may do that");
    return null;
}

/// Remembers what an admin did, best in the transaction that did it.
pub fn record(conn: *pg.Conn, admin: Admin, action: []const u8, target: ?[]const u8, detail: ?[]const u8) !void {
    _ = try conn.exec("insert into admin_log (admin, action, target, detail) values ($1, $2, $3, $4)", .{ admin.username, action, target, detail });
}

/// One page of a list, newest first.
pub const Page = struct {
    q: []const u8,
    before: i64,
    limit: u32,

    /// Answers the request itself and returns null when the query is wrong.
    pub fn of(req: *httpz.Request, res: *httpz.Response) !?Page {
        const query = try req.query();
        const q = query.get("q") orelse "";
        if (q.len > 200 or !std.unicode.utf8ValidateSlice(q) or std.mem.findScalar(u8, q, 0) != null) {
            try api.fail(res, .invalid_request, "q is at most 200 bytes of text");
            return null;
        }
        const limit = api.intParam(u32, query.get("limit"), 50, 1, 100) catch {
            try api.fail(res, .invalid_request, "limit is 1 to 100");
            return null;
        };
        const before = api.intParam(i64, query.get("before"), std.math.maxInt(i64), 1, std.math.maxInt(i64)) catch {
            try api.fail(res, .invalid_request, "invalid cursor");
            return null;
        };
        return .{ .q = q, .before = before, .limit = limit };
    }

    /// Cuts `rows`, asked for with one more than the limit, and says where the next page begins.
    pub fn cut(page: Page, rows: anytype) struct { rows: @TypeOf(rows), next: ?i64 } {
        if (rows.len <= page.limit) return .{ .rows = rows, .next = null };
        return .{ .rows = rows[0..page.limit], .next = rows[page.limit - 1].id };
    }
};

fn overview(context: *RequestContext, req: *httpz.Request, res: *httpz.Response) !void {
    _ = try require(context, req, res, .moderator) orelse return;
    const conn = try context.app.pool.acquire();
    defer context.app.pool.release(conn);
    const Row = struct {
        users: i64,
        new_users: i64,
        suspended: i64,
        active_users: i64,
        listening_now: i64,
        plays_day: i64,
        plays_week: i64,
        lookups_waiting: i64,
        imports_waiting: i64,
        imports_failed: i64,
        connections: i64,
        connections_failing: i64,
        database_bytes: i64,
        worker_running: bool,
    };
    // The worker holds its lock for as long as it runs, see worker.zig. An import takes minutes, not days.
    const row = (try db.one(Row, conn, req.arena,
        \\select (select count(*) from users), (select count(*) from users where created_at > now() - interval '7 days'),
        \\  (select count(*) from users where suspended_at is not null),
        \\  week.listeners, (select count(*) from now_playing where expires_at > now()), week.day, week.plays,
        \\  (select count(*) from tracks where enrich_state = 'pending' and enrich_after <= now()),
        \\  (select count(*) from imports where finished_at is null),
        \\  (select count(*) from imports where finished_at is null and created_at < now() - interval '1 day'),
        \\  (select count(*) from connections), (select count(*) from connections where expired),
        \\  pg_database_size(current_database()),
        \\  exists(select 1 from pg_locks where locktype = 'advisory' and classid = 0 and objid = 72178 and granted
        \\    and database = (select oid from pg_database where datname = current_database()))
        \\from (select count(*) as plays, count(*) filter (where listened_at > now() - interval '1 day') as day, count(distinct user_id) as listeners
        \\  from scrobbles where listened_at > now() - interval '7 days') week
    , .{})).?;
    const config = context.app.config;
    try res.json(.{
        .users = row.users,
        .new_users = row.new_users,
        .suspended = row.suspended,
        .active_users = row.active_users,
        .listening_now = row.listening_now,
        .plays_day = row.plays_day,
        .plays_week = row.plays_week,
        .lookups_waiting = row.lookups_waiting,
        .imports_waiting = row.imports_waiting,
        .imports_failed = row.imports_failed,
        .connections = row.connections,
        .connections_failing = row.connections_failing,
        .database_bytes = row.database_bytes,
        .worker_running = row.worker_running,
        // Only whether they are set: the values stay on the server.
        .environment = .{
            .connections_key = config.connections_key != null,
            .bucket = config.s3 != null,
            .musicbrainz_mirror = config.mb_mirror_url != null,
            .public_url = config.public_url != null,
            .web_url = config.web_url != null,
            .trust_proxy = config.trust_proxy,
        },
    }, .{});
}

fn listAdmins(context: *RequestContext, req: *httpz.Request, res: *httpz.Response) !void {
    _ = try require(context, req, res, .owner) orelse return;
    const conn = try context.app.pool.acquire();
    defer context.app.pool.release(conn);
    const Row = struct { username: []const u8, display_name: ?[]const u8, avatar: ?[]const u8, role: []const u8 };
    const items = try db.all(Row, conn, req.arena, "select " ++ profiles.person("u") ++ ", u.role from users u where u.role is not null order by u.username_key", .{});
    try res.json(.{ .items = items }, .{});
}

fn setAdmin(context: *RequestContext, req: *httpz.Request, res: *httpz.Response) !void {
    const body = api.parseBody(struct { role: Role }, req) catch null;
    // Who may not do this learns nothing about the body.
    const admin = try require(context, req, res, .owner) orelse return;
    const sent = body orelse return api.fail(res, .invalid_request, "expected role, which is owner or moderator");
    try changeRole(context, req, res, admin, sent.role);
}

fn removeAdmin(context: *RequestContext, req: *httpz.Request, res: *httpz.Response) !void {
    const admin = try require(context, req, res, .owner) orelse return;
    try changeRole(context, req, res, admin, null);
}

fn changeRole(context: *RequestContext, req: *httpz.Request, res: *httpz.Response, admin: Admin, role: ?Role) !void {
    const name = req.param("username").?;
    if (!auth.validUsername(name)) return api.fail(res, .not_found, "no such user");
    const conn = try context.app.pool.acquire();
    defer context.app.pool.release(conn);
    try conn.begin();
    errdefer db.rollback(conn);
    // Every admin is locked, so two who remove each other cannot leave none.
    const Held = struct { id: i64, username: []const u8, role: ?[]const u8, suspended: bool, wanted: bool };
    const held = try db.all(Held, conn, req.arena, "select id, username, role, suspended_at is not null, username_key = lower($1) from users" ++
        " where role is not null or username_key = lower($1) order by id for no key update", .{name});
    var owners: usize = 0;
    var allowed = false;
    var target: ?Held = null;
    for (held) |one| {
        const owns = if (one.role) |has| std.mem.eql(u8, has, "owner") else false;
        // One who is suspended cannot act, so does not keep the site from being without an owner.
        owners += @intFromBool(owns and !one.suspended);
        if (one.id == admin.id) allowed = owns and !one.suspended;
        if (one.wanted) target = one;
    }
    if (!allowed) return refuse(conn, res, .forbidden, "only owners may do that");
    const user = target orelse return refuse(conn, res, .not_found, "no such user");
    const was_owner = if (user.role) |has| std.mem.eql(u8, has, "owner") else false;
    if (was_owner and !user.suspended and role != .owner and owners == 1) return refuse(conn, res, .conflict, "the last owner cannot be removed");
    if (role != null and user.suspended) return refuse(conn, res, .conflict, "a suspended account cannot be an admin");
    const new: ?[]const u8 = if (role) |wanted| @tagName(wanted) else null;
    if (try conn.exec("update users set role = $2 where id = $1 and role is distinct from $2", .{ user.id, new }) == 1)
        try record(conn, admin, if (role == null) "admin.remove" else "admin.add", user.username, new);
    try conn.commit();
    res.status = 204;
}

/// Ends the transaction with nothing done and says why.
pub fn refuse(conn: *pg.Conn, res: *httpz.Response, code: api.Code, message: []const u8) !void {
    try conn.rollback();
    return api.fail(res, code, message);
}

fn listSettings(context: *RequestContext, req: *httpz.Request, res: *httpz.Response) !void {
    _ = try require(context, req, res, .owner) orelse return;
    const conn = try context.app.pool.acquire();
    defer context.app.pool.release(conn);
    try res.json(.{ .items = try settings.list(conn, req.arena, context.app.config) }, .{ .emit_null_optional_fields = false });
}

fn changeSettings(context: *RequestContext, req: *httpz.Request, res: *httpz.Response) !void {
    const admin = try require(context, req, res, .owner) orelse return;
    const expected = "expected changes, an object of settings";
    const body = api.parseBody(struct { changes: std.json.Value }, req) catch return api.fail(res, .invalid_request, expected);
    if (body.changes != .object or body.changes.object.count() == 0) return api.fail(res, .invalid_request, expected);
    // All of them are checked before one is stored.
    const Change = struct { key: []const u8, value: ?[]const u8 };
    var changes: std.ArrayList(Change) = .empty;
    var sent = body.changes.object.iterator();
    while (sent.next()) |entry| {
        const key = entry.key_ptr.*;
        const value: ?[]const u8 = if (entry.value_ptr.* == .null) null else try settings.encode(req.arena, key, entry.value_ptr.*) orelse
            return api.failWith(res, .invalid_request, "{s} cannot have that value", .{if (settings.isKey(key)) key else "an unknown setting"});
        if (!settings.isKey(key)) return api.fail(res, .invalid_request, "an unknown setting cannot have that value");
        try changes.append(req.arena, .{ .key = key, .value = value });
    }
    {
        const conn = try context.app.pool.acquire();
        defer context.app.pool.release(conn);
        try conn.begin();
        errdefer db.rollback(conn);
        // In one order, so two of these at once cannot deadlock.
        _ = try conn.exec("lock table settings in share row exclusive mode", .{});
        for (changes.items) |change| {
            const changed = if (change.value) |value|
                try conn.exec("insert into settings (key, value) values ($1, $2) on conflict (key) do update set value = excluded.value where settings.value <> excluded.value", .{ change.key, value })
            else
                try conn.exec("delete from settings where key = $1", .{change.key});
            if (changed == 1) try record(conn, admin, "setting.change", change.key, change.value orelse "default");
        }
        try conn.commit();
    }
    // Here at once. Other processes look within seconds.
    try context.app.settings.read(context.app);
    res.status = 204;
}

fn listLog(context: *RequestContext, req: *httpz.Request, res: *httpz.Response) !void {
    _ = try require(context, req, res, .owner) orelse return;
    const page = try Page.of(req, res) orelse return;
    const conn = try context.app.pool.acquire();
    defer context.app.pool.release(conn);
    const Row = struct { id: i64, at: i64, admin: []const u8, action: []const u8, target: ?[]const u8, detail: ?[]const u8 };
    const rows = try db.all(Row, conn, req.arena, "select id, extract(epoch from at)::bigint, admin, action, target, detail from admin_log where id < $1 order by id desc limit $2", .{ page.before, page.limit + 1 });
    const cut = page.cut(rows);
    try res.json(.{ .items = cut.rows, .next = cut.next }, .{});
}
