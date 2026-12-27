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
    return TestApp.start(allocator, .{ .web_url = "https://fm.test", .connections_key = @splat(7), .services = .initFill(.{ .auth_url = fake.url, .api_url = fake.url }) });
}

const own_app = "0123456789abcdef0123456789abcdef";
const other_app = "ffffffffffffffffffffffffffffffff";

fn param(url: []const u8, comptime name: []const u8) []const u8 {
    const rest = url[std.mem.find(u8, url, name ++ "=").? + name.len + 1 ..];
    return rest[0 .. std.mem.findScalar(u8, rest, '&') orelse rest.len];
}

fn leave(t: *TestApp, token: []const u8, app: []const u8) ![]const u8 {
    const answer = try t.json(.POST, "/v1/me/connections/spotify/authorize", token, .{ .client_id = app });
    try expectEqual(200, answer.status);
    return (try t.parse(struct { redirect_to: []const u8 }, answer)).redirect_to;
}

fn begin(t: *TestApp, token: []const u8) ![]const u8 {
    const url = try leave(t, token, own_app);
    try expect(std.mem.find(u8, url, "redirect_uri=https%3A%2F%2Ffm.test%2Fsettings%2Fconnections%2Fspotify") != null);
    return param(url, "state");
}

fn finish(t: *TestApp, token: []const u8, state: []const u8) !u16 {
    return (try t.json(.POST, "/v1/me/connections/spotify", token, .{ .code = "c", .state = state })).status;
}

fn connect(t: *TestApp, token: []const u8) !void {
    try expectEqual(204, try finish(t, token, try begin(t, token)));
}

/// The worker reads the plays, and it does not know the website.
fn read(t: *TestApp) !bool {
    const web_url = t.app.config.web_url;
    t.app.config.web_url = null;
    defer t.app.config.web_url = web_url;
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

test "a play that another scrobbler sends late is not stored twice, and a repeat is" {
    const fake = try Fake.start(allocator, &.{ tokens, plays, account });
    defer fake.deinit();
    const t = try start(fake);
    defer t.deinit();
    const ada = try t.user("ada");
    const bob = try t.user("bob");
    try connect(t, ada.token);
    try expect(try read(t));
    const Sent = struct { accepted: i64, duplicates: i64 };
    const sent = struct {
        fn at(app: *TestApp, token: []const u8, listened_at: i64) !Sent {
            return app.parse(Sent, try app.json(.POST, "/v1/scrobbles", token, .{ .scrobbles = .{.{ .artist = "Portishead", .title = "Roads", .listened_at = listened_at }} }));
        }
    };
    // The track is 200 seconds long, and Spotify's play began at 1700000000.
    try expectEqual(Sent{ .accepted = 0, .duplicates = 1 }, try sent.at(t, ada.token, 1_700_000_020));
    try expectEqual(Sent{ .accepted = 0, .duplicates = 1 }, try sent.at(t, ada.token, 1_699_999_900));
    try expectEqual(Sent{ .accepted = 1, .duplicates = 0 }, try sent.at(t, ada.token, 1_700_000_200));
    try expectEqual(Sent{ .accepted = 1, .duplicates = 0 }, try sent.at(t, bob.token, 1_700_000_020));
    try expectEqual(3, try t.count("select count(*) from scrobbles"));
}

/// One track of an answer. The seconds count from 1700000000.
inline fn item(comptime title: []const u8, comptime seconds: u32, comptime ended: []const u8) []const u8 {
    return "{\"played_at\":\"2023-11-14T" ++ ended ++ "Z\",\"track\":{\"name\":\"" ++ title ++ "\",\"duration_ms\":" ++ std.fmt.comptimePrint("{d}", .{seconds * 1000}) ++ ",\"artists\":[{\"name\":\"A\"}]}}";
}

fn startOf(t: *TestApp, title: []const u8) !i64 {
    var row = (try t.pool.row("select extract(epoch from s.listened_at)::bigint - 1700000000 from scrobbles s join tracks x on x.id = s.track_id where x.title = $1", .{title})).?;
    const at = try row.get(i64, 0);
    try row.deinit();
    return at;
}

test "a skipped track begins when the one before it ended, also when that one was read earlier" {
    // 22:13:20 is 1700000000.
    const first: Route = .{ .match = "recently-played", .times = 1, .body = "{\"items\":[" ++ item("Skipped", 300, "22:17:20") ++ "," ++ item("Whole", 200, "22:16:40") ++ "]}" };
    const second: Route = .{ .match = "recently-played", .body = "{\"items\":[" ++ item("Later", 300, "22:18:20") ++ "]}" };
    const fake = try Fake.start(allocator, &.{ tokens, first, second, account });
    defer fake.deinit();
    const t = try start(fake);
    defer t.deinit();
    const ada = try t.user("ada");
    try connect(t, ada.token);
    try expect(try read(t));
    try expectEqual(0, try startOf(t, "Whole"));
    try expectEqual(200, try startOf(t, "Skipped"));
    _ = try t.pool.exec(due, .{});
    try expect(try read(t));
    try expectEqual(240, try startOf(t, "Later"));
    // Nobody listened for longer than there was time.
    try expectEqual(100_000, try t.count("select sum(played_ms)::bigint from scrobbles"));
}

test "a track that was started over is two plays" {
    const over: Route = .{ .match = "recently-played", .body = "{\"items\":[" ++ item("Again", 200, "22:17:20") ++ "," ++ item("Again", 200, "22:14:00") ++ "," ++ item("Before", 200, "22:13:20") ++ "]}" };
    const fake = try Fake.start(allocator, &.{ tokens, over, account });
    defer fake.deinit();
    const t = try start(fake);
    defer t.deinit();
    const ada = try t.user("ada");
    try connect(t, ada.token);
    try expect(try read(t));
    try expectEqual(2, try t.count("select count(*) from scrobbles s join tracks x on x.id = s.track_id where x.title = 'Again'"));
    _ = try t.pool.exec(due, .{});
    try expect(try read(t));
    try expectEqual(3, try t.count("select count(*) from scrobbles"));
}

test "a long track that was stopped early is stored once, whoever tells first" {
    // 20 minutes long, and stopped 5 minutes after it began.
    const long: Route = .{ .match = "recently-played", .body = "{\"items\":[" ++ item("Long", 1200, "22:18:20") ++ "]}" };
    const fake = try Fake.start(allocator, &.{ tokens, long, account });
    defer fake.deinit();
    const t = try start(fake);
    defer t.deinit();
    const ada = try t.user("ada");
    const bob = try t.user("bob");
    const play = .{ .scrobbles = .{.{ .artist = "A", .title = "Long", .listened_at = 1_700_000_000, .duration_ms = 1_200_000, .played_ms = 300_000 }} };
    try expectEqual(200, (try t.json(.POST, "/v1/scrobbles", ada.token, play)).status);
    try connect(t, ada.token);
    try expect(try read(t));
    try expectEqual(1, try t.count("select count(*) from scrobbles"));

    try connect(t, bob.token);
    try expect(try read(t));
    try expectEqual(200, (try t.json(.POST, "/v1/scrobbles", bob.token, play)).status);
    try expectEqual(2, try t.count("select count(*) from scrobbles"));
}

test "another account is not shown before the user says so, and the same one stays" {
    var first = account;
    first.times = 2;
    const fake = try Fake.start(allocator, &.{ tokens, first, .{ .match = "/v1/me", .body = "{\"id\":\"other\",\"display_name\":\"Other\"}" } });
    defer fake.deinit();
    const t = try start(fake);
    defer t.deinit();
    const ada = try t.user("ada");
    try connect(t, ada.token);
    try expectEqual(204, (try t.json(.PATCH, "/v1/me/connections/spotify", ada.token, .{ .shown = true })).status);
    try connect(t, ada.token);
    try expect((try listed(t, ada.token)).?.shown);
    try connect(t, ada.token);
    const other = (try listed(t, ada.token)).?;
    try expectString("Other", other.account_name);
    try expect(!other.shown);
}

test "the worker reads everyone who is due before it asks MusicBrainz" {
    const fake = try Fake.start(allocator, &.{ tokens, plays, account });
    defer fake.deinit();
    const t = try TestApp.start(allocator, .{ .web_url = "https://fm.test", .connections_key = @splat(7), .mb_public_url = fake.url, .services = .initFill(.{ .auth_url = fake.url, .api_url = fake.url }) });
    defer t.deinit();
    for ([_][]const u8{ "ada", "bob", "eve" }) |name| try connect(t, (try t.user(name)).token);

    const io = std.testing.io;
    var worker = try io.concurrent(femme.worker.run, .{ &t.app, femme.worker.Options{ .idle = .fromMilliseconds(20) } });
    var waited: usize = 0;
    while (try fake.count("/ws/2/") == 0 and waited < 500) : (waited += 1) try io.sleep(.fromMilliseconds(20), .awake);
    try std.testing.expectError(error.Canceled, worker.cancel(io));

    var read_first: usize = 0;
    for (fake.requests()) |seen| {
        if (std.mem.find(u8, seen.target, "/ws/2/") != null) break;
        if (std.mem.find(u8, seen.target, "recently-played") != null) read_first += 1;
    } else return error.NothingAsked;
    try expectEqual(3, read_first);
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
    try expect(std.mem.find(u8, fake.requests()[3].body, "refresh_token=r1&client_id=" ++ own_app) != null);

    _ = try t.pool.exec("update connections set next_check_at = now(), access_expires_at = now()", .{});
    try expect(try read(t));
    try expect((try listed(t, ada.token)).?.expired);
    try expectEqual(0, try t.count("select count(*) from connections where tokens is not null"));
    _ = try t.pool.exec(due, .{});
    try expect(!try read(t));

    const through = try t.count("select read_through from connections");
    try connect(t, ada.token);
    try expect(!(try listed(t, ada.token)).?.expired);
    try expectEqual(through, try t.count("select read_through from connections"));
}

test "a limit stops all requests of that app for as long as the service asks, also for who connects meanwhile" {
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
    try expectEqual(503, (try t.json(.POST, "/v1/me/connections/spotify/authorize", ada.token, .{ .client_id = own_app })).status);
    _ = try t.pool.exec(due, .{});
    try expect(!try read(t));
    try expectEqual(before, fake.requests().len);
    try expect(!(try listed(t, ada.token)).?.expired);

    try expectEqual(204, try finish(t, eve.token, param(try leave(t, eve.token, other_app), "state")));
    try expect(try read(t));
    try expectEqual(1, try t.count("select count(*) from scrobbles"));

    _ = try t.pool.exec("update service_pauses set ends_at = now()", .{});
    try expect(try read(t));
    try expectEqual(2, try t.count("select count(*) from scrobbles"));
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

test "the code is exchanged by the app that was started with, and with its verifier" {
    const fake = try Fake.start(allocator, &.{ tokens, account });
    defer fake.deinit();
    const t = try start(fake);
    defer t.deinit();
    const ada = try t.user("ada");
    const url = try leave(t, ada.token, other_app);
    try expectString(other_app, param(url, "client_id"));
    _ = try begin(t, ada.token);
    try expectEqual(204, try finish(t, ada.token, param(url, "state")));

    const body = fake.requests()[0].body;
    try expectString(other_app, param(body, "client_id"));
    var digest: [32]u8 = undefined;
    std.crypto.hash.sha2.Sha256.hash(param(body, "code_verifier"), &digest, .{});
    var challenge: [43]u8 = undefined;
    try expectString(std.base64.url_safe_no_pad.Encoder.encode(&challenge, &digest), param(url, "code_challenge"));

    for ([_][]const u8{ "", "short", "../../../../../../../../../../../", own_app ++ "0" }) |bad|
        try expectEqual(400, (try t.json(.POST, "/v1/me/connections/spotify/authorize", ada.token, .{ .client_id = bad })).status);
}

test "stored tokens are of no use without the key, or to another user" {
    var secret = tokens;
    secret.body = "{\"access_token\":\"open-sesame\",\"expires_in\":3600,\"refresh_token\":\"again-sesame\"}";
    const fake = try Fake.start(allocator, &.{ secret, plays, account });
    defer fake.deinit();
    const t = try start(fake);
    defer t.deinit();
    const ada = try t.user("ada");
    const bob = try t.user("bob");
    try connect(t, ada.token);
    try expectEqual(0, try t.count("select count(*) from connections where position('sesame'::bytea in tokens) > 0"));

    const before = fake.requests().len;
    t.app.config.connections_key = @splat(8);
    try expect(try read(t));
    t.app.config.connections_key = @splat(7);
    _ = try t.pool.exec("update connections set next_check_at = now(), user_id = $1", .{bob.id});
    try expect(try read(t));
    try expectEqual(before, fake.requests().len);

    _ = try t.pool.exec("update connections set next_check_at = now(), user_id = $1", .{ada.id});
    try expect(try read(t));
    try expectEqual(1, try t.count("select count(*) from scrobbles"));
}

test "an app that may no longer read asks the user to connect again" {
    const fake = try Fake.start(allocator, &.{ tokens, .{ .match = "recently-played", .status = 403 }, account });
    defer fake.deinit();
    const t = try start(fake);
    defer t.deinit();
    const ada = try t.user("ada");
    try connect(t, ada.token);
    try expect(try read(t));
    try expect((try listed(t, ada.token)).?.expired);
}

test "without a key for the tokens there is nothing to connect" {
    const t = try TestApp.start(allocator, .{ .web_url = "https://fm.test" });
    defer t.deinit();
    const ada = try t.user("ada");
    try expectString("{\"services\":[]}", (try t.json(.GET, "/v1/me/connections", ada.token, null)).body);
    try expectEqual(404, (try t.json(.POST, "/v1/me/connections/spotify/authorize", ada.token, .{ .client_id = own_app })).status);
    try expectEqual(404, (try t.json(.POST, "/v1/me/connections/nothing/authorize", ada.token, null)).status);
}
