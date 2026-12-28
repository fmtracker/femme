//! Taking everything out in one file, and bringing history in from one.
const std = @import("std");
const httpz = @import("httpz");
const api = @import("common.zig");
const db = @import("../db/db.zig");
const imports = @import("../imports.zig");
const objects = @import("../objects.zig");
const App = @import("../app.zig").App;
const RequestContext = @import("../app.zig").RequestContext;

const log = std.log.scoped(.transfers);

pub const upload_path = "/v1/me/imports";

pub fn routes(router: anytype) void {
    router.get("/v1/me/export", exportAll, .{});
    router.post(upload_path, startImport, .{});
    router.get(upload_path, listImports, .{});
    router.get(upload_path ++ "/:id", getImport, .{});
    router.delete(upload_path ++ "/:id", stopImport, .{});
}

/// Exports and uploads under way. Each occupies a request thread for as long as its client is slow,
/// so there are few, one per user and two per address: accounts are free to make.
pub const Slots = struct {
    mutex: std.Io.Mutex = .init,
    taken: [4]?Holder = @splat(null),

    /// `address` is a hash of the client's.
    const Holder = struct { user_id: i64, address: u64 };

    fn take(slots: *Slots, io: std.Io, user_id: i64, address: u64) !bool {
        try slots.mutex.lock(io);
        defer slots.mutex.unlock(io);
        var free: ?*?Holder = null;
        var same: usize = 0;
        for (&slots.taken) |*slot| if (slot.*) |holder| {
            if (holder.user_id == user_id) return false;
            same += @intFromBool(holder.address == address);
        } else {
            free = slot;
        };
        if (same >= 2) return false;
        (free orelse return false).* = .{ .user_id = user_id, .address = address };
        return true;
    }

    fn give(slots: *Slots, io: std.Io, user_id: i64) void {
        slots.mutex.lockUncancelable(io);
        defer slots.mutex.unlock(io);
        for (&slots.taken) |*slot| if (slot.*) |holder| {
            if (holder.user_id == user_id) slot.* = null;
        };
    }
};

test "one address leaves transfer slots for others" {
    const io = std.testing.io;
    var slots: Slots = .{};
    try std.testing.expectEqual(true, try slots.take(io, 1, 100));
    try std.testing.expectEqual(false, try slots.take(io, 1, 200));
    try std.testing.expectEqual(true, try slots.take(io, 2, 100));
    try std.testing.expectEqual(false, try slots.take(io, 3, 100));
    try std.testing.expectEqual(true, try slots.take(io, 4, 200));
    try std.testing.expectEqual(true, try slots.take(io, 5, 300));
    try std.testing.expectEqual(false, try slots.take(io, 6, 400));
    slots.give(io, 1);
    try std.testing.expectEqual(true, try slots.take(io, 3, 100));
}

/// Answers the request itself when the user has to wait.
fn takeSlot(context: *RequestContext, req: *httpz.Request, res: *httpz.Response, user_id: i64) !bool {
    const address = std.hash.Wyhash.hash(0, try context.clientIp(req));
    if (try context.app.transfers.take(context.app.io, user_id, address)) return true;
    res.header("Retry-After", "60");
    try api.fail(res, .rate_limited, "another export or upload is running, try again later");
    return false;
}

const max_export: std.Io.Duration = .fromSeconds(30 * 60);
const max_upload: std.Io.Duration = .fromSeconds(5 * 60);

/// One page of lines after the cursor `($2, $3)`, at most `$4`.
/// With `images`, each row also has the key and the image, which becomes the last field of its line.
const Section = struct { sql: []const u8, page: u32 = 2000, images: ?objects.Table = null };

const sections = [_]Section{
    .{ .sql = "select json_build_object('type', 'user', 'username', username, 'display_name', display_name, 'about', about, 'accent', accent, 'country', country, 'widget', json_build_object('color', coalesce(widget_color, 'cover'), 'visualizer', widget_visualizer, 'background', widget_background, 'cover', widget_cover, 'client', widget_client, 'visibility', case when widget_hidden then 'me' else 'everyone' end), 'is_private', is_private, 'created_at', extract(epoch from created_at)::bigint)::text, id, 0::bigint" ++
        " from users where id = $1 and (id, 0::bigint) > (coalesce($2::bigint, 0), coalesce($3::bigint, 0)) limit $4" },
    .{ .sql =
    \\select json_strip_nulls(json_build_object('type', 'scrobble', 'artist', a.name, 'title', t.title, 'album', al.title, 'album_artist', aa.name,
    \\  'recording_mbid', t.mbid, 'listened_at', extract(epoch from s.listened_at)::bigint, 'duration_ms', s.duration_ms, 'played_ms', s.played_ms,
    \\  'client', s.client, 'source', s.source))::text, s.listened_at, s.id
    \\from scrobbles s join tracks t on t.id = s.track_id join artists a on a.id = t.artist_id
    \\left join albums al on al.id = s.album_id left join artists aa on aa.id = al.artist_id
    \\where s.user_id = $1 and (s.listened_at, s.id) < (coalesce($2::timestamptz, 'infinity'), coalesce($3::bigint, 0))
    \\order by s.listened_at desc, s.id desc limit $4
    },
    .{ .sql = "select " ++ love ++ ", 'artist', x.name)::text, l.item_id, 0::bigint from loves l join artists x on x.id = l.item_id where l.kind = 'artists' and " ++ after("l.item_id", "l") },
    .{ .sql = "select " ++ love ++ ", 'artist', a.name, 'title', x.title)::text, l.item_id, 0::bigint from loves l join albums x on x.id = l.item_id join artists a on a.id = x.artist_id where l.kind = 'albums' and " ++ after("l.item_id", "l") },
    .{ .sql = "select " ++ love ++ ", 'artist', a.name, 'title', x.title)::text, l.item_id, 0::bigint from loves l join tracks x on x.id = l.item_id join artists a on a.id = x.artist_id where l.kind = 'tracks' and " ++ after("l.item_id", "l") },
    .{ .sql = "select json_build_object('type', 'correction', 'kind', c.kind, 'from', json_build_object('artist', c.from_artist, 'title', c.from_title)," ++
        " 'to', json_build_object('artist', c.to_artist, 'title', c.to_title))::text, c.id, 0::bigint from corrections c where " ++ after("c.id", "c") },
    // A page holds at most 8 images of 1 MB.
    .{ .page = 8, .images = .covers, .sql = "select json_build_object('type', 'cover', 'artist', a.name, 'title', t.title)::text, c.track_id, 0::bigint, c.key, c.image" ++
        " from covers c join tracks t on t.id = c.track_id join artists a on a.id = t.artist_id where " ++ after("c.track_id", "c") },
    .{ .page = 2, .images = .profile_images, .sql = "select json_build_object('type', 'picture', 'kind', p.kind)::text, " ++ picture_order ++ ", 0::bigint, p.key, p.image" ++
        " from profile_images p where " ++ after(picture_order, "p") },
    // A private profile looks like a missing one here too.
    .{ .sql = "select json_build_object('type', 'shout', 'profile', case when u.id = $1 or not u.is_private then u.username end, 'body', s.body," ++
        " 'created_at', extract(epoch from s.created_at)::bigint)::text, s.id, 0::bigint from (select *, author_id as user_id from shouts) s join users u on u.id = s.profile_id where " ++ after("s.id", "s") },
    .{ .sql = "select json_build_object('type', 'follow', 'username', u.username, 'created_at', extract(epoch from f.created_at)::bigint)::text, f.id, 0::bigint" ++
        " from (select *, follower_id as user_id from follows) f join users u on u.id = f.followed_id and not u.is_private where " ++ after("f.id", "f") },
    // A line holds up to 1000 tracks.
    .{ .page = 10, .sql = "select json_build_object('type', 'playlist', 'title', p.title, 'description', p.description, 'is_private', p.is_private, 'created_at', extract(epoch from p.created_at)::bigint, 'tracks'," ++
        " (select coalesce(json_agg(json_build_object('artist', a.name, 'title', t.title, 'added_at', extract(epoch from x.added_at)::bigint) order by x.position, x.track_id), '[]')" ++
        " from playlist_tracks x join tracks t on t.id = x.track_id join artists a on a.id = t.artist_id where x.playlist_id = p.id))::text, p.id, 0::bigint" ++
        " from (select *, owner_id as user_id from playlists) p where " ++ after("p.id", "p") },
};

const picture_order = "(case p.kind when 'avatar' then 1 else 2 end)::bigint";

const love = "json_build_object('type', 'love', 'kind', l.kind, 'loved_at', extract(epoch from l.loved_at)::bigint";

fn after(comptime id: []const u8, comptime table: []const u8) []const u8 {
    return table ++ ".user_id = $1 and (" ++ id ++ ", 0::bigint) > (coalesce($2::bigint, 0), coalesce($3::bigint, 0)) order by " ++ id ++ " limit $4";
}

fn exportAll(context: *RequestContext, req: *httpz.Request, res: *httpz.Response) !void {
    const caller = try context.require(req, res, .private) orelse return;
    const app = context.app;
    if (!try takeSlot(context, req, res, caller.user_id)) return;
    defer app.transfers.give(app.io, caller.user_id);

    res.header("Content-Type", "application/x-ndjson");
    res.header("Cache-Control", "no-store");
    res.header("Content-Disposition", try std.fmt.allocPrint(res.arena, "attachment; filename=\"femme-{s}.jsonl\"", .{caller.username}));
    // A client that stops reading gives its thread back.
    const patience = std.mem.toBytes(std.posix.timeval{ .sec = 30, .usec = 0 });
    try std.posix.setsockopt(res.conn.stream.socket.handle, std.posix.SOL.SOCKET, std.posix.SO.SNDTIMEO, &patience);
    writeSections(app, res, caller.user_id) catch |err| {
        if (!res.chunked) return err;
        // Leaving out the last chunk tells the client that the file is not complete.
        log.warn("export stopped: {t}", .{err});
        res.written = true;
        res.conn.handover = .close;
    };
}

const Row = struct { line: []const u8, a: i64, b: i64 };

/// The rows of a section with images, wherever those are.
fn withImages(app: *App, arena: std.mem.Allocator, section: Section, args: anytype) ![]const Row {
    const Stored = struct { line: []const u8, a: i64, b: i64, key: []const u8, image: ?[]const u8 };
    const stored = stored: {
        const conn = try app.pool.acquire();
        defer app.pool.release(conn);
        break :stored try db.all(Stored, conn, arena, section.sql, args);
    };
    const rows = try arena.alloc(Row, stored.len);
    for (stored, rows) |from, *row| {
        const image = try objects.load(app, arena, section.images.?, from.key, from.image);
        const encoder = std.base64.standard.Encoder;
        const encoded = encoder.encode(try arena.alloc(u8, encoder.calcSize(image.len)), image);
        const open = std.mem.trimEnd(u8, from.line, "}");
        row.* = .{ .line = try std.fmt.allocPrint(arena, "{s}, \"image\" : \"{s}\"}}", .{ open, encoded }), .a = from.a, .b = from.b };
    }
    return rows;
}

fn writeSections(app: *App, res: *httpz.Response, user_id: i64) !void {
    var arena_state: std.heap.ArenaAllocator = .init(app.allocator);
    defer arena_state.deinit();
    const arena = arena_state.allocator();
    const start = std.Io.Timestamp.now(app.io, .awake);
    for (sections) |section| {
        var a: ?i64 = null;
        var b: ?i64 = null;
        while (true) {
            _ = arena_state.reset(.retain_capacity);
            // No connection is held while the client reads.
            const args = .{ user_id, a, b, section.page };
            const rows: []const Row = if (section.images != null) try withImages(app, arena, section, args) else rows: {
                const conn = try app.pool.acquire();
                defer app.pool.release(conn);
                break :rows try db.all(Row, conn, arena, section.sql, args);
            };
            if (rows.len == 0) break;
            var text: std.ArrayList(u8) = .empty;
            for (rows) |row| {
                try text.appendSlice(arena, row.line);
                try text.append(arena, '\n');
            }
            try res.chunk(text.items);
            if (start.untilNow(app.io, .awake).toMilliseconds() > max_export.toMilliseconds()) return error.TooSlow;
            if (rows.len < section.page) break;
            a = rows[rows.len - 1].a;
            b = rows[rows.len - 1].b;
        }
    }
}

const Import = struct { id: i64, created_at: i64, finished_at: ?i64, total: i32, accepted: i32, duplicates: i32, ignored: i32 };
const import_columns = "id, extract(epoch from created_at)::bigint, extract(epoch from finished_at)::bigint, total, accepted, duplicates, ignored";

fn startImport(context: *RequestContext, req: *httpz.Request, res: *httpz.Response) !void {
    const caller = try context.require(req, res, .session) orelse return;
    const app = context.app;
    if (!try takeSlot(context, req, res, caller.user_id)) return;
    defer app.transfers.give(app.io, caller.user_id);
    if (!app.values().imports) {
        discard(app, req) catch |err| log.info("upload refused: {t}", .{err});
        return api.turnedOff(res, "imports");
    }
    if (req.body_len > imports.max_file) {
        discard(app, req) catch |err| log.info("upload refused: {t}", .{err});
        return api.fail(res, .too_large, "a file is at most 32 MB, send it in pieces");
    }

    const file = readBody(app, req) catch |err| switch (err) {
        error.OutOfMemory => return err,
        else => return api.fail(res, .invalid_request, "the upload was cut off or too slow"),
    };
    switch (try imports.queue(app, req.arena, caller.user_id, file)) {
        .not_an_import => return api.fail(res, .invalid_request, "nothing to import: expected an export from femme, ListenBrainz or Last.fm, Spotify's extended streaming history, or Apple Music's Play History Daily Tracks. From Last.fm, loved tracks and a history without any album must be JSON"),
        .too_many_entries => return api.fail(res, .too_large, "a file holds at most 500,000 entries, send a larger one in parts"),
        .too_many => return api.failWith(res, .rate_limited, "{d} imports are waiting already, try again when one is done", .{app.values().imports_waiting}),
        .queued => |id| {
            res.status = 202;
            try respondWithImport(context, req, res, caller.user_id, id);
        },
    }
}

/// Most clients read the answer only after sending everything, and see a broken connection when
/// it closes before that. This waits for the rest, but not for long.
fn discard(app: *App, req: *httpz.Request) !void {
    const start = std.Io.Timestamp.now(app.io, .awake);
    var reader = try req.reader(5_000);
    var buffer: [16 * 1024]u8 = undefined;
    while (try reader.read(&buffer) > 0) {
        if (start.untilNow(app.io, .awake).toMilliseconds() > 10_000) return error.TooSlow;
    }
}

fn readBody(app: *App, req: *httpz.Request) ![]const u8 {
    const file = try req.arena.alloc(u8, req.body_len);
    const start = std.Io.Timestamp.now(app.io, .awake);
    var reader = try req.reader(10_000);
    var length: usize = 0;
    while (length < file.len) {
        const read = try reader.read(file[length..]);
        if (read == 0) return error.EndOfStream;
        length += read;
        if (start.untilNow(app.io, .awake).toMilliseconds() > max_upload.toMilliseconds()) return error.TooSlow;
    }
    return file;
}

fn respondWithImport(context: *RequestContext, req: *httpz.Request, res: *httpz.Response, user_id: i64, id: i64) !void {
    const conn = try context.app.pool.acquire();
    defer context.app.pool.release(conn);
    const import = try db.one(Import, conn, req.arena, "select " ++ import_columns ++ " from imports where id = $1 and user_id = $2", .{ id, user_id }) orelse
        return api.fail(res, .not_found, "no such import");
    try res.json(import, .{});
}

fn listImports(context: *RequestContext, req: *httpz.Request, res: *httpz.Response) !void {
    const caller = try context.require(req, res, .session) orelse return;
    const conn = try context.app.pool.acquire();
    defer context.app.pool.release(conn);
    const list = try db.all(Import, conn, req.arena, "select " ++ import_columns ++ " from imports where user_id = $1 order by id desc limit 100", .{caller.user_id});
    try res.json(.{ .imports = list }, .{});
}

fn getImport(context: *RequestContext, req: *httpz.Request, res: *httpz.Response) !void {
    const caller = try context.require(req, res, .session) orelse return;
    const id = std.fmt.parseInt(i64, req.param("id").?, 10) catch return api.fail(res, .not_found, "no such import");
    try respondWithImport(context, req, res, caller.user_id, id);
}

fn stopImport(context: *RequestContext, req: *httpz.Request, res: *httpz.Response) !void {
    const caller = try context.require(req, res, .session) orelse return;
    const id = std.fmt.parseInt(i64, req.param("id").?, 10) catch return api.fail(res, .not_found, "no such import");
    if (try context.app.pool.exec("delete from imports where id = $1 and user_id = $2", .{ id, caller.user_id }) != 1) return api.fail(res, .not_found, "no such import");
    res.status = 204;
}
