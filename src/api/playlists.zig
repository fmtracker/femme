//! Playlists: tracks in an order, kept by one user and whoever joined through an invitation.
//!
//! A playlist of a private user shows to that user only. One marked private shows to its members too.
//! A private user cannot change the playlists of others, who may not know there is one.
const std = @import("std");
const httpz = @import("httpz");
const pg = @import("pg");
const api = @import("common.zig");
const auth = @import("../auth.zig");
const corrections = @import("../corrections.zig");
const db = @import("../db/db.zig");
const profiles = @import("../profiles.zig");
const users = @import("users.zig");
const RequestContext = @import("../app.zig").RequestContext;

pub fn routes(router: anytype) void {
    router.get("/v1/users/:username/playlists", ofUser, .{});
    router.get("/v1/me/playlists", mine, .{});
    router.post("/v1/me/playlists", create, .{});
    router.get("/v1/playlists/:id", show, .{});
    router.patch("/v1/playlists/:id", update, .{});
    router.delete("/v1/playlists/:id", delete, .{});
    router.put("/v1/playlists/:id/tracks/:track", addTrack, .{});
    router.patch("/v1/playlists/:id/tracks/:track", moveTrack, .{});
    router.delete("/v1/playlists/:id/tracks/:track", removeTrack, .{});
    router.post("/v1/playlists/:id/invite", invite, .{});
    router.delete("/v1/playlists/:id/invite", closeInvite, .{});
    router.post("/v1/playlists/:id/members", join, .{});
    router.delete("/v1/playlists/:id/members/:username", removeMember, .{});
}

pub const max_title = 100;
pub const max_description = 1000;

const Person = struct { username: []const u8, display_name: ?[]const u8, avatar: ?[]const u8 };

const isMember = "exists(select 1 from playlist_members m where m.playlist_id = p.id and m.user_id = $1::bigint)";
/// Whether `$1` may see the playlist `p` of the user `u`.
const visible = "(p.owner_id = $1::bigint or (not u.is_private and (not p.is_private or " ++ isMember ++ ")))";

const Listed = struct {
    id: i64,
    title: []const u8,
    description: ?[]const u8,
    is_private: bool,
    owner: Person,
    tracks: i64,
    /// Up to four of its artists, for a picture.
    artists: []i64,
    updated_at: i64,
    /// Whether it has the track that was asked about.
    has: ?bool,
};

/// `where` may use `$2`; `$3` is the track to look for.
fn listed(conn: *pg.Conn, arena: std.mem.Allocator, comptime where: []const u8, args: anytype) ![]const Listed {
    const Row = struct {
        id: i64,
        title: []const u8,
        description: ?[]const u8,
        is_private: bool,
        username: []const u8,
        display_name: ?[]const u8,
        avatar: ?[]const u8,
        tracks: i64,
        artists: []i64,
        updated_at: i64,
        has: bool,
    };
    const rows = try db.all(Row, conn, arena, "select p.id, p.title, p.description, p.is_private, " ++ profiles.person("u") ++
        ", (select count(*) from playlist_tracks x where x.playlist_id = p.id)," ++
        " array(select t.artist_id from playlist_tracks x join tracks t on t.id = x.track_id where x.playlist_id = p.id group by t.artist_id order by min(x.position) limit 4)," ++
        " extract(epoch from p.updated_at)::bigint, exists(select 1 from playlist_tracks x where x.playlist_id = p.id and x.track_id = $3::bigint)" ++
        " from playlists p join users u on u.id = p.owner_id where " ++ visible ++ " and " ++ where ++ " order by p.updated_at desc, p.id desc", args);
    const items = try arena.alloc(Listed, rows.len);
    for (rows, items) |row, *item| item.* = .{
        .id = row.id,
        .title = row.title,
        .description = row.description,
        .is_private = row.is_private,
        .owner = .{ .username = row.username, .display_name = row.display_name, .avatar = row.avatar },
        .tracks = row.tracks,
        .artists = row.artists,
        .updated_at = row.updated_at,
        .has = if (args[2] == null) null else row.has,
    };
    return items;
}

const kept_by = "(p.owner_id = $2::bigint or exists(select 1 from playlist_members k where k.playlist_id = p.id and k.user_id = $2::bigint))";

/// Their own and those they joined, as far as the caller may see them.
fn ofUser(context: *RequestContext, req: *httpz.Request, res: *httpz.Response) !void {
    const user = try users.loadVisibleUser(context, req, res) orelse return;
    const viewer = users.viewer(try context.identify(req, "Bearer"));
    const conn = try context.app.pool.acquire();
    defer context.app.pool.release(conn);
    try res.json(.{ .items = try listed(conn, req.arena, kept_by, .{ viewer, user.id, @as(?i64, null) }) }, .{});
}

/// The playlists the caller may change, and with `track` whether each has it.
fn mine(context: *RequestContext, req: *httpz.Request, res: *httpz.Response) !void {
    const caller = try context.require(req, res, .private) orelse return;
    const track: ?i64 = if ((try req.query()).get("track")) |text| std.fmt.parseInt(i64, text, 10) catch return api.fail(res, .invalid_request, "track is a number") else null;
    const conn = try context.app.pool.acquire();
    defer context.app.pool.release(conn);
    const can_change = kept_by ++ " and (p.owner_id = $2::bigint or not (select is_private from users where id = $2::bigint))";
    try res.json(.{ .items = try listed(conn, req.arena, can_change, .{ @as(?i64, caller.user_id), caller.user_id, track }) }, .{});
}

pub const title_rule = "a title is 1 to 100 characters, without hidden ones";
pub const description_rule = "a description is at most 1000 characters";

fn create(context: *RequestContext, req: *httpz.Request, res: *httpz.Response) !void {
    const caller = try context.require(req, res, .session) orelse return;
    const values = context.app.values();
    if (!values.playlists) return api.turnedOff(res, "new playlists");
    const body = api.parseBody(struct { title: []const u8, description: []const u8 = "", is_private: bool = false }, req) catch
        return api.fail(res, .invalid_request, "expected title, and optionally description and is_private");
    const title = profiles.cleanLine(body.title, max_title) orelse return api.fail(res, .invalid_request, title_rule);
    const description = try profiles.cleanBlock(req.arena, body.description, max_description) orelse return api.fail(res, .invalid_request, description_rule);
    const conn = try context.app.pool.acquire();
    defer context.app.pool.release(conn);
    const Created = struct { id: i64 };
    const created = try db.one(Created, conn, req.arena, "insert into playlists (owner_id, title, description, is_private) select $1, $2, nullif($3::text, ''), $4" ++
        " where (select count(*) from playlists where owner_id = $1) < $5 returning id", .{ caller.user_id, title, description, body.is_private, @as(i64, values.playlists_per_user) }) orelse
        return api.failWith(res, .conflict, "you can have at most {d} playlists", .{values.playlists_per_user});
    res.status = 201;
    try res.json(.{ .id = created.id }, .{});
}

const Role = enum { owner, member };

const Playlist = struct {
    id: i64,
    owner_id: i64,
    title: []const u8,
    description: ?[]const u8,
    is_private: bool,
    username: []const u8,
    display_name: ?[]const u8,
    avatar: ?[]const u8,
    invite: ?[]const u8,
    created_at: i64,
    updated_at: i64,
    member: bool,

    fn role(playlist: Playlist, viewer: ?i64) ?Role {
        if (viewer == playlist.owner_id) return .owner;
        return if (playlist.member) .member else null;
    }
};

/// The `:id` of the route as `viewer` may see it. An invitation also shows a private playlist.
fn find(conn: *pg.Conn, req: *httpz.Request, viewer: ?i64, key: ?[]const u8) !?Playlist {
    const id = std.fmt.parseInt(i64, req.param("id").?, 10) catch return null;
    // Bytes the database would reject are not a key.
    const known_key = if (key) |text| (if (auth.parseSecret(text) != null) text else null) else null;
    return db.one(Playlist, conn, req.arena, "select p.id, p.owner_id, p.title, p.description, p.is_private, " ++ profiles.person("u") ++
        ", p.invite, extract(epoch from p.created_at)::bigint, extract(epoch from p.updated_at)::bigint, " ++ isMember ++
        " from playlists p join users u on u.id = p.owner_id where p.id = $2 and (" ++ visible ++ " or (not u.is_private and p.invite = $3::text))", .{ viewer, id, known_key });
}

fn show(context: *RequestContext, req: *httpz.Request, res: *httpz.Response) !void {
    const viewer = users.viewer(try context.identify(req, "Bearer"));
    const conn = try context.app.pool.acquire();
    defer context.app.pool.release(conn);
    const playlist = try find(conn, req, viewer, (try req.query()).get("invite")) orelse return api.fail(res, .not_found, "no such playlist");
    const members = try db.all(Person, conn, req.arena, "select " ++ profiles.person("u") ++ " from playlist_members m join users u on u.id = m.user_id" ++
        " where m.playlist_id = $1 and (not u.is_private or u.id = $2::bigint) order by m.joined_at, u.id", .{ playlist.id, viewer });
    const Row = struct {
        id: i64,
        title: []const u8,
        duration_ms: ?i32,
        artist_id: i64,
        artist: []const u8,
        added_at: i64,
        username: ?[]const u8,
        display_name: ?[]const u8,
        avatar: ?[]const u8,
    };
    const rows = try db.all(Row, conn, req.arena, "select t.id, t.title, t.duration_ms, a.id, a.name, extract(epoch from x.added_at)::bigint, " ++ profiles.person("u") ++
        " from playlist_tracks x join tracks t on t.id = x.track_id join artists a on a.id = t.artist_id" ++
        " left join users u on u.id = x.added_by and (not u.is_private or u.id = $2::bigint)" ++
        " where x.playlist_id = $1 order by x.position, x.track_id", .{ playlist.id, viewer });
    const Entry = struct {
        id: i64,
        title: []const u8,
        artist: struct { id: i64, name: []const u8 },
        duration_ms: ?i32,
        added_at: i64,
        added_by: ?Person,
    };
    const tracks = try req.arena.alloc(Entry, rows.len);
    for (rows, tracks) |row, *entry| entry.* = .{
        .id = row.id,
        .title = row.title,
        .artist = .{ .id = row.artist_id, .name = row.artist },
        .duration_ms = row.duration_ms,
        .added_at = row.added_at,
        .added_by = if (row.username) |username| .{ .username = username, .display_name = row.display_name, .avatar = row.avatar } else null,
    };
    const role = playlist.role(viewer);
    try res.json(.{
        .id = playlist.id,
        .title = playlist.title,
        .description = playlist.description,
        .is_private = playlist.is_private,
        .owner = Person{ .username = playlist.username, .display_name = playlist.display_name, .avatar = playlist.avatar },
        .members = members,
        .your_role = role,
        .invite = if (role == .owner) playlist.invite else null,
        .created_at = playlist.created_at,
        .updated_at = playlist.updated_at,
        .tracks = tracks,
    }, .{});
}

/// Locks the playlist of the route in the caller's transaction, for someone who may change it, or
/// everything about it as its owner. Without one, this ends the transaction and answers the request.
fn hold(conn: *pg.Conn, req: *httpz.Request, res: *httpz.Response, caller: auth.Identity, needed: Role) !?Playlist {
    const id = std.fmt.parseInt(i64, req.param("id").?, 10) catch 0;
    _ = try conn.exec("select 1 from playlists where id = $1 for update", .{id});
    const playlist = try find(conn, req, caller.user_id, null) orelse {
        try refuse(conn, res, .not_found, "no such playlist");
        return null;
    };
    const role = playlist.role(caller.user_id) orelse {
        try refuse(conn, res, .forbidden, "this is somebody else's playlist");
        return null;
    };
    if (role == .owner) return playlist;
    if (needed == .owner) {
        try refuse(conn, res, .forbidden, "only the owner may do that");
        return null;
    }
    const Caller = struct { is_private: bool };
    const member = try db.one(Caller, conn, req.arena, "select is_private from users where id = $1", .{caller.user_id});
    if (member == null or member.?.is_private) {
        try refuse(conn, res, .forbidden, private_rule);
        return null;
    }
    return playlist;
}

const private_rule = "a private profile cannot take part in the playlists of others, who would not see it";

fn refuse(conn: *pg.Conn, res: *httpz.Response, code: api.Code, message: []const u8) !void {
    try conn.rollback();
    try api.fail(res, code, message);
}

fn changed(conn: *pg.Conn, res: *httpz.Response, id: i64) !void {
    _ = try conn.exec("update playlists set updated_at = now() where id = $1", .{id});
    try conn.commit();
    res.status = 204;
}

fn update(context: *RequestContext, req: *httpz.Request, res: *httpz.Response) !void {
    const caller = try context.require(req, res, .session) orelse return;
    const expected = "expected title, description or is_private";
    const body = api.parseBody(struct { title: ?[]const u8 = null, description: ?[]const u8 = null, is_private: ?bool = null }, req) catch return api.fail(res, .invalid_request, expected);
    if (body.title == null and body.description == null and body.is_private == null) return api.fail(res, .invalid_request, expected);
    const title = if (body.title) |text| profiles.cleanLine(text, max_title) orelse return api.fail(res, .invalid_request, title_rule) else null;
    // Empty for none.
    const description = if (body.description) |text| try profiles.cleanBlock(req.arena, text, max_description) orelse return api.fail(res, .invalid_request, description_rule) else null;
    const conn = try context.app.pool.acquire();
    defer context.app.pool.release(conn);
    try conn.begin();
    errdefer db.rollback(conn);
    const playlist = try hold(conn, req, res, caller, .owner) orelse return;
    _ = try conn.exec("update playlists set title = coalesce($2, title), is_private = coalesce($3, is_private)," ++
        " description = case when $4::text is null then description else nullif($4::text, '') end where id = $1", .{ playlist.id, title, body.is_private, description });
    try changed(conn, res, playlist.id);
}

fn delete(context: *RequestContext, req: *httpz.Request, res: *httpz.Response) !void {
    const caller = try context.require(req, res, .session) orelse return;
    const conn = try context.app.pool.acquire();
    defer context.app.pool.release(conn);
    try conn.begin();
    errdefer db.rollback(conn);
    const playlist = try hold(conn, req, res, caller, .owner) orelse return;
    _ = try conn.exec("delete from playlists where id = $1", .{playlist.id});
    try conn.commit();
    res.status = 204;
}

fn trackParam(req: *httpz.Request) i64 {
    // No track has the id 0.
    return std.fmt.parseInt(i64, req.param("track").?, 10) catch 0;
}

/// At the end. One that is there already stays where it is.
fn addTrack(context: *RequestContext, req: *httpz.Request, res: *httpz.Response) !void {
    const caller = try context.require(req, res, .session) orelse return;
    const track = trackParam(req);
    const conn = try context.app.pool.acquire();
    defer context.app.pool.release(conn);
    try conn.begin();
    errdefer db.rollback(conn);
    // The artist before the playlist, as when artists are joined.
    const known = try corrections.holdItem(conn, .tracks, track);
    const playlist = try hold(conn, req, res, caller, .member) orelse return;
    if (!known) return refuse(conn, res, .not_found, "no such track");
    const State = struct { has: bool, total: i64 };
    const state = (try db.one(State, conn, req.arena, "select coalesce(bool_or(track_id = $2), false), count(*) from playlist_tracks where playlist_id = $1", .{ playlist.id, track })).?;
    if (state.has) {
        try conn.rollback();
        res.status = 204;
        return;
    }
    const most = context.app.values().playlist_tracks;
    if (state.total >= most) return refuse(conn, res, .conflict, try std.fmt.allocPrint(res.arena, "a playlist holds at most {d} tracks", .{most}));
    _ = try conn.exec("insert into playlist_tracks (playlist_id, track_id, added_by, position)" ++
        " select $1, $2, $3, coalesce(max(position), 0) + 1 from playlist_tracks where playlist_id = $1", .{ playlist.id, track, caller.user_id });
    try changed(conn, res, playlist.id);
}

fn moveTrack(context: *RequestContext, req: *httpz.Request, res: *httpz.Response) !void {
    const caller = try context.require(req, res, .session) orelse return;
    const body = api.parseBody(struct { position: i64 }, req) catch return api.fail(res, .invalid_request, "expected position");
    if (body.position < 1) return api.fail(res, .invalid_request, "positions start at 1");
    const conn = try context.app.pool.acquire();
    defer context.app.pool.release(conn);
    try conn.begin();
    errdefer db.rollback(conn);
    const playlist = try hold(conn, req, res, caller, .member) orelse return;
    const track = trackParam(req);
    if (try conn.exec("update playlist_tracks set position = position where playlist_id = $1 and track_id = $2", .{ playlist.id, track }) != 1)
        return refuse(conn, res, .not_found, "that track is not in the playlist");
    // Past the end is the end.
    _ = try conn.exec(
        \\with others as (select track_id, row_number() over (order by position, track_id) as n from playlist_tracks where playlist_id = $1 and track_id <> $2),
        \\places as (select track_id, case when n < $3 then n else n + 1 end as n from others
        \\  union all select $2::bigint, least($3::bigint, (select count(*) + 1 from others)))
        \\update playlist_tracks x set position = p.n from places p where x.playlist_id = $1 and x.track_id = p.track_id and x.position <> p.n
    , .{ playlist.id, track, body.position });
    try changed(conn, res, playlist.id);
}

fn removeTrack(context: *RequestContext, req: *httpz.Request, res: *httpz.Response) !void {
    const caller = try context.require(req, res, .session) orelse return;
    const conn = try context.app.pool.acquire();
    defer context.app.pool.release(conn);
    try conn.begin();
    errdefer db.rollback(conn);
    const playlist = try hold(conn, req, res, caller, .member) orelse return;
    if (try conn.exec("delete from playlist_tracks where playlist_id = $1 and track_id = $2", .{ playlist.id, trackParam(req) }) != 1)
        return refuse(conn, res, .not_found, "that track is not in the playlist");
    try changed(conn, res, playlist.id);
}

/// A new invitation, which ends the one before.
fn invite(context: *RequestContext, req: *httpz.Request, res: *httpz.Response) !void {
    const caller = try context.require(req, res, .session) orelse return;
    const key = std.fmt.bytesToHex(try auth.newSecret(context.app.io), .lower);
    if (!try setInvite(context, req, res, caller, &key)) return;
    res.status = 201;
    try res.json(.{ .invite = &key }, .{});
}

/// Whoever joined stays.
fn closeInvite(context: *RequestContext, req: *httpz.Request, res: *httpz.Response) !void {
    const caller = try context.require(req, res, .session) orelse return;
    if (try setInvite(context, req, res, caller, null)) res.status = 204;
}

fn setInvite(context: *RequestContext, req: *httpz.Request, res: *httpz.Response, caller: auth.Identity, key: ?[]const u8) !bool {
    const conn = try context.app.pool.acquire();
    defer context.app.pool.release(conn);
    try conn.begin();
    errdefer db.rollback(conn);
    const playlist = try hold(conn, req, res, caller, .owner) orelse return false;
    _ = try conn.exec("update playlists set invite = $2 where id = $1", .{ playlist.id, key });
    try conn.commit();
    return true;
}

fn join(context: *RequestContext, req: *httpz.Request, res: *httpz.Response) !void {
    const caller = try context.require(req, res, .session) orelse return;
    const body = api.parseBody(struct { invite: []const u8 }, req) catch return api.fail(res, .invalid_request, "expected invite");
    const conn = try context.app.pool.acquire();
    defer context.app.pool.release(conn);
    try conn.begin();
    errdefer db.rollback(conn);
    const id = std.fmt.parseInt(i64, req.param("id").?, 10) catch 0;
    _ = try conn.exec("select 1 from playlists where id = $1 for update", .{id});
    const playlist = try find(conn, req, caller.user_id, body.invite) orelse return refuse(conn, res, .not_found, "this invitation does not work any more");
    if (playlist.role(caller.user_id) != null) {
        try conn.rollback();
        res.status = 204;
        return;
    }
    // A public playlist is found without the right key too.
    if (playlist.invite == null or !std.mem.eql(u8, playlist.invite.?, body.invite)) return refuse(conn, res, .not_found, "this invitation does not work any more");
    const State = struct { is_private: bool, members: i64 };
    const state = try db.one(State, conn, req.arena, "select is_private, (select count(*) from playlist_members where playlist_id = $2) from users where id = $1", .{ caller.user_id, playlist.id }) orelse
        return refuse(conn, res, .unauthorized, "account no longer exists");
    if (state.is_private) return refuse(conn, res, .forbidden, private_rule);
    const most = context.app.values().playlist_members;
    if (state.members >= most) return refuse(conn, res, .conflict, try std.fmt.allocPrint(res.arena, "a playlist has at most {d} members", .{most}));
    _ = try conn.exec("insert into playlist_members (playlist_id, user_id) values ($1, $2)", .{ playlist.id, caller.user_id });
    try conn.commit();
    res.status = 204;
}

/// The owner removes anyone, and a member only themselves. What they added stays.
fn removeMember(context: *RequestContext, req: *httpz.Request, res: *httpz.Response) !void {
    const caller = try context.require(req, res, .session) orelse return;
    const conn = try context.app.pool.acquire();
    defer context.app.pool.release(conn);
    const playlist = try find(conn, req, caller.user_id, null) orelse return api.fail(res, .not_found, "no such playlist");
    const name = req.param("username").?;
    const User = struct { id: i64, is_private: bool };
    const user = if (auth.validUsername(name)) try db.one(User, conn, req.arena, "select u.id, u.is_private from playlist_members m join users u on u.id = m.user_id where m.playlist_id = $1 and u.username_key = lower($2)", .{ playlist.id, name }) else null;
    const leaves = user != null and user.?.id == caller.user_id;
    if (!leaves and playlist.owner_id != caller.user_id) return api.fail(res, .forbidden, "only the owner may do that");
    if (user == null or (user.?.is_private and !leaves)) return api.fail(res, .not_found, "no such member");
    _ = try conn.exec("delete from playlist_members where playlist_id = $1 and user_id = $2", .{ playlist.id, user.?.id });
    res.status = 204;
}
