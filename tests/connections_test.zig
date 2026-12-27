const std = @import("std");
const femme = @import("femme");
const Fake = @import("fake.zig").Fake;
const Route = @import("fake.zig").Route;
const TestApp = @import("harness.zig").TestApp;

const allocator = std.testing.allocator;
const expect = std.testing.expect;
const expectEqual = std.testing.expectEqual;
const expectString = std.testing.expectEqualStrings;

const tokens: Route = .{ .match = "/api/token", .body =
    \\{"access_token":"a1","token_type":"Bearer","expires_in":3600,"refresh_token":"r1"}
};
const account: Route = .{ .match = "/v1/me", .body =
    \\{"id":"ada-s","display_name":"Ada","external_urls":{"spotify":"https://open.spotify.com/user/ada-s"}}
};
/// 200 seconds that ended at 1700000200, and an item without a track.
const plays: Route = .{ .match = "recently-played", .body =
    \\{"items":[{"played_at":"2023-11-14T22:16:40.123Z","track":{"name":"Roads","duration_ms":200000,"artists":[{"name":"Portishead"},{"name":"X"}],"album":{"name":"Dummy","artists":[{"name":"Portishead"}]}}},{"played_at":"2023-11-14T22:10:00Z","track":null}]}
};

fn start(fake: *Fake) !*TestApp {
    var clients: @FieldType(TestApp.Options, "clients") = .initFill(null);
    clients.set(.spotify, .{ .id = "id", .secret = "secret", .auth_url = fake.url, .api_url = fake.url });
    return TestApp.start(allocator, .{ .web_url = "https://fm.test", .clients = clients });
}

fn begin(t: *TestApp, token: []const u8) ![]const u8 {
    const answer = try t.json(.POST, "/v1/me/connections/spotify/authorize", token, null);
    try expectEqual(200, answer.status);
    const url = (try t.parse(struct { redirect_to: []const u8 }, answer)).redirect_to;
    try expect(std.mem.find(u8, url, "redirect_uri=https%3A%2F%2Ffm.test%2Fsettings%2Fconnections%2Fspotify") != null);
    const at = std.mem.find(u8, url, "state=").? + "state=".len;
    return url[at..][0..32];
}

fn finish(t: *TestApp, token: []const u8, state: []const u8) !u16 {
    return (try t.json(.POST, "/v1/me/connections/spotify", token, .{ .code = "c", .state = state })).status;
}

fn connect(t: *TestApp, token: []const u8) !void {
    try expectEqual(204, try finish(t, token, try begin(t, token)));
}

fn read(t: *TestApp) !bool {
    return femme.connections.readNext(&t.app, t.arena.allocator());
}

const Connection = struct { account_name: []const u8, shown: bool, scrobbles: bool, expired: bool };

fn listed(t: *TestApp, token: []const u8) !?Connection {
    const List = struct { services: []const struct { service: []const u8, can_scrobble: bool, connection: ?Connection } };
    const list = try t.parse(List, try t.json(.GET, "/v1/me/connections", token, null));
    try expectEqual(1, list.services.len);
    return list.services[0].connection;
}

const due = "update connections set next_check_at = now()";

test "a connected account scrobbles, and shows on the profile only when asked to" {
    const fake = try Fake.start(allocator, &.{ tokens, plays, account });
    defer fake.deinit();
    const t = try start(fake);
    defer t.deinit();
    const ada = try t.user("ada");
    try expectEqual(null, try listed(t, ada.token));
    try connect(t, ada.token);
    const made = (try listed(t, ada.token)).?;
    try expectString("Ada", made.account_name);
    try expect(made.scrobbles and !made.shown and !made.expired);

    try expect(try read(t));
    try expectEqual(1_700_000_000, try t.count("select extract(epoch from listened_at)::bigint from scrobbles where source = 'connection' and client = 'Spotify'"));
    try expect(!try read(t));
    _ = try t.pool.exec(due, .{});
    try expect(try read(t));
    try expectEqual(1, try t.count("select count(*) from scrobbles"));

    const Profile = struct { connections: []const struct { service: []const u8, name: []const u8, url: ?[]const u8 } };
    try expectEqual(0, (try t.parse(Profile, try t.json(.GET, "/v1/users/ada", null, null))).connections.len);
    try expectEqual(204, (try t.json(.PATCH, "/v1/me/connections/spotify", ada.token, .{ .shown = true })).status);
    const shown = (try t.parse(Profile, try t.json(.GET, "/v1/users/ada", null, null))).connections;
    try expectString("https://open.spotify.com/user/ada-s", shown[0].url.?);

    try expectEqual(204, (try t.json(.PATCH, "/v1/me/connections/spotify", ada.token, .{ .scrobbles = false })).status);
    _ = try t.pool.exec(due, .{});
    try expect(!try read(t));
    try expectEqual(204, (try t.json(.DELETE, "/v1/me/connections/spotify", ada.token, null)).status);
    try expectEqual(null, try listed(t, ada.token));
    try expectEqual(1, try t.count("select count(*) from scrobbles"));
    try expectEqual(200, (try t.json(.DELETE, "/v1/scrobbles?source=connection", ada.token, null)).status);
    try expectEqual(0, try t.count("select count(*) from scrobbles"));
}

test "a play that another scrobbler sent is not stored twice" {
    const fake = try Fake.start(allocator, &.{ tokens, plays, account });
    defer fake.deinit();
    const t = try start(fake);
    defer t.deinit();
    const ada = try t.user("ada");
    try expectEqual(200, (try t.json(.POST, "/v1/scrobbles", ada.token, .{ .scrobbles = .{.{ .artist = "Portishead", .title = "Roads", .listened_at = 1_700_000_020 }} })).status);
    try connect(t, ada.token);
    try expect(try read(t));
    try expectEqual(1, try t.count("select count(*) from scrobbles"));
}

test "only the user who left for the service can finish, and once" {
    const fake = try Fake.start(allocator, &.{ tokens, account });
    defer fake.deinit();
    const t = try start(fake);
    defer t.deinit();
    const ada = try t.user("ada");
    const eve = try t.user("eve");
    const state = try begin(t, ada.token);
    try expectEqual(409, try finish(t, eve.token, state));
    try expectEqual(409, try finish(t, ada.token, "x"));
    try expectEqual(0, try fake.count("/api/token"));
    try expectEqual(204, try finish(t, ada.token, state));
    try expectEqual(409, try finish(t, ada.token, state));
    const late = try begin(t, ada.token);
    _ = try t.pool.exec("update connection_requests set expires_at = now()", .{});
    try expectEqual(409, try finish(t, ada.token, late));
    try expectEqual(403, (try t.json(.GET, "/v1/me/connections", try t.newToken(ada.id, .api), null)).status);
}

test "an account the service refuses is told so, and an outage is another thing" {
    const fake = try Fake.start(allocator, &.{ tokens, .{ .match = "/v1/me", .status = 403, .times = 1 }, .{ .match = "/v1/me", .status = 500 } });
    defer fake.deinit();
    const t = try start(fake);
    defer t.deinit();
    const ada = try t.user("ada");
    try expectEqual(403, try finish(t, ada.token, try begin(t, ada.token)));
    try expectEqual(503, try finish(t, ada.token, try begin(t, ada.token)));
    try expectEqual(null, try listed(t, ada.token));
}

test "an old access token is renewed, and a lost grant asks the user to connect again" {
    const renewed: Route = .{ .match = "/api/token", .body = "{\"access_token\":\"a2\",\"expires_in\":3600}" };
    var first = tokens;
    first.times = 1;
    var second = renewed;
    second.times = 1;
    const fake = try Fake.start(allocator, &.{ first, second, .{ .match = "/api/token", .status = 400, .body = "{\"error\":\"invalid_grant\"}", .times = 1 }, tokens, .{ .match = "recently-played", .status = 401, .times = 1 }, plays, account });
    defer fake.deinit();
    const t = try start(fake);
    defer t.deinit();
    const ada = try t.user("ada");
    try connect(t, ada.token);
    try expect(try read(t));
    try expectEqual(1, try t.count("select count(*) from scrobbles"));
    try expectEqual(1, try t.count("select count(*) from connections where access_token = 'a2' and refresh_token = 'r1'"));

    _ = try t.pool.exec("update connections set next_check_at = now(), access_expires_at = now()", .{});
    try expect(try read(t));
    try expect((try listed(t, ada.token)).?.expired);
    try expectEqual(0, try t.count("select count(*) from connections where access_token is not null or refresh_token is not null"));
    _ = try t.pool.exec(due, .{});
    try expect(!try read(t));

    const through = try t.count("select read_through from connections");
    try connect(t, ada.token);
    try expect(!(try listed(t, ada.token)).?.expired);
    try expectEqual(through, try t.count("select read_through from connections"));
}

test "a limit stops all requests for as long as the service asks, also for who connects meanwhile" {
    const fake = try Fake.start(allocator, &.{ tokens, .{ .match = "recently-played", .status = 429, .retry_after = "43200", .times = 1 }, plays, account });
    defer fake.deinit();
    const t = try start(fake);
    defer t.deinit();
    const ada = try t.user("ada");
    const bob = try t.user("bob");
    const eve = try t.user("eve");
    for ([_][]const u8{ ada.token, bob.token }) |token| try connect(t, token);
    const away = try begin(t, eve.token);
    try expect(try read(t));
    try expectEqual(1, try t.count("select count(*) from service_pauses where ends_at > now() + interval '11 hours'"));

    const before = fake.requests().len;
    try expectEqual(503, try finish(t, eve.token, away));
    try expectEqual(503, (try t.json(.POST, "/v1/me/connections/spotify/authorize", ada.token, null)).status);
    _ = try t.pool.exec(due, .{});
    try expect(!try read(t));
    try expectEqual(before, fake.requests().len);
    try expect(!(try listed(t, ada.token)).?.expired);

    _ = try t.pool.exec("update service_pauses set ends_at = now()", .{});
    try expect(try read(t));
    try expectEqual(1, try t.count("select count(*) from scrobbles"));
}

test "a limit met while connecting counts too" {
    const fake = try Fake.start(allocator, &.{ tokens, .{ .match = "/v1/me", .status = 429, .retry_after = "43200" } });
    defer fake.deinit();
    const t = try start(fake);
    defer t.deinit();
    const ada = try t.user("ada");
    try expectEqual(503, try finish(t, ada.token, try begin(t, ada.token)));
    try expectEqual(1, try t.count("select count(*) from service_pauses where ends_at > now() + interval '11 hours'"));
}

test "without an app at the service there is nothing to connect" {
    const t = try TestApp.start(allocator, .{ .web_url = "https://fm.test" });
    defer t.deinit();
    const ada = try t.user("ada");
    try expectString("{\"services\":[]}", (try t.json(.GET, "/v1/me/connections", ada.token, null)).body);
    try expectEqual(404, (try t.json(.POST, "/v1/me/connections/spotify/authorize", ada.token, null)).status);
    try expectEqual(404, (try t.json(.POST, "/v1/me/connections/nothing/authorize", ada.token, null)).status);
}
