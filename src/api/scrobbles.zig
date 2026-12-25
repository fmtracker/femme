//! Native scrobbling and history.
const std = @import("std");
const httpz = @import("httpz");
const api = @import("common.zig");
const covers = @import("../covers.zig");
const db = @import("../db/db.zig");
const scrobbles = @import("../scrobbles.zig");
const stats = @import("../stats.zig");
const users = @import("users.zig");
const RequestContext = @import("../app.zig").RequestContext;

pub fn routes(router: anytype) void {
    router.post("/v1/scrobbles", submit, .{});
    router.delete("/v1/scrobbles/:id", delete, .{});
    router.put("/v1/now-playing", setNowPlaying, .{});
    router.delete("/v1/now-playing", clearNowPlaying, .{});
    router.get("/v1/users/:username/scrobbles", history, .{});
}

/// A play as sent by a client. The scrobble rule is ours to choose, so it is not a field here.
const Item = struct {
    artist: []const u8,
    title: []const u8,
    album: ?[]const u8 = null,
    album_artist: ?[]const u8 = null,
    recording_mbid: ?[]const u8 = null,
    listened_at: i64,
    duration_ms: ?i64 = null,
    played_ms: ?i64 = null,
    client: ?[]const u8 = null,
    /// A base64 image for the user's own plays of this track.
    cover: ?[]const u8 = null,

    fn submission(item: Item) scrobbles.Submission {
        return .{
            .artist = item.artist,
            .title = item.title,
            .album = item.album,
            .album_artist = item.album_artist,
            .recording_mbid = item.recording_mbid,
            .listened_at = item.listened_at,
            .duration_ms = scrobbles.validDuration(item.duration_ms),
            .played_ms = scrobbles.validDuration(item.played_ms),
            .client = item.client,
        };
    }
};

fn submit(context: *RequestContext, req: *httpz.Request, res: *httpz.Response) !void {
    const caller = try context.require(req, res, .scrobble) orelse return;
    const body = api.parseBody(struct { scrobbles: []const Item }, req) catch
        return api.fail(res, .invalid_request, "expected {\"scrobbles\":[...]}, each with artist, title and listened_at");
    if (body.scrobbles.len == 0 or body.scrobbles.len > 1000) return api.fail(res, .invalid_request, "send 1 to 1000 scrobbles");

    const items = try req.arena.alloc(scrobbles.Submission, body.scrobbles.len);
    for (body.scrobbles, items) |item, *out| out.* = item.submission();
    const results = try scrobbles.submit(context.app, req.arena, caller.user_id, .native, items);

    var accepted: usize = 0;
    var duplicates: usize = 0;
    for (results) |result| switch (result) {
        .accepted => accepted += 1,
        .duplicate => duplicates += 1,
        else => {},
    };
    // A bad cover never costs the play it came with.
    var refused: usize = 0;
    for (body.scrobbles, results) |item, result| if (item.cover) |cover| {
        const stored = (result == .accepted or result == .duplicate) and
            try covers.setEncoded(context.app, req.arena, caller.user_id, item.artist, item.title, cover) == .stored;
        if (!stored) refused += 1;
    };
    try res.json(.{ .accepted = accepted, .duplicates = duplicates, .ignored = results.len - accepted - duplicates, .results = results, .covers_refused = refused }, .{});
}

fn setNowPlaying(context: *RequestContext, req: *httpz.Request, res: *httpz.Response) !void {
    const caller = try context.require(req, res, .scrobble) orelse return;
    const Playing = struct {
        artist: []const u8,
        title: []const u8,
        album: ?[]const u8 = null,
        album_artist: ?[]const u8 = null,
        recording_mbid: ?[]const u8 = null,
        duration_ms: ?i64 = null,
        client: ?[]const u8 = null,
        cover: ?[]const u8 = null,
    };
    const body = api.parseBody(Playing, req) catch return api.fail(res, .invalid_request, "expected artist and title");
    scrobbles.setNowPlaying(context.app, caller.user_id, .{
        .artist = body.artist,
        .title = body.title,
        .album = body.album,
        .album_artist = body.album_artist,
        .recording_mbid = body.recording_mbid,
        .listened_at = 0,
        .duration_ms = scrobbles.validDuration(body.duration_ms),
        .client = body.client,
    }) catch |err| switch (err) {
        error.BadArtist, error.BadTrack => return api.fail(res, .invalid_request, "artist and title must be 1 to 800 bytes of text"),
        else => return err,
    };
    if (body.cover) |cover| _ = try covers.setEncoded(context.app, req.arena, caller.user_id, body.artist, body.title, cover);
    res.status = 204;
}

fn clearNowPlaying(context: *RequestContext, req: *httpz.Request, res: *httpz.Response) !void {
    const caller = try context.require(req, res, .scrobble) orelse return;
    try scrobbles.clearNowPlaying(context.app, caller.user_id);
    res.status = 204;
}

fn delete(context: *RequestContext, req: *httpz.Request, res: *httpz.Response) !void {
    const caller = try context.require(req, res, .session) orelse return;
    const id = std.fmt.parseInt(i64, req.param("id").?, 10) catch return api.fail(res, .not_found, "no such scrobble");

    const conn = try context.app.pool.acquire();
    defer context.app.pool.release(conn);
    try conn.begin();
    errdefer db.rollback(conn);
    // Same order as submit: the user row first.
    _ = try conn.exec("update users set taste_dirty = true where id = $1", .{caller.user_id});
    if (try conn.exec("delete from scrobbles where id = $1 and user_id = $2", .{ id, caller.user_id }) != 1) {
        try conn.rollback();
        return api.fail(res, .not_found, "no such scrobble");
    }
    try conn.commit();
    res.status = 204;
}

/// Where a page of history or loves ends: `<time in microseconds>_<id>`.
pub const Cursor = struct {
    listened_at: i64,
    id: i64,

    pub fn parse(text: []const u8) !Cursor {
        const split = std.mem.findScalar(u8, text, '_') orelse return error.InvalidRequest;
        const listened_at = try std.fmt.parseInt(i64, text[0..split], 10);
        if (@abs(listened_at) > api.max_unix_seconds * std.time.us_per_s) return error.InvalidRequest;
        return .{ .listened_at = listened_at, .id = try std.fmt.parseInt(i64, text[split + 1 ..], 10) };
    }
};

fn history(context: *RequestContext, req: *httpz.Request, res: *httpz.Response) !void {
    const user = try users.loadVisibleUser(context, req, res) orelse return;
    const query = try req.query();
    const limit = api.intParam(u32, query.get("limit"), 50, 1, 200) catch return api.fail(res, .invalid_request, "limit is 1 to 200");
    const from = api.timeParam(query.get("from")) catch return api.fail(res, .invalid_request, "from is a Unix time in seconds");
    const to = api.timeParam(query.get("to")) catch return api.fail(res, .invalid_request, "to is a Unix time in seconds");
    const before: ?Cursor = if (query.get("before")) |text| Cursor.parse(text) catch return api.fail(res, .invalid_request, "invalid cursor") else null;

    const Row = struct {
        id: i64,
        micros: i64,
        artist_id: i64,
        artist: []const u8,
        track_id: i64,
        title: []const u8,
        album_id: ?i64,
        album: ?[]const u8,
        client: ?[]const u8,
        source: []const u8,
        loved: bool,
        cover: ?[]const u8,
    };
    const conn = try context.app.pool.acquire();
    defer context.app.pool.release(conn);
    // One extra row tells whether another page exists.
    var rows = try db.all(Row, conn, req.arena,
        \\select s.id, s.listened_at, a.id, a.name, t.id, t.title, al.id, al.title, s.client, s.source,
        \\  exists(select 1 from loves l where l.user_id = s.user_id and l.kind = 'tracks' and l.item_id = s.track_id),
        \\  (select '/v1/art/covers/' || c.key from covers c where c.user_id = s.user_id and c.track_id = s.track_id)
        \\from scrobbles s
        \\join tracks t on t.id = s.track_id
        \\join artists a on a.id = t.artist_id
        \\left join albums al on al.id = s.album_id
        \\where
    ++ stats.in_range ++
        \\ and ($4::timestamptz is null or (s.listened_at, s.id) < ($4::timestamptz, $5::bigint))
        \\order by s.listened_at desc, s.id desc
        \\limit $6
    , .{ user.id, from, to, if (before) |c| c.listened_at else null, if (before) |c| c.id else null, limit + 1 });

    var next: ?[]const u8 = null;
    if (rows.len > limit) {
        rows = rows[0..limit];
        const last = rows[rows.len - 1];
        next = try std.fmt.allocPrint(req.arena, "{d}_{d}", .{ last.micros, last.id });
    }

    const Entry = struct {
        id: i64,
        listened_at: i64,
        artist: struct { id: i64, name: []const u8 },
        track: struct { id: i64, title: []const u8, loved: bool },
        album: ?struct { id: i64, title: []const u8 },
        client: ?[]const u8,
        source: []const u8,
        cover: ?[]const u8,
    };
    const entries = try req.arena.alloc(Entry, rows.len);
    for (rows, entries) |row, *entry| entry.* = .{
        .id = row.id,
        .listened_at = @divFloor(row.micros, std.time.us_per_s),
        .artist = .{ .id = row.artist_id, .name = row.artist },
        .track = .{ .id = row.track_id, .title = row.title, .loved = row.loved },
        .album = if (row.album_id) |id| .{ .id = id, .title = row.album.? } else null,
        .client = row.client,
        .source = row.source,
        .cover = row.cover,
    };
    try res.json(.{ .scrobbles = entries, .next = next }, .{});
}
