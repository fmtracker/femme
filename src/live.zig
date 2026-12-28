//! What users are playing: once, or as a stream of server-sent events.
//!
//! One task per process asks the database every second about everyone being watched and tells the
//! listeners what changed. That also covers what no request announces: a track that ran out, a
//! correction, a profile that became private, and changes made through another process.
const std = @import("std");
const httpz = @import("httpz");
const pg = @import("pg");
const App = @import("app.zig").App;
const db = @import("db/db.zig");

const system = std.posix.system;
const log = std.log.scoped(.live);
const Allocator = std.mem.Allocator;

pub const NowPlaying = struct {
    artist: struct { id: i64, name: []const u8 },
    track: struct { id: i64, title: []const u8 },
    album: ?struct { id: i64, title: []const u8 },
    client: ?[]const u8,
    started_at: i64,
    cover: ?[]const u8,
};

const Current = struct {
    user_id: i64,
    is_private: bool,
    /// Whether only the user sees it.
    is_hidden: bool,
    now_playing: ?NowPlaying,

    pub fn seenBy(one: Current, owner: bool) ?NowPlaying {
        return if (one.is_hidden and !owner) null else one.now_playing;
    }
};

/// What each of these users plays, leaving out users that are gone.
pub fn current(conn: *pg.Conn, arena: Allocator, user_ids: []const i64) ![]const Current {
    return find(conn, arena, user_ids, "now_playing n on n.user_id = u.id and n.expires_at > now()", "started_at");
}

/// The newest play in the history of each, in place of what plays now.
pub fn last(conn: *pg.Conn, arena: Allocator, user_ids: []const i64) ![]const Current {
    return find(conn, arena, user_ids, "lateral (select * from scrobbles where user_id = u.id order by listened_at desc, id desc limit 1) n on true", "listened_at");
}

fn find(conn: *pg.Conn, arena: Allocator, user_ids: []const i64, comptime plays: []const u8, comptime at: []const u8) ![]const Current {
    const Row = struct {
        user_id: i64,
        is_private: bool,
        is_hidden: bool,
        artist_id: ?i64,
        artist: ?[]const u8,
        track_id: ?i64,
        title: ?[]const u8,
        album_id: ?i64,
        album: ?[]const u8,
        client: ?[]const u8,
        started_at: ?i64,
        cover: ?[]const u8,
    };
    const rows = try db.all(Row, conn, arena,
        \\select u.id, u.is_private, u.widget_hidden, a.id, a.name, t.id, t.title, al.id, al.title, n.client, floor(extract(epoch from n.
    ++ at ++
        \\))::bigint,
        \\  (select '/v1/art/covers/' || c.key from covers c where c.user_id = n.user_id and c.track_id = n.track_id)
        \\from users u
        \\left join 
    ++ plays ++
        \\
        \\left join tracks t on t.id = n.track_id
        \\left join artists a on a.id = t.artist_id
        \\left join albums al on al.id = n.album_id
        \\where u.id = any($1::bigint[])
    , .{user_ids});
    const found = try arena.alloc(Current, rows.len);
    for (rows, found) |row, *out| out.* = .{
        .user_id = row.user_id,
        .is_private = row.is_private,
        .is_hidden = row.is_hidden,
        .now_playing = if (row.track_id) |track_id| .{
            .artist = .{ .id = row.artist_id.?, .name = row.artist.? },
            .track = .{ .id = track_id, .title = row.title.? },
            .album = if (row.album_id) |id| .{ .id = id, .title = row.album.? } else null,
            .client = row.client,
            .started_at = row.started_at.?,
            .cover = row.cover,
        } else null,
    };
    return found;
}

const max_listeners = 4000;
/// Open files kept for everything else: requests, the database and art.
const reserved_files = 700;

const Listener = struct {
    stream: std.Io.net.Stream,
    user_id: i64,
    /// The token that may see this user even when private.
    owner_token: ?i64,
    /// Hashes of the client's address and of the last event.
    address: u64,
    sent: u64,

    /// False when the client is gone or does not keep up. An event is far smaller than the send
    /// buffer, so one that does not fit at once means that many went unread.
    fn send(listener: Listener, bytes: []const u8) bool {
        const sent = system.sendto(listener.stream.socket.handle, bytes.ptr, bytes.len, system.MSG.DONTWAIT | system.MSG.NOSIGNAL, null, 0);
        return std.posix.errno(sent) == .SUCCESS and sent == bytes.len;
    }

    fn hungUp(listener: Listener) bool {
        var byte: [1]u8 = undefined;
        return system.recvfrom(listener.stream.socket.handle, &byte, 1, system.MSG.DONTWAIT | system.MSG.PEEK, null, null) == 0;
    }
};

pub const Live = struct {
    mutex: std.Io.Mutex = .init,
    /// Requests only append. Only the task removes.
    listeners: std.ArrayList(Listener) = .empty,
    /// Addresses of streams that are being opened, which count against the limits.
    opening: std.ArrayList(u64) = .empty,
    task: ?std.Io.Future(void) = null,
    /// How often a silent stream gets a comment, since proxies close one that stays silent.
    beat: std.Io.Duration = .fromSeconds(15),

    pub fn deinit(live: *Live, io: std.Io, allocator: Allocator) void {
        if (live.task) |*task| task.cancel(io);
        for (live.listeners.items) |listener| listener.stream.close(io);
        live.listeners.deinit(allocator);
        live.opening.deinit(allocator);
    }

    pub const Viewer = struct { user_id: i64, owner_token: ?i64, address: []const u8 };

    /// Answers with a stream that starts with `now`. False when there are too many.
    pub fn join(live: *Live, app: *App, res: *httpz.Response, viewer: Viewer, now: ?NowPlaying) !bool {
        const first = try event(res.arena, now);
        const address = std.hash.Wyhash.hash(0, viewer.address);
        if (!try live.reserve(app, address)) return false;
        // A client that does not read can hold this up, so the lock is free meanwhile.
        const opened = res.startEventStreamSync();

        live.mutex.lockUncancelable(app.io);
        defer live.mutex.unlock(app.io);
        _ = live.opening.swapRemove(std.mem.findScalar(u64, live.opening.items, address).?);
        const listener: Listener = .{
            .stream = try opened,
            .user_id = viewer.user_id,
            .owner_token = viewer.owner_token,
            .address = address,
            .sent = std.hash.Wyhash.hash(0, first),
        };
        // The socket is ours now, so an error from here on would have httpz close it too.
        const kept = listener.send(first) and if (live.listeners.append(app.allocator, listener)) true else |_| false;
        if (!kept) listener.stream.close(app.io);
        return true;
    }

    /// Takes a place for one more stream, if there is one.
    fn reserve(live: *Live, app: *App, address: u64) !bool {
        const files = try std.posix.getrlimit(.NOFILE);
        try live.mutex.lock(app.io);
        defer live.mutex.unlock(app.io);
        if (live.listeners.items.len + live.opening.items.len >= @min(max_listeners, files.cur -| reserved_files)) return false;
        var same = std.mem.countScalar(u64, live.opening.items, address);
        for (live.listeners.items) |listener| same += @intFromBool(listener.address == address);
        if (same >= app.values().streams_per_address) return false;
        if (live.task == null) live.task = try app.io.concurrent(run, .{ live, app });
        try live.opening.append(app.allocator, address);
        return true;
    }

    fn run(live: *Live, app: *App) void {
        var failing = false;
        var last_beat: std.Io.Timestamp = .now(app.io, .awake);
        while (true) {
            app.io.sleep(.fromSeconds(1), .awake) catch return;
            const beat = last_beat.untilNow(app.io, .awake).nanoseconds >= live.beat.nanoseconds;
            if (beat) last_beat = .now(app.io, .awake);
            if (live.update(app, beat)) {
                failing = false;
            } else |err| {
                if (err == error.Canceled) return;
                if (!failing) log.warn("updates stopped: {t}", .{err});
                failing = true;
            }
        }
    }

    fn update(live: *Live, app: *App, beat: bool) !void {
        var arena_state: std.heap.ArenaAllocator = .init(app.allocator);
        defer arena_state.deinit();
        const arena = arena_state.allocator();

        var users: std.ArrayList(i64) = .empty;
        var tokens: std.ArrayList(i64) = .empty;
        {
            try live.mutex.lock(app.io);
            defer live.mutex.unlock(app.io);
            for (live.listeners.items) |listener| {
                try users.append(arena, listener.user_id);
                if (listener.owner_token) |token| try tokens.append(arena, token);
            }
        }
        if (users.items.len == 0) return;

        const answer = Answer.ask(app, arena, users.items, tokens.items);
        if (answer) |_| {} else |err| if (err == error.Canceled) return err;

        try live.mutex.lock(app.io);
        defer live.mutex.unlock(app.io);
        // Later ones joined after the question was asked. Going down, a removal moves only listeners already served.
        var i = users.items.len;
        while (i > 0) {
            i -= 1;
            const listener = &live.listeners.items[i];
            const stays = stays: {
                if (listener.hungUp()) break :stays false;
                // Without the database nothing is known to have changed, but the stream must not fall silent.
                const known = answer catch break :stays !beat or listener.send(":\n\n");
                const user = known.seen.get(listener.user_id) orelse break :stays false;
                const owner = if (listener.owner_token) |token| known.valid.contains(token) else false;
                if (user.is_private and !owner) break :stays false;
                const text = if (owner) user.own else user.public;
                const hash = std.hash.Wyhash.hash(0, text);
                if (hash == listener.sent) break :stays !beat or listener.send(":\n\n");
                listener.sent = hash;
                break :stays listener.send(text);
            };
            if (!stays) live.listeners.swapRemove(i).stream.close(app.io);
        }
        _ = try answer;
    }
};

/// What the database says about everyone being watched.
const Answer = struct {
    /// The events for the user and for everyone else.
    const Seen = struct { is_private: bool, own: []const u8, public: []const u8 };

    seen: std.AutoHashMapUnmanaged(i64, Seen) = .empty,
    /// Tokens that still work.
    valid: std.AutoHashMapUnmanaged(i64, void) = .empty,

    fn ask(app: *App, arena: Allocator, users: []const i64, tokens: []const i64) !Answer {
        var answer: Answer = .{};
        const conn = try app.pool.acquire();
        defer app.pool.release(conn);
        for (try current(conn, arena, users)) |user| {
            const own = try event(arena, user.now_playing);
            try answer.seen.put(arena, user.user_id, .{ .is_private = user.is_private, .own = own, .public = if (user.is_hidden) try event(arena, null) else own });
        }
        const Token = struct { id: i64 };
        if (tokens.len > 0) for (try db.all(Token, conn, arena, "select t.id from tokens t join users u on u.id = t.user_id where t.id = any($1::bigint[]) and (t.expires_at is null or t.expires_at > now()) and u.suspended_at is null", .{tokens})) |token| {
            try answer.valid.put(arena, token.id, {});
        };
        return answer;
    }
};

fn event(arena: Allocator, now: ?NowPlaying) ![]const u8 {
    return std.fmt.allocPrint(arena, "event: now_playing\ndata: {f}\n\n", .{std.json.fmt(now, .{})});
}
