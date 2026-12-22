//! Shared fixtures: a fresh database per test on the server named by TEST_DATABASE_URL.
const std = @import("std");
const pg = @import("pg");

const io = std.testing.io;
const Allocator = std.mem.Allocator;

pub const TestDb = struct {
    allocator: Allocator,
    name: []const u8,
    url: []const u8,

    pub fn create(allocator: Allocator) !TestDb {
        const admin = std.testing.environ.getPosix("TEST_DATABASE_URL") orelse {
            std.debug.print("TEST_DATABASE_URL is not set; run through scripts/with-postgres.sh\n", .{});
            return error.MissingTestDatabaseUrl;
        };
        var random: [8]u8 = undefined;
        io.random(&random);
        const name = try std.fmt.allocPrint(allocator, "femme_t_{x}", .{&random});
        errdefer allocator.free(name);
        const slash = std.mem.findScalarLast(u8, admin, '/') orelse return error.InvalidTestDatabaseUrl;
        const url = try std.fmt.allocPrint(allocator, "{s}/{s}", .{ admin[0..slash], name });
        errdefer allocator.free(url);
        try adminExec(allocator, "create database {s}", name);
        return .{ .allocator = allocator, .name = name, .url = url };
    }

    /// Removes the database, disconnecting anyone still using it.
    pub fn drop(db: *const TestDb) !void {
        try adminExec(db.allocator, "drop database if exists {s} with (force)", db.name);
    }

    pub fn destroy(db: *TestDb) void {
        db.drop() catch |err| std.debug.print("could not drop {s}: {t}\n", .{ db.name, err });
        db.allocator.free(db.url);
        db.allocator.free(db.name);
    }

    pub fn pool(db: *const TestDb, size: u16) !*pg.Pool {
        return pg.Pool.initUri(io, db.allocator, try std.Uri.parse(db.url), .{ .size = size, .connect_on_init_count = 0 });
    }

    fn adminExec(allocator: Allocator, comptime format: []const u8, name: []const u8) !void {
        const admin = std.testing.environ.getPosix("TEST_DATABASE_URL").?;
        const conns = try pg.Pool.initUri(io, allocator, try std.Uri.parse(admin), .{ .size = 1, .connect_on_init_count = 0 });
        defer conns.deinit();
        // Database names cannot be parameters; this one is generated above.
        const sql = try std.fmt.allocPrint(allocator, format, .{name});
        defer allocator.free(sql);
        _ = try conns.exec(sql, .{});
    }
};

test "a test database exists until it is dropped" {
    var db = try TestDb.create(std.testing.allocator);
    defer db.destroy();

    const conns = try db.pool(1);
    defer conns.deinit();
    var row = (try conns.row("select current_database()", .{})).?;
    try std.testing.expectEqualStrings(db.name, try row.get([]const u8, 0));
    try row.deinit();

    try db.drop();
    try std.testing.expectError(error.PG, conns.exec("select 1", .{}));
}
