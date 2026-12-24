//! The only writer of scrobbles: every protocol goes through `submit` and `setNowPlaying`.
const std = @import("std");
const pg = @import("pg");
const App = @import("app.zig").App;
const catalog = @import("catalog.zig");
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
};
/// `default` applies our length rule; `client` means the player already decided it counts.
pub const Rule = enum { default, client };
pub const Source = enum { native, listenbrainz, lastfm };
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
    const outcomes = try arena.alloc(Outcome, items.len);
    const Pending = struct { index: usize, item: Submission, ids: catalog.Resolved };
    var pending: std.ArrayList(Pending) = .empty;
    const now = std.Io.Clock.real.now(app.io).toSeconds();

    const conn = try app.pool.acquire();
    defer app.pool.release(conn);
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
        try pending.append(arena, .{ .index = index, .item = item, .ids = try catalog.resolve(conn, item) });
    }
    if (pending.items.len == 0) return outcomes;

    try conn.begin();
    errdefer db.rollback(conn);
    // Unconditional and first: the row lock orders this write against the taste refresh.
    _ = try conn.exec("update users set taste_dirty = true where id = $1", .{user_id});
    for (pending.items) |entry| {
        const inserted = try conn.exec(
            \\insert into scrobbles (user_id, track_id, album_id, listened_at, duration_ms, played_ms, client, source)
            \\values ($1, $2, $3, to_timestamp($4::bigint), $5, $6, $7, $8)
            \\on conflict (user_id, track_id, listened_at) do nothing
        , .{ user_id, entry.ids.track_id, entry.ids.album_id, entry.item.listened_at, entry.item.duration_ms, entry.item.played_ms, entry.item.client, @tagName(source) });
        outcomes[entry.index] = if (inserted == 1) .accepted else .duplicate;
    }
    try conn.commit();
    return outcomes;
}

pub const NowPlayingError = error{ BadArtist, BadTrack };

/// Replaces what the user is playing; it lapses after the track's length (10 minutes if unknown, 6 hours at most).
pub fn setNowPlaying(app: *App, user_id: i64, item: Submission) !void {
    const cleaned = switch (clean(item)) {
        .ok => |ok| ok,
        .bad => |reason| return if (reason == .bad_artist) error.BadArtist else error.BadTrack,
    };
    const conn = try app.pool.acquire();
    defer app.pool.release(conn);
    const ids = try catalog.resolve(conn, cleaned);
    const lifetime_ms: i32 = @min(cleaned.duration_ms orelse 10 * 60_000, 6 * 3_600_000);
    _ = try conn.exec(
        \\insert into now_playing (user_id, track_id, album_id, client, started_at, expires_at)
        \\values ($1, $2, $3, $4, now(), now() + $5::int * interval '1 millisecond')
        \\on conflict (user_id) do update set track_id = excluded.track_id, album_id = excluded.album_id,
        \\  client = excluded.client, started_at = excluded.started_at, expires_at = excluded.expires_at
    , .{ user_id, ids.track_id, ids.album_id, cleaned.client, lifetime_ms });
}

pub fn clearNowPlaying(app: *App, user_id: i64) !void {
    _ = try app.pool.exec("delete from now_playing where user_id = $1", .{user_id});
}
