//! What people wrote or made for others to see: shouts, public playlists and apps.
const std = @import("std");
const httpz = @import("httpz");
const admins = @import("admin.zig");
const api = @import("common.zig");
const db = @import("../db/db.zig");
const playlists = @import("playlists.zig");
const profiles = @import("../profiles.zig");
const RequestContext = @import("../app.zig").RequestContext;

pub fn routes(router: anytype) void {
    router.get("/v1/admin/shouts", listShouts, .{});
    router.delete("/v1/admin/shouts/:id", deleteShout, .{});
    router.get("/v1/admin/playlists", listPlaylists, .{});
    router.patch("/v1/admin/playlists/:id", editPlaylist, .{});
    router.delete("/v1/admin/playlists/:id", deletePlaylist, .{});
    router.get("/v1/admin/apps", listApps, .{});
    router.delete("/v1/admin/apps/:id", deleteApp, .{});
}

/// Not of someone who chose to be private. Of someone suspended it would show again later.
inline fn open(comptime user: []const u8) []const u8 {
    return "not coalesce(" ++ user ++ ".private_before, " ++ user ++ ".is_private)";
}

/// The `:id` of the route; nothing has the id 0.
fn idOf(req: *httpz.Request) i64 {
    return std.fmt.parseInt(i64, req.param("id").?, 10) catch 0;
}

fn listShouts(context: *RequestContext, req: *httpz.Request, res: *httpz.Response) !void {
    _ = try admins.require(context, req, res, .moderator) orelse return;
    const page = try admins.Page.of(req, res) orelse return;
    const conn = try context.app.pool.acquire();
    defer context.app.pool.release(conn);
    const Row = struct { id: i64, a_username: []const u8, a_name: ?[]const u8, a_avatar: ?[]const u8, p_username: []const u8, p_name: ?[]const u8, p_avatar: ?[]const u8, body: []const u8, created_at: i64 };
    const rows = try db.all(Row, conn, req.arena, "select s.id, " ++ profiles.person("a") ++ ", " ++ profiles.person("p") ++ ", s.body, extract(epoch from s.created_at)::bigint" ++
        " from shouts s join users a on a.id = s.author_id join users p on p.id = s.profile_id where s.id < $1 and " ++ open("a") ++ " and " ++ open("p") ++
        " and (strpos(lower(s.body), lower($2)) > 0 or a.username_key = lower($2) or p.username_key = lower($2)) order by s.id desc limit $3", .{ page.before, page.q, page.limit + 1 });
    const cut = page.cut(rows);
    const Item = struct { id: i64, author: admins.Person, profile: admins.Person, body: []const u8, created_at: i64 };
    const items = try req.arena.alloc(Item, cut.rows.len);
    for (cut.rows, items) |row, *item| item.* = .{
        .id = row.id,
        .author = .{ .username = row.a_username, .display_name = row.a_name, .avatar = row.a_avatar },
        .profile = .{ .username = row.p_username, .display_name = row.p_name, .avatar = row.p_avatar },
        .body = row.body,
        .created_at = row.created_at,
    };
    try res.json(.{ .items = items, .next = cut.next }, .{});
}

/// Deletes what `sql` finds by its id, which returns whom or what it was and what to remember of it.
fn remove(context: *RequestContext, req: *httpz.Request, res: *httpz.Response, comptime action: []const u8, comptime missing: []const u8, comptime sql: []const u8) !void {
    const admin = try admins.require(context, req, res, .moderator) orelse return;
    const conn = try context.app.pool.acquire();
    defer context.app.pool.release(conn);
    try conn.begin();
    errdefer db.rollback(conn);
    const Gone = struct { target: []const u8, detail: []const u8 };
    const gone = try db.one(Gone, conn, req.arena, sql, .{idOf(req)}) orelse return admins.refuse(conn, res, .not_found, missing);
    try admins.record(conn, admin, action, gone.target, gone.detail);
    try conn.commit();
    res.status = 204;
}

fn deleteShout(context: *RequestContext, req: *httpz.Request, res: *httpz.Response) !void {
    return remove(context, req, res, "shout.delete", "no such shout", "delete from shouts s using users a, users p where s.id = $1 and a.id = s.author_id and p.id = s.profile_id and " ++
        open("a") ++ " and " ++ open("p") ++ " returning a.username, s.body");
}

const public_playlist = "not p.is_private and " ++ open("u");

fn listPlaylists(context: *RequestContext, req: *httpz.Request, res: *httpz.Response) !void {
    _ = try admins.require(context, req, res, .moderator) orelse return;
    const page = try admins.Page.of(req, res) orelse return;
    const conn = try context.app.pool.acquire();
    defer context.app.pool.release(conn);
    const Row = struct { id: i64, title: []const u8, description: ?[]const u8, username: []const u8, display_name: ?[]const u8, avatar: ?[]const u8, tracks: i64, created_at: i64 };
    const rows = try db.all(Row, conn, req.arena, "select p.id, p.title, p.description, " ++ profiles.person("u") ++ ", (select count(*) from playlist_tracks where playlist_id = p.id), extract(epoch from p.created_at)::bigint" ++
        " from playlists p join users u on u.id = p.owner_id where p.id < $1 and " ++ public_playlist ++
        " and (strpos(lower(p.title || ' ' || coalesce(p.description, '')), lower($2)) > 0 or u.username_key = lower($2)) order by p.id desc limit $3", .{ page.before, page.q, page.limit + 1 });
    const cut = page.cut(rows);
    const Item = struct { id: i64, title: []const u8, description: ?[]const u8, owner: admins.Person, tracks: i64, created_at: i64 };
    const items = try req.arena.alloc(Item, cut.rows.len);
    for (cut.rows, items) |row, *item| item.* = .{
        .id = row.id,
        .title = row.title,
        .description = row.description,
        .owner = .{ .username = row.username, .display_name = row.display_name, .avatar = row.avatar },
        .tracks = row.tracks,
        .created_at = row.created_at,
    };
    try res.json(.{ .items = items, .next = cut.next }, .{});
}

fn editPlaylist(context: *RequestContext, req: *httpz.Request, res: *httpz.Response) !void {
    const admin = try admins.require(context, req, res, .moderator) orelse return;
    const body = api.parseBody(struct { title: ?[]const u8 = null, description: ?[]const u8 = null }, req) catch return api.fail(res, .invalid_request, "expected title or description");
    if (body.title == null and body.description == null) return api.fail(res, .invalid_request, "expected title or description");
    const title = if (body.title) |text| profiles.cleanLine(text, playlists.max_title) orelse return api.fail(res, .invalid_request, playlists.title_rule) else null;
    const description = if (body.description) |text| try profiles.cleanBlock(req.arena, text, playlists.max_description) orelse return api.fail(res, .invalid_request, playlists.description_rule) else null;
    const conn = try context.app.pool.acquire();
    defer context.app.pool.release(conn);
    const id = idOf(req);
    if (try conn.exec("update playlists p set title = coalesce($2::text, p.title), description = case when $3::text is null then p.description else nullif($3::text, '') end, updated_at = now()" ++
        " from users u where p.id = $1 and u.id = p.owner_id and " ++ public_playlist, .{ id, title, description }) != 1) return api.fail(res, .not_found, "no such playlist");
    try admins.record(conn, admin, "playlist.edit", try std.fmt.allocPrint(req.arena, "{d}", .{id}), title);
    res.status = 204;
}

fn deletePlaylist(context: *RequestContext, req: *httpz.Request, res: *httpz.Response) !void {
    return remove(context, req, res, "playlist.delete", "no such playlist", "delete from playlists p using users u where p.id = $1 and u.id = p.owner_id and " ++ public_playlist ++
        " returning p.id::text, p.title || ' by ' || u.username");
}

fn listApps(context: *RequestContext, req: *httpz.Request, res: *httpz.Response) !void {
    _ = try admins.require(context, req, res, .moderator) orelse return;
    const page = try admins.Page.of(req, res) orelse return;
    const conn = try context.app.pool.acquire();
    defer context.app.pool.release(conn);
    const Row = struct { id: i64, name: []const u8, username: []const u8, display_name: ?[]const u8, avatar: ?[]const u8, users: i64, created_at: i64 };
    const rows = try db.all(Row, conn, req.arena, "select p.id, p.name, " ++ profiles.person("u") ++ ", (select count(distinct user_id) from tokens where app_id = p.id), extract(epoch from p.created_at)::bigint" ++
        " from apps p join users u on u.id = p.owner_id where p.id < $1 and (strpos(lower(p.name), lower($2)) > 0 or u.username_key = lower($2)) order by p.id desc limit $3", .{ page.before, page.q, page.limit + 1 });
    const cut = page.cut(rows);
    const Item = struct { id: i64, name: []const u8, owner: admins.Person, users: i64, created_at: i64 };
    const items = try req.arena.alloc(Item, cut.rows.len);
    for (cut.rows, items) |row, *item| item.* = .{
        .id = row.id,
        .name = row.name,
        .owner = .{ .username = row.username, .display_name = row.display_name, .avatar = row.avatar },
        .users = row.users,
        .created_at = row.created_at,
    };
    try res.json(.{ .items = items, .next = cut.next }, .{});
}

/// Also ends what it could do for everyone who let it in.
fn deleteApp(context: *RequestContext, req: *httpz.Request, res: *httpz.Response) !void {
    return remove(context, req, res, "app.delete", "no such app", "delete from apps p using users u where p.id = $1 and u.id = p.owner_id returning p.name, 'by ' || u.username");
}
