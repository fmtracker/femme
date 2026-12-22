const std = @import("std");
const femme = @import("femme");
const harness = @import("harness.zig");

const TestApp = harness.TestApp;
const TestDb = harness.TestDb;
const allocator = std.testing.allocator;
const io = std.testing.io;

const steps = [_]femme.db.Migration{
    .{ .version = 1, .name = "one", .sql = "create table one (id int); insert into one values (1)" },
    .{ .version = 2, .name = "two", .sql = "create table two (id int)" },
};

fn count(conns: anytype, sql: []const u8) !i64 {
    var row = (try conns.row(sql, .{})).?;
    defer row.deinit() catch |err| std.debug.panic("{t}", .{err});
    return row.get(i64, 0);
}

test "migrating twice applies each file once" {
    var db = try TestDb.create(allocator);
    defer db.destroy();
    const conns = try db.pool(2);
    defer conns.deinit();

    try std.testing.expectError(error.SchemaOutOfDate, femme.db.checkSchema(conns, &steps));
    try femme.db.migrate(conns, steps[0..1]);
    try std.testing.expectError(error.SchemaOutOfDate, femme.db.checkSchema(conns, &steps));
    try femme.db.migrate(conns, &steps);
    try femme.db.migrate(conns, &steps);
    try femme.db.checkSchema(conns, &steps);

    try std.testing.expectEqual(1, try count(conns, "select count(*) from one"));
    try std.testing.expectEqual(2, try count(conns, "select count(*) from schema_migrations"));
}

test "two processes migrating at once both succeed and apply each file once" {
    var db = try TestDb.create(allocator);
    defer db.destroy();
    const conns = try db.pool(2);
    defer conns.deinit();

    var first = try io.concurrent(femme.db.migrate, .{ conns, &steps });
    var second = try io.concurrent(femme.db.migrate, .{ conns, &steps });
    const a = first.await(io);
    const b = second.await(io);
    try a;
    try b;
    try std.testing.expectEqual(1, try count(conns, "select count(*) from one"));
}

test "an applied migration that changed is refused" {
    var db = try TestDb.create(allocator);
    defer db.destroy();
    const conns = try db.pool(1);
    defer conns.deinit();

    try femme.db.migrate(conns, &steps);
    const changed = [_]femme.db.Migration{.{ .version = 1, .name = "one", .sql = "create table one (id bigint)" }};
    try std.testing.expectError(error.MigrationChanged, femme.db.migrate(conns, &changed));
}

test "an unknown route is a JSON 404" {
    const t = try TestApp.start(allocator, .{});
    defer t.deinit();

    const response = try t.request(.GET, "/v1/nothing", &.{}, null);
    try std.testing.expectEqual(404, response.status);
    try std.testing.expectEqualStrings("{\"error\":{\"code\":\"not_found\",\"message\":\"no such route\"}}", response.body);
}

test "healthz reports whether the database answers" {
    const t = try TestApp.start(allocator, .{});
    defer t.deinit();

    const up = try t.request(.GET, "/healthz", &.{}, null);
    try std.testing.expectEqual(200, up.status);
    try std.testing.expectEqualStrings("{\"status\":\"ok\"}", up.body);

    try t.db.drop();
    const down = try t.request(.GET, "/healthz", &.{}, null);
    try std.testing.expectEqual(503, down.status);
    try std.testing.expectEqualStrings("{\"status\":\"unavailable\"}", down.body);
}

test "CORS headers appear only for the configured origin" {
    const t = try TestApp.start(allocator, .{ .cors_origin = "https://site.example" });
    defer t.deinit();

    const preflight = try t.request(.OPTIONS, "/healthz", &.{
        .{ .name = "origin", .value = "https://site.example" },
        .{ .name = "sec-fetch-mode", .value = "cors" },
    }, null);
    try std.testing.expectEqual(204, preflight.status);
    try std.testing.expectEqualStrings("https://site.example", preflight.header("access-control-allow-origin").?);

    const other = try t.request(.GET, "/healthz", &.{.{ .name = "origin", .value = "https://evil.example" }}, null);
    try std.testing.expectEqual(null, other.header("access-control-allow-origin"));
}
