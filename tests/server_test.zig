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

test "an error of the database is reported once, not again by the next user of the connection" {
    var test_db = try TestDb.create(allocator);
    defer test_db.destroy();
    const conns = try test_db.pool(1);
    defer conns.deinit();
    const pool: femme.db.Pool = .{ .conns = conns };

    try std.testing.expectError(error.PG, pool.exec("select 1 / 0", .{}));
    const conn = try pool.acquire();
    defer pool.release(conn);
    try std.testing.expect(conn.err == null);
    try std.testing.expectEqual(1, try conn.exec("select 1", .{}));
}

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

test "counted reads say what is left of the limit" {
    const t = try TestApp.start(allocator, .{ .anon_rate = 2, .cors_origin = "*" });
    defer t.deinit();
    const user = try t.user("gil");

    for ([_][]const u8{ "/v1/users/gil", "/2.0/?method=user.getinfo&user=gil&api_key=x&format=json", "/v1/users/gil" }, [_][]const u8{ "1", "0", "0" }, 0..) |path, left, i| {
        const read = try t.request(.GET, path, &.{}, null);
        try std.testing.expectEqual(@as(u16, if (i == 2) 429 else 200), read.status);
        try std.testing.expectEqualStrings("2", read.header("x-ratelimit-limit").?);
        try std.testing.expectEqualStrings(left, read.header("x-ratelimit-remaining").?);
        const seconds = try std.fmt.parseInt(u8, read.header("x-ratelimit-reset-in").?, 10);
        try std.testing.expect(seconds > 50 and seconds <= 60);
        try std.testing.expectEqual(i == 2, read.header("retry-after") != null);
        try std.testing.expect(std.mem.find(u8, read.header("access-control-expose-headers").?, "X-RateLimit-Remaining") != null);
    }
    // The wait is what is left of the minute, not always a whole one.
    _ = try t.pool.exec("update rate_limits set window_start = now() - interval '40 seconds'", .{});
    const late = try t.request(.GET, "/v1/users/gil", &.{}, null);
    const wait = try std.fmt.parseInt(u8, late.header("retry-after").?, 10);
    try std.testing.expect(wait > 10 and wait <= 20);
    // As when another request started the window a moment later than this one began.
    _ = try t.pool.exec("update rate_limits set window_start = now() + interval '5 seconds'", .{});
    try std.testing.expectEqualStrings("60", (try t.request(.GET, "/v1/users/gil", &.{}, null)).header("retry-after").?);

    const own = try t.json(.GET, "/v1/users/gil", user.token, null);
    try std.testing.expectEqual(200, own.status);
    try std.testing.expectEqual(null, own.header("x-ratelimit-limit"));
}

test "a read that did not change is answered without its body" {
    const t = try TestApp.start(allocator, .{});
    defer t.deinit();
    const user = try t.user("hal");
    for ([_][]const u8{ "/v1/users/hal", "/2.0/?method=user.getrecenttracks&user=hal&api_key=x&format=json", "/2.0/?method=user.getrecenttracks&user=hal&api_key=x" }) |path| {
        _ = try t.pool.exec("delete from now_playing", .{});
        const first = try t.request(.GET, path, &.{}, null);
        try std.testing.expectEqual(200, first.status);
        try std.testing.expectEqualStrings("private, no-cache", first.header("cache-control").?);
        const tag = first.header("etag").?;
        const listed = try std.fmt.allocPrint(t.arena.allocator(), "\"other\", {s}", .{tag});
        for ([_][]const u8{ tag, tag[2..], listed, "*" }) |known| {
            const again = try t.request(.GET, path, &.{.{ .name = "if-none-match", .value = known }}, null);
            try std.testing.expectEqual(304, again.status);
            try std.testing.expectEqualStrings(tag, again.header("etag").?);
            // It would have to be the length of the body that was left out.
            try std.testing.expectEqual(null, again.header("content-length"));
        }
        try std.testing.expectEqual(204, (try t.json(.PUT, "/v1/now-playing", user.token, .{ .artist = "A", .title = "B" })).status);
        const changed = try t.request(.GET, path, &.{.{ .name = "if-none-match", .value = tag }}, null);
        try std.testing.expectEqual(200, changed.status);
        try std.testing.expect(changed.body.len > 0);
    }

    // An error and a token are nothing to keep.
    for ([_][]const u8{ "/v1/users/nobody", "/2.0/?method=auth.gettoken&api_key=x&format=json" }) |path| {
        const other = try t.request(.GET, path, &.{.{ .name = "if-none-match", .value = "*" }}, null);
        try std.testing.expect(other.status != 304);
        try std.testing.expectEqual(null, other.header("etag"));
    }
}

test "the served OpenAPI document covers every route" {
    const t = try TestApp.start(allocator, .{});
    defer t.deinit();

    const response = try t.request(.GET, "/openapi.yaml", &.{}, null);
    try std.testing.expectEqual(200, response.status);
    try std.testing.expectEqualStrings("application/yaml", response.header("content-type").?);
    for ([_][]const u8{
        "/healthz",                              "/openapi.yaml",                       "/v1/auth/register",
        "/v1/auth/login",                        "/v1/auth/logout",                     "/v1/me",
        "/v1/me/password",                       "/v1/me/tokens",                       "/v1/me/tokens/{id}",
        "/v1/me/lastfm/approve",                 "/v1/me/neighbours",                   "/v1/me/recommendations",
        "/v1/scrobbles",                         "/v1/scrobbles/{id}",                  "/v1/now-playing",
        "/v1/users/{username}",                  "/v1/users/{username}/scrobbles",      "/v1/users/{username}/stats/summary",
        "/v1/users/{username}/stats/activity",   "/v1/users/{username}/top/{kind}",     "/v1/users/{username}/similarity",
        "/v1/artists/{id}",                      "/v1/albums/{id}",                     "/v1/tracks/{id}",
        "/v1/genres",                            "/v1/genres/{id}",                     "/v1/art/albums/{id}",
        "/v1/art/artists/{id}",                  "/1/submit-listens",                   "/1/validate-token",
        "/1/playing-now/delete",                 "/2.0/",                               "/api/auth/",
        "/v1/me/apps",                           "/v1/me/apps/{id}",                    "/v1/apps/{client_id}",
        "/oauth/authorize",                      "/v1/me/oauth/authorize",              "/oauth/device_authorization",
        "/v1/me/oauth/device/{user_code}",       "/v1/me/oauth/device",                 "/oauth/token",
        "/oauth/revoke",                         "/v1/me/authorizations",               "/v1/me/authorizations/{client_id}",
        "/v1/me/lastfm/authorize",               "/v1/me/loves/{kind}/{id}",            "/v1/users/{username}/loves",
        "/v1/art/covers/{key}",                  "/v1/me/covers/{track}",               "/v1/search",
        "/v1/me/corrections",                    "/v1/me/corrections/{id}",             "/v1/me/export",
        "/v1/me/imports",                        "/v1/me/imports/{id}",                 "/v1/artists",
        "/v1/albums",                            "/v1/tracks",                          "/v1/users/{username}/now-playing",
        "/v1/users",                             "/v1/charts/{kind}",                   "/v1/artists/{id}/top/{kind}",
        "/v1/albums/{id}/tracks",                "/v1/artists/{id}/listeners",          "/v1/albums/{id}/listeners",
        "/v1/tracks/{id}/listeners",             "/v1/me/following/{username}",         "/v1/me/following/activity",
        "/v1/users/{username}/followers",        "/v1/users/{username}/following",      "/v1/users/{username}/playlists",
        "/v1/me/playlists",                      "/v1/playlists/{id}",                  "/v1/playlists/{id}/tracks/{track}",
        "/v1/playlists/{id}/invite",             "/v1/playlists/{id}/members",          "/v1/playlists/{id}/members/{username}",
        "/v1/me/connections",                    "/v1/me/connections/{service}",        "/v1/me/connections/{service}/authorize",
        "/v1/admin/overview",                    "/v1/admin/admins",                    "/v1/admin/admins/{username}",
        "/v1/admin/settings",                    "/v1/admin/log",                       "/v1/admin/users",
        "/v1/admin/users/{username}",            "/v1/admin/users/{username}/avatar",   "/v1/admin/users/{username}/banner",
        "/v1/admin/users/{username}/suspension", "/v1/admin/users/{username}/sign-out", "/v1/admin/users/{username}/reset",
        "/v1/admin/shouts",                      "/v1/admin/shouts/{id}",               "/v1/admin/playlists",
        "/v1/admin/playlists/{id}",              "/v1/admin/apps",                      "/v1/admin/apps/{id}",
        "/v1/admin/{kind}/{id}",                 "/v1/admin/{kind}/{id}/merge",         "/v1/admin/{kind}/{id}/lookup",
        "/v1/admin/{kind}/{id}/picture",         "/v1/admin/artists/{id}/split",        "/v1/site",
        "/v1/auth/reset",
    }) |path| {
        const key = try std.fmt.allocPrint(t.arena.allocator(), "\n  {s}:\n", .{path});
        const quoted = try std.fmt.allocPrint(t.arena.allocator(), "\n  \"{s}\":\n", .{path});
        if (std.mem.find(u8, response.body, key) == null and std.mem.find(u8, response.body, quoted) == null) {
            std.debug.print("undocumented: {s}\n", .{path});
            return error.UndocumentedRoute;
        }
    }
}
