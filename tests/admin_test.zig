const std = @import("std");
const harness = @import("harness.zig");

const TestApp = harness.TestApp;
const allocator = std.testing.allocator;
const expectEqual = std.testing.expectEqual;
const expectString = std.testing.expectEqualStrings;

const Admins = struct { items: []const struct { username: []const u8 } };

test "only admins see the overview, and owners add and remove each other but not the last one" {
    const t = try TestApp.start(allocator, .{});
    defer t.deinit();
    const ada = try t.user("ada");
    const grace = try t.user("Grace");
    _ = try t.pool.exec("update users set is_private = true where id = $1", .{grace.id});
    const player = try t.newToken(ada.id, .api);

    for ([_][]const u8{ "/v1/admin/overview", "/v1/admin/admins" }) |path| {
        try expectEqual(401, (try t.json(.GET, path, null, null)).status);
        try expectEqual(403, (try t.json(.GET, path, ada.token, null)).status);
    }
    try expectEqual(403, (try t.json(.PUT, "/v1/admin/admins/ada", ada.token, null)).status);
    try expectEqual(400, (try t.json(.PATCH, "/v1/me", ada.token, .{ .role = "owner" })).status);
    try expectEqual(0, try t.count("select count(*) from users where role is not null"));

    _ = try t.pool.exec("update users set role = 'owner' where id = $1", .{ada.id});
    const Me = struct { is_admin: bool };
    try expectEqual(true, (try t.parse(Me, try t.json(.GET, "/v1/me", ada.token, null))).is_admin);
    try expectEqual(403, (try t.json(.GET, "/v1/admin/overview", player, null)).status);

    try expectEqual(409, (try t.json(.DELETE, "/v1/admin/admins/ada", ada.token, null)).status);
    for ([_][]const u8{ "nobody", "no%20one" }) |name| {
        const path = try std.fmt.allocPrint(t.arena.allocator(), "/v1/admin/admins/{s}", .{name});
        try expectEqual(404, (try t.json(.PUT, path, ada.token, .{ .role = "owner" })).status);
        try expectEqual(404, (try t.json(.DELETE, path, ada.token, null)).status);
    }
    // In any case, private or not, and again.
    try expectEqual(400, (try t.json(.PUT, "/v1/admin/admins/GRACE", ada.token, .{ .role = "king" })).status);
    // One who only moderates does not count as an owner.
    try expectEqual(204, (try t.json(.PUT, "/v1/admin/admins/GRACE", ada.token, .{ .role = "moderator" })).status);
    try expectEqual(409, (try t.json(.PUT, "/v1/admin/admins/ada", ada.token, .{ .role = "moderator" })).status);
    for (0..2) |_| try expectEqual(204, (try t.json(.PUT, "/v1/admin/admins/GRACE", ada.token, .{ .role = "owner" })).status);
    const admins = try t.parse(Admins, try t.json(.GET, "/v1/admin/admins", grace.token, null));
    try expectEqual(2, admins.items.len);
    try expectString("Grace", admins.items[1].username);

    try expectEqual(204, (try t.json(.DELETE, "/v1/admin/admins/ada", grace.token, null)).status);
    try expectEqual(204, (try t.json(.DELETE, "/v1/admin/admins/ada", grace.token, null)).status);
    try expectEqual(403, (try t.json(.GET, "/v1/admin/overview", ada.token, null)).status);
    try expectEqual(409, (try t.json(.DELETE, "/v1/admin/admins/grace", grace.token, null)).status);
}

test "two admins who remove each other at once leave one" {
    const t = try TestApp.start(allocator, .{});
    defer t.deinit();
    const users = [_]TestApp.User{ try t.user("ada"), try t.user("grace") };
    for (0..10) |_| {
        _ = try t.pool.exec("update users set role = 'owner'", .{});
        const remove = struct {
            fn run(app: *TestApp, path: []const u8, token: []const u8, status: *u16) void {
                var client: std.http.Client = .{ .io = std.testing.io, .allocator = allocator };
                defer client.deinit();
                var buffer: [128]u8 = undefined;
                var url: [128]u8 = undefined;
                const answer = client.fetch(.{
                    .method = .DELETE,
                    .location = .{ .url = std.fmt.bufPrint(&url, "http://127.0.0.1:{d}{s}", .{ app.port, path }) catch return },
                    .headers = .{ .authorization = .{ .override = std.fmt.bufPrint(&buffer, "Bearer {s}", .{token}) catch return } },
                    // A 204 has no length, so the client reads until the server closes: 60 s with keep-alive.
                    .keep_alive = false,
                }) catch return;
                status.* = @backingInt(answer.status);
            }
        }.run;
        var statuses: [2]u16 = @splat(0);
        const first = try std.Thread.spawn(.{}, remove, .{ t, "/v1/admin/admins/grace", users[0].token, &statuses[0] });
        const second = try std.Thread.spawn(.{}, remove, .{ t, "/v1/admin/admins/ada", users[1].token, &statuses[1] });
        first.join();
        second.join();
        std.mem.sort(u16, &statuses, {}, std.sort.asc(u16));
        try expectEqual([2]u16{ 204, 403 }, statuses);
        try expectEqual(1, try t.count("select count(*) from users where role is not null"));
    }
}

test "the overview counts people, plays and waiting work" {
    const t = try TestApp.start(allocator, .{});
    defer t.deinit();
    const ada = try t.user("ada");
    _ = try t.user("grace");
    _ = try t.pool.exec("update users set role = 'owner' where id = $1", .{ada.id});
    _ = try t.pool.exec("update users set created_at = now() - interval '8 days' where id = $1", .{ada.id});
    const now = try t.count("select extract(epoch from now())::bigint");
    const day = 24 * 60 * 60;
    try expectEqual(200, (try t.json(.POST, "/v1/scrobbles", ada.token, .{ .scrobbles = .{
        .{ .artist = "A", .title = "Today", .listened_at = now - 600 },
        .{ .artist = "A", .title = "This week", .listened_at = now - 3 * day },
        .{ .artist = "A", .title = "Long ago", .listened_at = now - 30 * day },
    } })).status);
    try expectEqual(204, (try t.json(.PUT, "/v1/now-playing", ada.token, .{ .artist = "A", .title = "Today" })).status);

    const Overview = struct { users: i64, new_users: i64, active_users: i64, listening_now: i64, plays_day: i64, plays_week: i64, lookups_waiting: i64, imports_waiting: i64 };
    try expectEqual(
        Overview{ .users = 2, .new_users = 1, .active_users = 1, .listening_now = 1, .plays_day = 1, .plays_week = 2, .lookups_waiting = 3, .imports_waiting = 0 },
        try t.parse(Overview, try t.json(.GET, "/v1/admin/overview", ada.token, null)),
    );
}
