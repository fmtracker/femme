//! Following other users: who follows whom, and what the followed ones play.
const std = @import("std");
const httpz = @import("httpz");
const api = @import("common.zig");
const auth = @import("../auth.zig");
const db = @import("../db/db.zig");
const live = @import("../live.zig");
const profiles = @import("../profiles.zig");
const users = @import("users.zig");
const RequestContext = @import("../app.zig").RequestContext;

pub fn routes(router: anytype) void {
    router.put("/v1/me/following/:username", follow, .{});
    router.delete("/v1/me/following/:username", unfollow, .{});
    router.get("/v1/me/following/activity", activity, .{});
    router.get("/v1/users/:username/followers", list(.followers), .{});
    router.get("/v1/users/:username/following", list(.following), .{});
}

fn follow(context: *RequestContext, req: *httpz.Request, res: *httpz.Response) !void {
    const caller = try context.require(req, res, .session) orelse return;
    const user = try users.loadVisibleUser(context, req, res) orelse return;
    if (user.id == caller.user_id) return api.fail(res, .invalid_request, "you cannot follow yourself");
    const conn = try context.app.pool.acquire();
    defer context.app.pool.release(conn);
    if (try auth.hit(conn, try std.fmt.allocPrint(req.arena, "follow:{d}", .{caller.user_id}), 60 * 60) > context.app.values().follows_per_hour)
        return api.fail(res, .rate_limited, "too many follows, try again later");
    const State = struct { known: bool, total: i64 };
    const state = (try db.one(State, conn, req.arena, "select coalesce(bool_or(followed_id = $2), false), count(*) from follows where follower_id = $1", .{ caller.user_id, user.id })).?;
    if (!state.known) {
        const most = context.app.values().following;
        if (state.total >= most) return api.failWith(res, .conflict, "you can follow at most {d} people", .{most});
        _ = try conn.exec("insert into follows (follower_id, followed_id) values ($1, $2) on conflict do nothing", .{ caller.user_id, user.id });
    }
    res.status = 204;
}

/// The answer is always the same, so it does not tell whether a private user is there.
fn unfollow(context: *RequestContext, req: *httpz.Request, res: *httpz.Response) !void {
    const caller = try context.require(req, res, .session) orelse return;
    const name = req.param("username").?;
    if (auth.validUsername(name)) _ = try context.app.pool.exec("delete from follows where follower_id = $1 and followed_id = (select id from users where username_key = lower($2))", .{ caller.user_id, name });
    res.status = 204;
}

const Side = enum { followers, following };

/// Latest first. Private users are left out, except the caller.
fn list(comptime side: Side) fn (*RequestContext, *httpz.Request, *httpz.Response) anyerror!void {
    const of, const other = if (side == .followers) .{ "followed_id", "follower_id" } else .{ "follower_id", "followed_id" };
    return struct {
        fn handle(context: *RequestContext, req: *httpz.Request, res: *httpz.Response) anyerror!void {
            const user = try users.loadVisibleUser(context, req, res) orelse return;
            const query = try req.query();
            const limit = api.intParam(u32, query.get("limit"), 50, 1, 200) catch return api.fail(res, .invalid_request, "limit is 1 to 200");
            const before = api.intParam(i64, query.get("before"), std.math.maxInt(i64), 1, std.math.maxInt(i64)) catch return api.fail(res, .invalid_request, "invalid cursor");
            const viewer = users.viewer(try context.identify(req, "Bearer"));
            const conn = try context.app.pool.acquire();
            defer context.app.pool.release(conn);
            const Row = struct { id: i64, username: []const u8, display_name: ?[]const u8, avatar: ?[]const u8, followed_at: i64 };
            // One extra row tells whether another page exists.
            var rows = try db.all(Row, conn, req.arena, "select f.id, " ++ profiles.person("u") ++ ", extract(epoch from f.created_at)::bigint from follows f join users u on u.id = f." ++ other ++
                " where f." ++ of ++ " = $1 and (not u.is_private or u.id = $2::bigint) and f.id < $3 order by f.id desc limit $4", .{ user.id, viewer, before, limit + 1 });
            var next: ?i64 = null;
            if (rows.len > limit) {
                rows = rows[0..limit];
                next = rows[rows.len - 1].id;
            }
            const Item = struct { username: []const u8, display_name: ?[]const u8, avatar: ?[]const u8, followed_at: i64 };
            const items = try req.arena.alloc(Item, rows.len);
            for (rows, items) |row, *item| item.* = .{ .username = row.username, .display_name = row.display_name, .avatar = row.avatar, .followed_at = row.followed_at };
            try res.json(.{ .items = items, .next = next }, .{});
        }
    }.handle;
}

/// Whoever plays something now comes first, then by the last play.
fn activity(context: *RequestContext, req: *httpz.Request, res: *httpz.Response) !void {
    const caller = try context.require(req, res, .private) orelse return;
    const limit = api.intParam(u32, (try req.query()).get("limit"), 20, 1, 100) catch return api.fail(res, .invalid_request, "limit is 1 to 100");
    const conn = try context.app.pool.acquire();
    defer context.app.pool.release(conn);
    const Row = struct {
        id: i64,
        username: []const u8,
        display_name: ?[]const u8,
        avatar: ?[]const u8,
        artist_id: ?i64,
        artist: ?[]const u8,
        track_id: ?i64,
        title: ?[]const u8,
        album_id: ?i64,
        album: ?[]const u8,
        listened_at: ?i64,
    };
    const rows = try db.all(Row, conn, req.arena, "select u.id, " ++ profiles.person("u") ++
        \\, a.id, a.name, t.id, t.title, al.id, al.title, extract(epoch from s.listened_at)::bigint
        \\from follows f join users u on u.id = f.followed_id and not u.is_private
        \\left join now_playing n on n.user_id = u.id and n.expires_at > now() and not u.widget_hidden
        \\left join lateral (select track_id, album_id, listened_at from scrobbles where user_id = u.id order by listened_at desc, id desc limit 1) s on true
        \\left join tracks t on t.id = s.track_id left join artists a on a.id = t.artist_id left join albums al on al.id = s.album_id
        \\where f.follower_id = $1
        \\order by n.user_id is null, coalesce(n.started_at, s.listened_at) desc nulls last, u.username_key limit $2
    , .{ caller.user_id, limit });
    const ids = try req.arena.alloc(i64, rows.len);
    for (rows, ids) |row, *id| id.* = row.id;
    const playing = try live.current(conn, req.arena, ids);

    const Named = struct { id: i64, name: []const u8 };
    const Titled = struct { id: i64, title: []const u8 };
    const Item = struct {
        username: []const u8,
        display_name: ?[]const u8,
        avatar: ?[]const u8,
        now_playing: ?live.NowPlaying,
        last_play: ?struct { artist: Named, track: Titled, album: ?Titled, listened_at: i64 },
    };
    const items = try req.arena.alloc(Item, rows.len);
    for (rows, items) |row, *item| item.* = .{
        .username = row.username,
        .display_name = row.display_name,
        .avatar = row.avatar,
        .now_playing = for (playing) |one| {
            if (one.user_id == row.id) break one.seenBy(false);
        } else null,
        .last_play = if (row.track_id) |track_id| .{
            .artist = .{ .id = row.artist_id.?, .name = row.artist.? },
            .track = .{ .id = track_id, .title = row.title.? },
            .album = if (row.album_id) |id| .{ .id = id, .title = row.album.? } else null,
            .listened_at = row.listened_at.?,
        } else null,
    };
    try res.json(.{ .items = items }, .{});
}
