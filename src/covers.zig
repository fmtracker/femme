//! The only writer of covers: images a user supplied for their own plays of a track, for music no
//! art source knows. They never replace what other users see.
const std = @import("std");
const pg = @import("pg");
const App = @import("app.zig").App;
const art = @import("art.zig");
const auth = @import("auth.zig");
const catalog = @import("catalog.zig");
const corrections = @import("corrections.zig");
const db = @import("db/db.zig");
const objects = @import("objects.zig");

const Allocator = std.mem.Allocator;

pub const max_image = 1024 * 1024;
const max_per_user = 100 * 1024 * 1024;
/// A replaced image keeps its space until the database cleans up, so the total alone does not bound it.
const max_per_hour = 500;

pub const Outcome = enum { stored, no_track, not_image, too_large, full, too_many, unavailable };

/// Sets the user's cover for a track, or for what the user's corrections make of it. The same image
/// again keeps its address.
pub fn set(app: *App, arena: Allocator, user_id: i64, sent_id: i64, image: []const u8) !Outcome {
    if (image.len > max_image) return .too_large;
    if (art.imageType(image) == null) return .not_image;
    const key = std.fmt.bytesToHex(try auth.newSecret(app.io), .lower);

    const digest = objects.digestOf(image);

    // No connection is held while waiting for a slot, or for the bucket.
    try app.cover_slots.wait(app.io);
    defer app.cover_slots.post(app.io);
    {
        const conn = try app.pool.acquire();
        defer app.pool.release(conn);
        const track_id = try corrections.current(conn, arena, user_id, .tracks, sent_id) orelse return .no_track;
        if (try settled(conn, arena, user_id, track_id, image, &digest)) |outcome| return outcome;
        if (try auth.hit(conn, try std.fmt.allocPrint(arena, "cover:{d}", .{user_id}), 60 * 60) > max_per_hour) return .too_many;
    }
    const in_row = objects.store(app, arena, .covers, &key, image) catch |err| return if (objects.isOutage(err)) .unavailable else err;

    const conn = try app.pool.acquire();
    defer app.pool.release(conn);
    try conn.begin();
    errdefer db.rollback(conn);
    // One writer per user at a time, so two uploads cannot both fit in the last free space.
    // Not `for update`: joining artists refers to the user while this waits for it.
    _ = try conn.exec("select 1 from users where id = $1 for no key update", .{user_id});
    // Again, now that nothing can change it. What was stored for nothing, the worker deletes.
    const track_id = try corrections.current(conn, arena, user_id, .tracks, sent_id) orelse {
        try conn.rollback();
        return .no_track;
    };
    if (try settled(conn, arena, user_id, track_id, image, &digest)) |outcome| {
        try conn.rollback();
        return outcome;
    }
    _ = try conn.exec(
        \\insert into covers (user_id, track_id, key, image, size, digest) values ($1, $2, $3, $4, $5, $6)
        \\on conflict (user_id, track_id) do update set key = excluded.key, image = excluded.image, size = excluded.size, digest = excluded.digest
    , .{ user_id, track_id, &key, in_row, @as(i32, @intCast(image.len)), &digest }); // at most 1 MB
    if (in_row == null) try objects.claim(conn, arena, .covers, &key);
    try conn.commit();
    return .stored;
}

/// The outcome when there is nothing to store: players send the same image with every play.
fn settled(conn: *pg.Conn, arena: Allocator, user_id: i64, track_id: i64, image: []const u8, digest: []const u8) !?Outcome {
    const State = struct { same: bool, used: i64 };
    const state = (try db.one(State, conn, arena,
        \\select exists(select 1 from covers where user_id = $1 and track_id = $2 and digest = $3),
        \\  (select coalesce(sum(size), 0)::bigint from covers where user_id = $1 and track_id <> $2)
    , .{ user_id, track_id, digest })).?;
    if (state.same) return .stored;
    return if (state.used + @as(i64, @intCast(image.len)) > max_per_user) .full else null;
}

/// Sets the cover a play came with. In an import the cover may come before its play.
pub fn setEncoded(app: *App, arena: Allocator, user_id: i64, artist: []const u8, title: []const u8, base64: []const u8) !Outcome {
    const decoder = std.base64.standard.Decoder;
    const length = decoder.calcSizeForSlice(base64) catch return .not_image;
    if (length > max_image) return .too_large;
    const image = try arena.alloc(u8, length);
    decoder.decode(image, base64) catch return .not_image;
    const track_id = track: {
        const conn = try app.pool.acquire();
        defer app.pool.release(conn);
        const item = try corrections.apply(conn, arena, user_id, try corrections.load(conn, arena, user_id), .{
            .artist = catalog.cleanText(artist) orelse return .no_track,
            .title = catalog.cleanText(title) orelse return .no_track,
            .listened_at = 0,
        });
        break :track try catalog.resolveItem(conn, .tracks, item.artist, item.title);
    };
    return set(app, arena, user_id, track_id, image);
}
