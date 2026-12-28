//! Migrations and the two query shapes the rest of the code uses.
const std = @import("std");
const pg = @import("pg");

const log = std.log.scoped(.db);
const Allocator = std.mem.Allocator;

pub const Migration = struct { version: i32, name: []const u8, sql: []const u8 };

pub const migrations = [_]Migration{
    .{ .version = 1, .name = "accounts", .sql = @embedFile("migrations/0001_accounts.sql") },
    .{ .version = 2, .name = "catalog", .sql = @embedFile("migrations/0002_catalog.sql") },
    .{ .version = 3, .name = "scrobbles", .sql = @embedFile("migrations/0003_scrobbles.sql") },
    .{ .version = 4, .name = "lastfm", .sql = @embedFile("migrations/0004_lastfm.sql") },
    .{ .version = 5, .name = "genres", .sql = @embedFile("migrations/0005_genres.sql") },
    .{ .version = 6, .name = "taste", .sql = @embedFile("migrations/0006_taste.sql") },
    .{ .version = 7, .name = "apps", .sql = @embedFile("migrations/0007_apps.sql") },
    .{ .version = 8, .name = "lookups", .sql = @embedFile("migrations/0008_lookups.sql") },
    .{ .version = 9, .name = "loves", .sql = @embedFile("migrations/0009_loves.sql") },
    .{ .version = 10, .name = "search", .sql = @embedFile("migrations/0010_search.sql") },
    .{ .version = 11, .name = "covers", .sql = @embedFile("migrations/0011_covers.sql") },
    .{ .version = 12, .name = "history", .sql = @embedFile("migrations/0012_history.sql") },
    .{ .version = 13, .name = "redirects", .sql = @embedFile("migrations/0013_redirects.sql") },
    .{ .version = 14, .name = "charts", .sql = @embedFile("migrations/0014_charts.sql") },
    .{ .version = 15, .name = "track_lengths", .sql = @embedFile("migrations/0015_track_lengths.sql") },
    .{ .version = 16, .name = "profiles", .sql = @embedFile("migrations/0016_profiles.sql") },
    .{ .version = 17, .name = "buckets", .sql = @embedFile("migrations/0017_buckets.sql") },
    .{ .version = 18, .name = "social", .sql = @embedFile("migrations/0018_social.sql") },
    .{ .version = 19, .name = "accent", .sql = @embedFile("migrations/0019_accent.sql") },
    .{ .version = 20, .name = "connections", .sql = @embedFile("migrations/0020_connections.sql") },
    .{ .version = 21, .name = "country_widget_admins", .sql = @embedFile("migrations/0021_country_widget_admins.sql") },
    .{ .version = 22, .name = "last_ended", .sql = @embedFile("migrations/0022_last_ended.sql") },
    .{ .version = 23, .name = "visualizers", .sql = @embedFile("migrations/0023_visualizers.sql") },
    .{ .version = 24, .name = "dashboard", .sql = @embedFile("migrations/0024_dashboard.sql") },
};

/// The pool the app uses. An error from the database is only `error.PG` by the time a request or
/// a job reports it, so the connection's own message is logged on its way back here.
pub const Pool = struct {
    conns: *pg.Pool,

    pub fn acquire(pool: Pool) !*pg.Conn {
        return pool.conns.acquire();
    }

    /// Code that expects an error clears `conn.err` after handling it.
    pub fn release(pool: Pool, conn: *pg.Conn) void {
        // Not the detail, which can hold what a user sent.
        if (conn.err) |cause| log.warn("{s}: {s}", .{ cause.code, cause.message });
        // The pool keeps it, and would report it again after the next use.
        conn.err = null;
        pool.conns.release(conn);
    }

    pub fn exec(pool: Pool, sql: []const u8, args: anytype) !?i64 {
        const conn = try pool.acquire();
        defer pool.release(conn);
        return conn.exec(sql, args);
    }
};

pub fn migrate(conns: *pg.Pool, list: []const Migration) !void {
    const conn = try conns.acquire();
    defer conns.release(conn);
    _ = try conn.exec("select pg_advisory_lock(72177)", .{});
    defer _ = conn.exec("select pg_advisory_unlock(72177)", .{}) catch |err| log.warn("unlock failed: {t}", .{err});

    _ = try conn.exec(
        \\create table if not exists schema_migrations (
        \\  version int primary key, name text not null, checksum bytea not null,
        \\  applied_at timestamptz not null default now())
    , .{});

    for (list) |migration| {
        const sum = checksum(migration.sql);
        if (try appliedChecksum(conn, migration.version)) |applied| {
            if (!std.mem.eql(u8, &applied, &sum)) return error.MigrationChanged;
            continue;
        }
        try conn.begin();
        errdefer rollback(conn);
        _ = conn.exec(migration.sql, .{}) catch |err| {
            if (conn.err) |pg_err| log.warn("migration {d}: {s}", .{ migration.version, pg_err.message });
            return err;
        };
        _ = try conn.exec("insert into schema_migrations (version, name, checksum) values ($1, $2, $3)", .{ migration.version, migration.name, &sum });
        try conn.commit();
        log.info("applied migration {d} {s}", .{ migration.version, migration.name });
    }
}

/// Fails with `error.SchemaOutOfDate` unless every migration in `list` is applied unchanged.
pub fn checkSchema(conns: *pg.Pool, list: []const Migration) !void {
    const conn = try conns.acquire();
    defer conns.release(conn);
    var exists = (try conn.row("select to_regclass('schema_migrations') is not null", .{})).?;
    const has_table = try exists.get(bool, 0);
    try exists.deinit();
    for (list) |migration| {
        if (!has_table) return error.SchemaOutOfDate;
        const applied = try appliedChecksum(conn, migration.version) orelse return error.SchemaOutOfDate;
        if (!std.mem.eql(u8, &applied, &checksum(migration.sql))) return error.MigrationChanged;
    }
}

fn checksum(sql: []const u8) [32]u8 {
    var out: [32]u8 = undefined;
    std.crypto.hash.sha2.Sha256.hash(sql, &out, .{});
    return out;
}

fn appliedChecksum(conn: *pg.Conn, version: i32) !?[32]u8 {
    var row = try conn.row("select checksum from schema_migrations where version = $1", .{version}) orelse return null;
    const stored = try row.get([]const u8, 0);
    var out: [32]u8 = undefined;
    @memcpy(&out, stored[0..32]);
    try row.deinit();
    return out;
}

/// For `errdefer`: the original error is the one worth returning.
pub fn rollback(conn: *pg.Conn) void {
    conn.rollback() catch |err| log.warn("rollback failed: {t}", .{err});
}

/// The first row as `T`, whose fields match the selected columns in order. Strings are copied into `arena`.
pub fn one(comptime T: type, conn: *pg.Conn, arena: Allocator, sql: []const u8, args: anytype) !?T {
    var result = try conn.queryOpts(sql, args, .{ .allocator = arena });
    defer result.deinit();
    const row = try result.next() orelse return null;
    const value = try row.to(T, .{ .allocator = arena });
    try result.drain();
    return value;
}

/// Every row as `T`; same column and lifetime rules as `one`.
pub fn all(comptime T: type, conn: *pg.Conn, arena: Allocator, sql: []const u8, args: anytype) ![]T {
    var result = try conn.queryOpts(sql, args, .{ .allocator = arena });
    defer result.deinit();
    var rows: std.ArrayList(T) = .empty;
    while (try result.next()) |row| try rows.append(arena, try row.to(T, .{ .allocator = arena }));
    return rows.items;
}
