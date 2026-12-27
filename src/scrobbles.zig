//! The only writer of scrobbles, with `corrections.zig`: every protocol goes through `submit` and `setNowPlaying`.
const std = @import("std");
const pg = @import("pg");
const App = @import("app.zig").App;
const catalog = @import("catalog.zig");
const corrections = @import("corrections.zig");
const db = @import("db/db.zig");

const Allocator = std.mem.Allocator;

pub const Submission = struct {
    artist: []const u8,
    title: []const u8,
    album: ?[]const u8 = null,
    album_artist: ?[]const u8 = null,
    recording_mbid: ?[]const u8 = null,
    listened_at: i64, // Unix seconds, playback start
    duration_ms: ?i32 = null,
    played_ms: ?i32 = null,
    client: ?[]const u8 = null,
    rule: Rule = .default,
    /// A play of the same track within this many seconds is the same play.
    slack_s: i32 = 0,
    /// The same for one that began later, where that differs.
    slack_after_s: ?i32 = null,
};
/// `default` applies our length rule; `client` means the player already decided it counts.
pub const Rule = enum { default, client };
pub const Source = enum { native, listenbrainz, lastfm, import, connection };
pub const Outcome = enum { accepted, duplicate, too_short, bad_artist, bad_track, too_old, too_new };

/// 2002-10-01, before any scrobbling service existed.
const oldest = 1_033_430_400;
const future_slack = 600;
const max_duration_ms = 86_400_000;

/// A client's duration in milliseconds, or null when it cannot be one.
pub fn validDuration(value: ?i64) ?i32 {
    const ms = value orelse return null;
    if (ms < 1 or ms > max_duration_ms) return null;
    return @intCast(ms); // in range: max_duration_ms fits i32
}

pub fn validMbid(value: ?[]const u8) ?[]const u8 {
    const text = value orelse return null;
    if (text.len != 36) return null;
    for (text, 0..) |c, i| switch (i) {
        8, 13, 18, 23 => if (c != '-') return null,
        else => if (!std.ascii.isHex(c)) return null,
    };
    return text;
}

fn optionalText(value: ?[]const u8) ?[]const u8 {
    return catalog.cleanText(value orelse return null);
}

/// The item with names trimmed and unusable optional values removed, or why it names nothing.
fn clean(item: Submission) union(enum) { ok: Submission, bad: Outcome } {
    var out = item;
    out.artist = catalog.cleanText(item.artist) orelse return .{ .bad = .bad_artist };
    out.title = catalog.cleanText(item.title) orelse return .{ .bad = .bad_track };
    out.album = optionalText(item.album);
    out.album_artist = optionalText(item.album_artist);
    out.client = optionalText(item.client);
    out.recording_mbid = validMbid(item.recording_mbid);
    out.duration_ms = validDuration(if (item.duration_ms) |ms| ms else null);
    out.played_ms = validDuration(if (item.played_ms) |ms| ms else null);
    return .{ .ok = out };
}

/// Half the track or four minutes, and longer than 30 seconds. Doubled to avoid rounding.
fn playedEnough(duration_ms: i32, played_ms: i32) bool {
    return duration_ms > 30_000 and @as(i64, played_ms) * 2 >= @min(duration_ms, 2 * 240_000);
}

fn check(item: Submission, now: i64) ?Outcome {
    if (item.listened_at < oldest) return .too_old;
    if (item.listened_at > now + future_slack) return .too_new;
    if (item.rule == .default) if (item.duration_ms) |duration| if (item.played_ms) |played| {
        if (!playedEnough(duration, played)) return .too_short;
    };
    return null;
}

/// Why `submit` would ignore this item, for protocols that reject a whole request instead.
pub fn rejection(app: *App, item: Submission) ?Outcome {
    return switch (clean(item)) {
        .bad => |reason| reason,
        .ok => |ok| check(ok, std.Io.Clock.real.now(app.io).toSeconds()),
    };
}

/// Stores the plays of one batch in a single transaction and says what became of each, in order.
pub fn submit(app: *App, arena: Allocator, user_id: i64, source: Source, items: []const Submission) ![]Outcome {
    const conn = try app.pool.acquire();
    defer app.pool.release(conn);
    return corrections.retry([]Outcome, conn, user_id, submitOnce, .{ app, conn, arena, user_id, source, items });
}

/// Null when the user's corrections changed meanwhile and nothing was stored.
fn submitOnce(app: *App, conn: *pg.Conn, arena: Allocator, user_id: i64, source: Source, items: []const Submission) !?[]Outcome {
    const outcomes = try arena.alloc(Outcome, items.len);
    const Pending = struct { index: usize, item: Submission, ids: catalog.Resolved };
    var pending: std.ArrayList(Pending) = .empty;
    var artists: std.ArrayList(i64) = .empty;
    const now = std.Io.Clock.real.now(app.io).toSeconds();
    const rules = try corrections.load(conn, arena, user_id);
    for (items, outcomes, 0..) |raw, *outcome, index| {
        const item = switch (clean(raw)) {
            .ok => |item| item,
            .bad => |reason| {
                outcome.* = reason;
                continue;
            },
        };
        if (check(item, now)) |reason| {
            outcome.* = reason;
            continue;
        }
        const corrected = try corrections.apply(conn, arena, user_id, rules, item);
        const ids = try catalog.resolve(conn, corrected);
        try pending.append(arena, .{ .index = index, .item = corrected, .ids = ids });
        try artists.appendSlice(arena, &ids.artists);
    }
    if (pending.items.len == 0) return outcomes;

    try conn.begin();
    errdefer db.rollback(conn);
    if (!try corrections.lock(conn, user_id, rules, artists.items)) {
        try conn.rollback();
        return null;
    }
    for (pending.items) |entry| {
        const inserted = try conn.exec(
            \\insert into scrobbles (user_id, track_id, album_id, listened_at, duration_ms, played_ms, client, source)
            \\select $1, $2, $3, to_timestamp($4::bigint), $5, $6, $7, $8
            \\where ($9::int = 0 or not exists(select 1 from scrobbles where user_id = $1 and track_id = $2
            \\  and listened_at between to_timestamp($4::bigint - $9::int) and to_timestamp($4::bigint + $10::int)))
            // A player that was offline sends its plays after a connected account did. As in `connections.zig`,
            // the same one may have begun up to half a minute before the end.
            \\and ($8 = 'connection' or not exists(select 1 from scrobbles where user_id = $1 and track_id = $2 and source = 'connection'
            \\  and $4::bigint - extract(epoch from listened_at) between duration_ms / -2000.0
            \\    and (coalesce(played_ms, duration_ms) - least(30000, coalesce(played_ms, duration_ms) / 2)) / 1000.0))
            \\on conflict (user_id, track_id, listened_at) do nothing
        , .{ user_id, entry.ids.track_id, entry.ids.album_id, entry.item.listened_at, entry.item.duration_ms, entry.item.played_ms, entry.item.client, @tagName(source), entry.item.slack_s, entry.item.slack_after_s orelse entry.item.slack_s });
        outcomes[entry.index] = if (inserted == 1) .accepted else .duplicate;
    }
    try conn.commit();
    return outcomes;
}

/// New names for one play; null keeps what it has. An empty album takes the play off its album.
pub const Changes = struct {
    artist: ?[]const u8 = null,
    title: ?[]const u8 = null,
    album: ?[]const u8 = null,
    album_artist: ?[]const u8 = null,
};
pub const EditOutcome = enum { edited, no_play, bad_name, duplicate };

/// Moves one play to other names, corrected like any play's. The player sending it again would store it again.
pub fn edit(app: *App, arena: Allocator, user_id: i64, id: i64, changes: Changes) !EditOutcome {
    const conn = try app.pool.acquire();
    defer app.pool.release(conn);
    return corrections.retry(EditOutcome, conn, user_id, editOnce, .{ conn, arena, user_id, id, changes });
}

/// Null when the user's corrections changed meanwhile and nothing was stored.
fn editOnce(conn: *pg.Conn, arena: Allocator, user_id: i64, id: i64, changes: Changes) !?EditOutcome {
    const rules = try corrections.load(conn, arena, user_id);
    const Names = struct { artist: []const u8, title: []const u8, album: ?[]const u8, album_artist: ?[]const u8 };
    const old = try db.one(Names, conn, arena,
        \\select a.name, t.title, al.title, case when al.artist_id <> a.id then aa.name end
        \\from scrobbles s join tracks t on t.id = s.track_id join artists a on a.id = t.artist_id
        \\left join albums al on al.id = s.album_id left join artists aa on aa.id = al.artist_id
        \\where s.id = $1 and s.user_id = $2
    , .{ id, user_id }) orelse return .no_play;
    const album = changes.album orelse old.album;
    // A new album is by the artist unless told otherwise.
    const album_artist = changes.album_artist orelse if (changes.album == null) old.album_artist else null;
    const ids = try catalog.resolve(conn, try corrections.apply(conn, arena, user_id, rules, .{
        .artist = catalog.cleanText(changes.artist orelse old.artist) orelse return .bad_name,
        .title = catalog.cleanText(changes.title orelse old.title) orelse return .bad_name,
        .album = if (album) |name| if (name.len == 0) null else catalog.cleanText(name) orelse return .bad_name else null,
        .album_artist = if (album_artist) |name| catalog.cleanText(name) orelse return .bad_name else null,
        .listened_at = 0,
    }));

    try conn.begin();
    errdefer db.rollback(conn);
    if (!try corrections.lock(conn, user_id, rules, &ids.artists)) {
        try conn.rollback();
        return null;
    }
    const taken = try conn.exec("select 1 from scrobbles s join scrobbles o using (user_id, listened_at) where s.id = $1 and o.id <> s.id and o.user_id = $2 and o.track_id = $3", .{ id, user_id, ids.track_id });
    if ((taken orelse 0) > 0) {
        try conn.rollback();
        return .duplicate;
    }
    const edited = try conn.exec("update scrobbles set track_id = $3, album_id = $4 where id = $1 and user_id = $2", .{ id, user_id, ids.track_id, ids.album_id });
    try conn.commit();
    return if (edited == 1) .edited else .no_play;
}

/// Which of a user's plays to delete: those that match every field set. `to` is exclusive.
pub const Filter = struct {
    ids: ?[]const i64 = null,
    artist: ?i64 = null,
    album: ?i64 = null,
    track: ?i64 = null,
    from: ?i64 = null,
    to: ?i64 = null,
    source: ?Source = null,
};

pub fn delete(app: *App, user_id: i64, filter: Filter) !i64 {
    const conn = try app.pool.acquire();
    defer app.pool.release(conn);
    try conn.begin();
    errdefer db.rollback(conn);
    // Same order as submit: the user row first.
    _ = try conn.exec("update users set taste_dirty = true where id = $1", .{user_id});
    const deleted = try conn.exec(
        \\delete from scrobbles s using tracks t where t.id = s.track_id and s.user_id = $1
        \\  and ($2::bigint[] is null or s.id = any($2::bigint[]))
        \\  and ($3::bigint is null or t.artist_id = $3) and ($4::bigint is null or s.album_id = $4) and ($5::bigint is null or s.track_id = $5)
        \\  and ($6::bigint is null or s.listened_at >= to_timestamp($6::bigint)) and ($7::bigint is null or s.listened_at < to_timestamp($7::bigint))
        \\  and ($8::text is null or s.source = $8)
    , .{ user_id, filter.ids, if (filter.artist) |id| try catalog.followArtist(conn, id) else null, filter.album, filter.track, filter.from, filter.to, if (filter.source) |source| @as(?[]const u8, @tagName(source)) else null });
    if ((deleted orelse 0) == 0) {
        try conn.rollback();
        return 0;
    }
    try conn.commit();
    return deleted.?;
}

pub const NowPlayingError = error{ BadArtist, BadTrack };

/// Replaces what the user is playing; it lapses after the track's length (10 minutes if unknown, 6 hours at most).
pub fn setNowPlaying(app: *App, arena: Allocator, user_id: i64, item: Submission) !void {
    const cleaned = switch (clean(item)) {
        .ok => |ok| ok,
        .bad => |reason| return if (reason == .bad_artist) error.BadArtist else error.BadTrack,
    };
    const conn = try app.pool.acquire();
    defer app.pool.release(conn);
    return corrections.retry(void, conn, user_id, playOnce, .{ conn, arena, user_id, cleaned });
}

/// Null when the user's corrections changed meanwhile and nothing was stored.
fn playOnce(conn: *pg.Conn, arena: Allocator, user_id: i64, item: Submission) !?void {
    const lifetime_ms: i32 = @min(item.duration_ms orelse 10 * 60_000, 6 * 3_600_000);
    const rules = try corrections.load(conn, arena, user_id);
    const ids = try catalog.resolve(conn, try corrections.apply(conn, arena, user_id, rules, item));
    try conn.begin();
    errdefer db.rollback(conn);
    if (try conn.exec("select 1 from users where id = $1 and corrections_version = $2 for share", .{ user_id, rules.version }) != 1 or
        !try corrections.holdArtists(conn, &ids.artists))
    {
        try conn.rollback();
        return null;
    }
    _ = try conn.exec(
        \\insert into now_playing (user_id, track_id, album_id, client, started_at, expires_at)
        \\values ($1, $2, $3, $4, now(), now() + $5::int * interval '1 millisecond')
        \\on conflict (user_id) do update set track_id = excluded.track_id, album_id = excluded.album_id,
        \\  client = excluded.client, started_at = excluded.started_at, expires_at = excluded.expires_at
    , .{ user_id, ids.track_id, ids.album_id, item.client, lifetime_ms });
    try conn.commit();
    return {};
}

pub fn clearNowPlaying(app: *App, user_id: i64) !void {
    _ = try app.pool.exec("delete from now_playing where user_id = $1", .{user_id});
}
