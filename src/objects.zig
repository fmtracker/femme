//! Where images users sent are kept: in the bucket when one is configured, else in their row, whose
//! `image` is null while the bucket has it. The rest of the code never needs to know which.
const std = @import("std");
const pg = @import("pg");
const App = @import("app.zig").App;
const art = @import("art.zig");
const db = @import("db/db.zig");
const s3 = @import("s3.zig");

const log = std.log.scoped(.objects);
const Allocator = std.mem.Allocator;

pub const Table = enum {
    covers,
    profile_images,

    /// Matches the triggers of migration 17.
    pub fn prefix(table: Table) []const u8 {
        return switch (table) {
            .covers => "covers/",
            .profile_images => "profiles/",
        };
    }
};

/// Far above any image we take, for one that something else put there.
const max_object = 4 * 1024 * 1024;

fn objectName(arena: Allocator, table: Table, key: []const u8) ![]const u8 {
    return std.mem.concat(arena, u8, &.{ table.prefix(), key });
}

pub fn digestOf(image: []const u8) [32]u8 {
    var digest: [32]u8 = undefined;
    std.crypto.hash.sha2.Sha256.hash(image, &digest, .{});
    return digest;
}

/// Whether `store` or `load` failed because of the bucket. Says so in the log.
pub fn isOutage(err: anyerror) bool {
    switch (err) {
        error.NotFound, error.Busy, error.Unavailable, error.BadResponse, error.BucketNotConfigured => {},
        else => return false,
    }
    log.warn("the bucket is not usable: {t}", .{err});
    return true;
}

/// Stores the image and returns what its row holds as `image`. Do not hold a connection: this waits
/// for the bucket. The row's transaction then calls `claim`; without that the worker deletes the object.
pub fn store(app: *App, arena: Allocator, table: Table, key: []const u8, image: []const u8) !?[]const u8 {
    const bucket = app.config.s3 orelse return image;
    try upload(app, arena, bucket, table, key, image);
    return null;
}

fn upload(app: *App, arena: Allocator, bucket: s3.Bucket, table: Table, key: []const u8, image: []const u8) !void {
    const name = try objectName(arena, table, key);
    // First, so that stopping at any point leaves nothing behind for good.
    _ = try app.pool.exec("insert into unused_objects (name, delete_after) values ($1, now() + interval '1 hour')" ++
        " on conflict (name) do update set delete_after = excluded.delete_after", .{name});
    try s3.put(app.io, &app.http_client, arena, bucket, name, art.imageType(image) orelse "application/octet-stream", image);
}

/// Part of the transaction that stores the row.
pub fn claim(conn: *pg.Conn, arena: Allocator, table: Table, key: []const u8) !void {
    _ = try conn.exec("delete from unused_objects where name = $1", .{try objectName(arena, table, key)});
}

/// The image of a row. Do not hold a connection.
pub fn load(app: *App, arena: Allocator, table: Table, key: []const u8, image: ?[]const u8) ![]const u8 {
    if (image) |bytes| return bytes;
    const bucket = app.config.s3 orelse return error.BucketNotConfigured;
    return s3.get(app.io, &app.http_client, arena, bucket, try objectName(arena, table, key), max_object);
}

/// The worker's part: moves images from their rows to the bucket, and deletes unused objects.
pub const Tidier = struct {
    /// After a failure the bucket is left alone for a while.
    paused_until: ?std.Io.Timestamp = null,

    const pause: std.Io.Duration = .fromSeconds(60);

    /// Whether there was something to do.
    pub fn tick(tidier: *Tidier, app: *App, arena: Allocator) !bool {
        const bucket = app.config.s3 orelse return false;
        const now: std.Io.Timestamp = .now(app.io, .awake);
        if (tidier.paused_until) |until| if (now.nanoseconds < until.nanoseconds) return false;
        tidier.paused_until = null;
        return work(app, arena, bucket) catch |err| {
            if (err == error.Canceled) return err;
            tidier.paused_until = now.addDuration(pause);
            return err;
        };
    }

    fn work(app: *App, arena: Allocator, bucket: s3.Bucket) !bool {
        var worked = false;
        inline for (.{ Table.covers, Table.profile_images }) |table| worked = try move(app, arena, bucket, table) or worked;
        const Unused = struct { name: []const u8 };
        const unused = found: {
            const conn = try app.pool.acquire();
            defer app.pool.release(conn);
            break :found try db.all(Unused, conn, arena, "select name from unused_objects where delete_after <= now() limit 20", .{});
        };
        for (unused) |object| {
            try s3.delete(app.io, &app.http_client, arena, bucket, object.name);
            _ = try app.pool.exec("delete from unused_objects where name = $1", .{object.name});
        }
        return worked or unused.len > 0;
    }

    fn move(app: *App, arena: Allocator, bucket: s3.Bucket, comptime table: Table) !bool {
        const Row = struct { key: []const u8, image: []const u8 };
        const row = found: {
            const conn = try app.pool.acquire();
            defer app.pool.release(conn);
            break :found try db.one(Row, conn, arena, "select key, image from " ++ @tagName(table) ++ " where image is not null limit 1", .{}) orelse return false;
        };
        try upload(app, arena, bucket, table, row.key, row.image);
        const conn = try app.pool.acquire();
        defer app.pool.release(conn);
        try conn.begin();
        errdefer db.rollback(conn);
        // Replaced or deleted since: the object stays unused.
        if (try conn.exec("update " ++ @tagName(table) ++ " set image = null where key = $1 and image is not null", .{row.key}) == 1) try claim(conn, arena, table, row.key);
        try conn.commit();
        log.info("moved {s}{s} to the bucket", .{ table.prefix(), row.key });
        return true;
    }
};
