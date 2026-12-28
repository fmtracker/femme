//! Neighbours, similarity, recommendations and genre pages.
const std = @import("std");
const httpz = @import("httpz");
const api = @import("common.zig");
const db = @import("../db/db.zig");
const profiles = @import("../profiles.zig");
const taste = @import("../taste.zig");
const users = @import("users.zig");
const RequestContext = @import("../app.zig").RequestContext;

pub fn routes(router: anytype) void {
    router.get("/v1/me/neighbours", neighbours, .{});
    router.get("/v1/me/recommendations", recommendations, .{});
    router.get("/v1/users/:username/similarity", similarity, .{});
    router.get("/v1/genres", genres, .{});
    router.get("/v1/genres/:id", genre, .{});
}

fn isPrivate(context: *RequestContext, user_id: i64) !bool {
    const conn = try context.app.pool.acquire();
    defer context.app.pool.release(conn);
    var row = try conn.row("select is_private from users where id = $1", .{user_id}) orelse return true;
    const private = try row.get(bool, 0);
    try row.deinit();
    return private;
}

fn neighbours(context: *RequestContext, req: *httpz.Request, res: *httpz.Response) !void {
    const caller = try context.require(req, res, .private) orelse return;
    const conn = try context.app.pool.acquire();
    defer context.app.pool.release(conn);
    const Row = struct { username: []const u8, display_name: ?[]const u8, avatar: ?[]const u8, shared_taste: f64, shared_artists: [][]const u8, shared_genres: [][]const u8 };
    // Privacy is filtered here too, so turning private takes effect before any refresh.
    const rows = try db.all(Row, conn, req.arena, "select " ++ profiles.person("u") ++
        \\, round(n.score::numeric, 1)::float8,
        \\  array(select a.name from user_artist_taste m join user_artist_taste o using (artist_id) join artists a on a.id = m.artist_id
        \\    where m.user_id = n.user_id and o.user_id = n.neighbour_id order by m.weight * o.weight desc, a.name_key limit 5),
        \\  array(select g.name from user_genre_taste m join user_genre_taste o using (genre_id) join genres g on g.id = m.genre_id
        \\    where m.user_id = n.user_id and o.user_id = n.neighbour_id order by m.weight * o.weight desc, g.name limit 5)
        \\from user_neighbours n
        \\join users u on u.id = n.neighbour_id and not u.is_private
        \\join users me on me.id = n.user_id and not me.is_private
        \\where n.user_id = $1
        \\order by n.score desc, u.username_key
    , .{caller.user_id});
    try res.json(rows, .{});
}

fn similarity(context: *RequestContext, req: *httpz.Request, res: *httpz.Response) !void {
    const caller = try context.require(req, res, .read) orelse return;
    const other = try users.loadVisibleUser(context, req, res) orelse return;
    if (other.is_private or try isPrivate(context, caller.user_id)) return api.fail(res, .not_found, "no such user");
    const conn = try context.app.pool.acquire();
    defer context.app.pool.release(conn);
    const percent = try taste.similarity(conn, req.arena, caller.user_id, other.id);
    try res.json(.{ .username = other.username, .shared_taste = percent }, .{});
}

fn recommendations(context: *RequestContext, req: *httpz.Request, res: *httpz.Response) !void {
    const caller = try context.require(req, res, .private) orelse return;
    const query = try req.query();
    const Kind = enum { artists, tracks };
    const kind = std.meta.stringToEnum(Kind, query.get("kind") orelse "") orelse return api.fail(res, .invalid_request, "kind is artists or tracks");
    const limit = api.intParam(u32, query.get("limit"), 20, 1, 100) catch return api.fail(res, .invalid_request, "limit is 1 to 100");

    const conn = try context.app.pool.acquire();
    defer context.app.pool.release(conn);
    const Ready = struct { ready: bool };
    const ready = (try db.one(Ready, conn, req.arena, "select exists(select 1 from user_genre_taste where user_id = $1)", .{caller.user_id})).?.ready;

    const Row = struct { id: i64, name: []const u8, artist: ?[]const u8, score: f64, because_genres: [][]const u8 };
    const because = "array(select g.name from unnest(r.genre_ids) with ordinality w(id, n) join genres g on g.id = w.id order by w.n)";
    // Heard and loved items are filtered again here: what changed since the last refresh counts.
    const sql: []const u8 = switch (kind) {
        .artists => "select a.id, a.name, null::text, round(r.score::numeric, 4)::float8, " ++ because ++
            " from recommendations r join artists a on a.id = r.item_id where r.user_id = $1 and r.kind = 'artists'" ++
            " and not exists (select 1 from scrobbles s join tracks t on t.id = s.track_id where s.user_id = $1 and t.artist_id = a.id)" ++
            " and a.id not in (select artist_id from (" ++ taste.lovedArtists("$1") ++ ") loved)" ++
            " order by r.score desc, a.id limit $2",
        .tracks => "select t.id, t.title, a.name, round(r.score::numeric, 4)::float8, " ++ because ++
            " from recommendations r join tracks t on t.id = r.item_id join artists a on a.id = t.artist_id where r.user_id = $1 and r.kind = 'tracks'" ++
            " and not exists (select 1 from scrobbles s where s.user_id = $1 and s.track_id = t.id)" ++
            " and not exists (select 1 from loves l where l.user_id = $1 and l.kind = 'tracks' and l.item_id = t.id)" ++
            " order by r.score desc, t.id limit $2",
    };
    const rows: []const Row = if (ready) try db.all(Row, conn, req.arena, sql, .{ caller.user_id, limit }) else &.{};

    const Item = struct { id: i64, name: []const u8, artist: ?[]const u8 };
    const Entry = struct { item: Item, score: f64, because_genres: [][]const u8 };
    const entries = try req.arena.alloc(Entry, rows.len);
    for (rows, entries) |row, *entry| entry.* = .{
        .item = .{ .id = row.id, .name = row.name, .artist = row.artist },
        .score = row.score,
        .because_genres = row.because_genres,
    };
    try res.json(.{ .status = if (ready) "ready" else "not_enough_data", .items = entries }, .{ .emit_null_optional_fields = false });
}

const Named = struct { id: i64, name: []const u8 };

fn genres(context: *RequestContext, req: *httpz.Request, res: *httpz.Response) !void {
    const query = try req.query();
    const limit = api.intParam(u32, query.get("limit"), 50, 1, 200) catch return api.fail(res, .invalid_request, "limit is 1 to 200");
    const offset = api.intParam(u32, query.get("offset"), 0, 0, 1_000_000) catch return api.fail(res, .invalid_request, "offset is 0 or more");
    const q = query.get("q") orelse "";
    if (!std.unicode.utf8ValidateSlice(q) or std.mem.findScalar(u8, q, 0) != null) return api.fail(res, .invalid_request, "q is not text");
    const conn = try context.app.pool.acquire();
    defer context.app.pool.release(conn);
    const found = try db.all(Named, conn, req.arena, "select id, name from genres where position(lower($1) in lower(name)) > 0 or $1 = '' order by name limit $2 offset $3", .{ q, limit, offset });
    try res.json(.{ .genres = found }, .{});
}

fn genre(context: *RequestContext, req: *httpz.Request, res: *httpz.Response) !void {
    const id = std.fmt.parseInt(i64, req.param("id").?, 10) catch return api.fail(res, .not_found, "no such genre");
    const conn = try context.app.pool.acquire();
    defer context.app.pool.release(conn);
    const info = try db.one(Named, conn, req.arena, "select id, name from genres where id = $1", .{id}) orelse
        return api.fail(res, .not_found, "no such genre");
    const Top = struct { id: i64, name: []const u8, plays: i64 };
    const top = try db.all(Top, conn, req.arena,
        \\select a.id, a.name, count(s.id)
        \\from artist_genres ag
        \\join artists a on a.id = ag.artist_id
        \\left join tracks t on t.artist_id = a.id
        \\left join (scrobbles s join users u on u.id = s.user_id and not u.is_private) on s.track_id = t.id
        \\where ag.genre_id = $1
        \\group by a.id, ag.votes order by 3 desc, ag.votes desc, a.name_key limit 20
    , .{id});
    // Cosine between the genres' vote vectors over artists, for those with at least 3 artists in common.
    const Related = struct { id: i64, name: []const u8, score: f64 };
    const related = try db.all(Related, conn, req.arena,
        \\with shared as (
        \\  select b.genre_id, sum(a.votes::float8 * b.votes) as dot from artist_genres a
        \\  join artist_genres b on b.artist_id = a.artist_id and b.genre_id <> a.genre_id
        \\  where a.genre_id = $1 group by b.genre_id having count(*) >= 3),
        \\norms as (
        \\  select genre_id, sqrt(sum(votes::float8 * votes)) as length from artist_genres
        \\  where genre_id = $1 or genre_id in (select genre_id from shared) group by genre_id)
        \\select g.id, g.name, round((s.dot / (n.length * (select length from norms where genre_id = $1)))::numeric, 4)::float8
        \\from shared s join norms n on n.genre_id = s.genre_id join genres g on g.id = s.genre_id
        \\order by 3 desc, g.name limit 10
    , .{id});
    try res.json(.{ .id = info.id, .name = info.name, .top_artists = top, .related = related }, .{});
}
