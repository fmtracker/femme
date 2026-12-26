const std = @import("std");
const femme = @import("femme");
const harness = @import("harness.zig");

const TestApp = harness.TestApp;
const allocator = std.testing.allocator;
const expect = std.testing.expect;
const expectEqual = std.testing.expectEqual;
const expectString = std.testing.expectEqualStrings;

const User = struct { username: []const u8, is_private: bool, created_at: i64 };
const Session = struct { token: []const u8, user: User };
const Failure = struct { @"error": struct { code: []const u8 } };
const Token = struct { id: i64, name: ?[]const u8, kind: []const u8, token: ?[]const u8 = null };

const password = "correct horse";
const wrong_login = "{\"error\":{\"code\":\"unauthorized\",\"message\":\"wrong username or password\"}}";

fn register(t: *TestApp, name: []const u8) !Session {
    const response = try t.json(.POST, "/v1/auth/register", null, .{ .username = name, .password = password });
    try expectEqual(201, response.status);
    return t.parse(Session, response);
}

fn login(t: *TestApp, name: []const u8, secret: []const u8) !harness.Response {
    return t.json(.POST, "/v1/auth/login", null, .{ .username = name, .password = secret });
}

fn code(t: *TestApp, response: harness.Response) ![]const u8 {
    return (try t.parse(Failure, response)).@"error".code;
}

test "registering signs the user in and names are unique in any letter case" {
    const t = try TestApp.start(allocator, .{});
    defer t.deinit();

    const session = try register(t, "Alice_1");
    try expectEqual(32, session.token.len);
    for (session.token) |c| try expect(std.ascii.isDigit(c) or (c >= 'a' and c <= 'f'));
    try expectString("Alice_1", session.user.username);
    try expectEqual(false, session.user.is_private);

    const me = try t.json(.GET, "/v1/me", session.token, null);
    try expectEqual(200, me.status);
    try expectString("Alice_1", (try t.parse(User, me)).username);

    const again = try t.json(.POST, "/v1/auth/register", null, .{ .username = "alice_1", .password = password });
    try expectEqual(409, again.status);
    try expectString("username_taken", try code(t, again));
}

test "usernames and passwords outside the limits are refused" {
    const t = try TestApp.start(allocator, .{});
    defer t.deinit();

    const cases = [_]struct { name: []const u8, secret: []const u8 }{
        .{ .name = "a", .secret = password },
        .{ .name = &@as([33]u8, @splat('a')), .secret = password },
        .{ .name = "has space", .secret = password },
        .{ .name = "björk", .secret = password },
        .{ .name = "bob", .secret = "1234567" },
        .{ .name = "bob", .secret = &@as([129]u8, @splat('x')) },
    };
    for (cases) |case| {
        const response = try t.json(.POST, "/v1/auth/register", null, .{ .username = case.name, .password = case.secret });
        try expectEqual(400, response.status);
        try expectString("invalid_request", try code(t, response));
    }
    const garbage = try t.request(.POST, "/v1/auth/register", &.{}, "{");
    try expectEqual(400, garbage.status);
}

test "login works and every failure looks the same" {
    const t = try TestApp.start(allocator, .{});
    defer t.deinit();
    _ = try register(t, "carol");

    const good = try login(t, "CAROL", password);
    try expectEqual(200, good.status);
    try expectString("carol", (try t.parse(Session, good)).user.username);

    for ([_][2][]const u8{ .{ "carol", "wrong password" }, .{ "nobody", password }, .{ "not a name", password } }) |pair| {
        const bad = try login(t, pair[0], pair[1]);
        try expectEqual(401, bad.status);
        try expectString(wrong_login, bad.body);
    }
}

test "the eleventh failed login is rate limited" {
    const t = try TestApp.start(allocator, .{});
    defer t.deinit();
    _ = try register(t, "dave");

    for (0..10) |_| try expectEqual(401, (try login(t, "dave", "wrong password")).status);
    const limited = try login(t, "dave", password);
    try expectEqual(429, limited.status);
    try expectString("rate_limited", try code(t, limited));
    // Another name has its own budget.
    try expectEqual(401, (try login(t, "erin", password)).status);
}

test "successful logins do not use up the failure budget" {
    const t = try TestApp.start(allocator, .{});
    defer t.deinit();
    _ = try register(t, "frank");

    for (0..11) |_| try expectEqual(200, (try login(t, "frank", password)).status);
}

test "registration is limited per client address, taken from the proxy only when trusted" {
    const t = try TestApp.start(allocator, .{ .trust_proxy = true });
    defer t.deinit();

    var name_buffer: [8]u8 = undefined;
    for (0..6) |i| {
        const name = try std.fmt.bufPrint(&name_buffer, "user{d}", .{i});
        const json = try std.json.Stringify.valueAlloc(t.arena.allocator(), .{ .username = name, .password = password }, .{});
        const response = try t.request(.POST, "/v1/auth/register", &.{.{ .name = "x-forwarded-for", .value = "203.0.113.9, 198.51.100.1" }}, json);
        try expectEqual(@as(u16, if (i < 5) 201 else 429), response.status);
    }
    const other = try t.request(.POST, "/v1/auth/register", &.{.{ .name = "x-forwarded-for", .value = "198.51.100.2" }}, "{\"username\":\"user9\",\"password\":\"correct horse\"}");
    try expectEqual(201, other.status);
}

test "logout ends only the current session" {
    const t = try TestApp.start(allocator, .{});
    defer t.deinit();
    const first = try register(t, "gina");
    const second = try t.parse(Session, try login(t, "gina", password));

    try expectEqual(204, (try t.json(.POST, "/v1/auth/logout", first.token, null)).status);
    try expectEqual(401, (try t.json(.GET, "/v1/me", first.token, null)).status);
    try expectEqual(200, (try t.json(.GET, "/v1/me", second.token, null)).status);
}

test "missing, malformed and expired tokens are unauthorized" {
    const t = try TestApp.start(allocator, .{});
    defer t.deinit();
    const session = try register(t, "hank");

    for ([_]?[]const u8{ null, "nope", "00000000000000000000000000000000" }) |token| {
        const response = try t.json(.GET, "/v1/me", token, null);
        try expectEqual(401, response.status);
        try expectString("unauthorized", try code(t, response));
    }
    _ = try t.pool.exec("update tokens set expires_at = now() - interval '1 second'", .{});
    try expectEqual(401, (try t.json(.GET, "/v1/me", session.token, null)).status);
}

test "a session lasts 30 days" {
    const t = try TestApp.start(allocator, .{});
    defer t.deinit();
    _ = try register(t, "ivan");

    var row = (try t.pool.row("select round(extract(epoch from expires_at - created_at) / 86400)::int from tokens", .{})).?;
    try expectEqual(30, try row.get(i32, 0));
    try row.deinit();
}

test "privacy can be switched" {
    const t = try TestApp.start(allocator, .{});
    defer t.deinit();
    const session = try register(t, "judy");

    const patched = try t.json(.PATCH, "/v1/me", session.token, .{ .is_private = true });
    try expectEqual(200, patched.status);
    try expectEqual(true, (try t.parse(User, patched)).is_private);
    try expectEqual(true, (try t.parse(User, try t.json(.GET, "/v1/me", session.token, null))).is_private);
}

test "changing the password needs the old one and ends every other token" {
    const t = try TestApp.start(allocator, .{});
    defer t.deinit();
    const current = try register(t, "kate");
    const other = try t.parse(Session, try login(t, "kate", password));
    const api = try t.parse(Token, try t.json(.POST, "/v1/me/tokens", current.token, .{ .name = "player" }));

    const refused = try t.json(.POST, "/v1/me/password", current.token, .{ .current_password = "wrong password", .new_password = "another secret" });
    try expectEqual(403, refused.status);
    const short = try t.json(.POST, "/v1/me/password", current.token, .{ .current_password = password, .new_password = "short" });
    try expectEqual(400, short.status);

    const changed = try t.json(.POST, "/v1/me/password", current.token, .{ .current_password = password, .new_password = "another secret" });
    try expectEqual(204, changed.status);
    try expectEqual(200, (try t.json(.GET, "/v1/me", current.token, null)).status);
    try expectEqual(401, (try t.json(.GET, "/v1/me", other.token, null)).status);
    // Whoever had the password could sign in a player too. An unknown token is 401, a player's 403.
    try expectEqual(401, (try t.json(.GET, "/v1/me", api.token.?, null)).status);
    try expectEqual(1, try t.count("select count(*) from tokens"));
    try expectEqual(401, (try login(t, "kate", password)).status);
    try expectEqual(200, (try login(t, "kate", "another secret")).status);
}

test "deleting the account needs the password and removes everything" {
    const t = try TestApp.start(allocator, .{});
    defer t.deinit();
    const session = try register(t, "liam");

    try expectEqual(403, (try t.json(.DELETE, "/v1/me", session.token, .{ .password = "wrong password" })).status);
    try expectEqual(204, (try t.json(.DELETE, "/v1/me", session.token, .{ .password = password })).status);
    try expectEqual(401, (try t.json(.GET, "/v1/me", session.token, null)).status);
    var row = (try t.pool.row("select (select count(*) from users) + (select count(*) from tokens)", .{})).?;
    try expectEqual(0, try row.get(i64, 0));
    try row.deinit();
    _ = try register(t, "liam");
}

test "API tokens are shown once, listed without secrets and revocable only by their owner" {
    const t = try TestApp.start(allocator, .{});
    defer t.deinit();
    const owner = try register(t, "mona");
    const stranger = try register(t, "nick");

    const created = try t.json(.POST, "/v1/me/tokens", owner.token, .{ .name = "player" });
    try expectEqual(201, created.status);
    const api = try t.parse(Token, created);
    try expectString("api", api.kind);
    try expectEqual(32, api.token.?.len);

    const listed = try t.parse(struct { tokens: []const Token }, try t.json(.GET, "/v1/me/tokens", owner.token, null));
    try expectEqual(1, listed.tokens.len);
    try expectString("player", listed.tokens[0].name.?);
    try expectEqual(null, listed.tokens[0].token);

    // A player can check its token, but not manage the account.
    try expectString("mona", (try t.parse(User, try t.json(.GET, "/v1/me", api.token.?, null))).username);
    try expectEqual(403, (try t.json(.PATCH, "/v1/me", api.token.?, .{ .is_private = true })).status);
    try expectEqual(403, (try t.json(.GET, "/v1/me/tokens", api.token.?, null)).status);
    try expectEqual(403, (try t.json(.POST, "/v1/auth/logout", api.token.?, null)).status);
    try expectEqual(403, (try t.json(.DELETE, "/v1/me", api.token.?, .{ .password = password })).status);

    const path = try std.fmt.allocPrint(t.arena.allocator(), "/v1/me/tokens/{d}", .{api.id});
    try expectEqual(404, (try t.json(.DELETE, path, stranger.token, null)).status);
    try expectEqual(204, (try t.json(.DELETE, path, owner.token, null)).status);
    try expectEqual(401, (try t.json(.GET, "/v1/me", api.token.?, null)).status);
    try expectEqual(404, (try t.json(.DELETE, path, owner.token, null)).status);
}

test "two registrations of one name at once give one account" {
    const t = try TestApp.start(allocator, .{});
    defer t.deinit();

    const Attempt = struct {
        fn run(port: u16, name: []const u8, status: *u16) !void {
            var client: std.http.Client = .{ .io = std.testing.io, .allocator = std.testing.allocator };
            defer client.deinit();
            var buffer: [64]u8 = undefined;
            const url = try std.fmt.bufPrint(&buffer, "http://127.0.0.1:{d}/v1/auth/register", .{port});
            var body: [96]u8 = undefined;
            const json = try std.fmt.bufPrint(&body, "{{\"username\":\"{s}\",\"password\":\"correct horse\"}}", .{name});
            const result = try client.fetch(.{ .location = .{ .url = url }, .method = .POST, .payload = json, .keep_alive = false });
            status.* = @backingInt(result.status);
        }
    };
    var first: u16 = 0;
    var second: u16 = 0;
    var a = try std.testing.io.concurrent(Attempt.run, .{ t.port, "olga", &first });
    var b = try std.testing.io.concurrent(Attempt.run, .{ t.port, "OLGA", &second });
    const ra = a.await(std.testing.io);
    const rb = b.await(std.testing.io);
    try ra;
    try rb;
    try expectEqual(201 + 409, @as(u32, first) + second);
}

test "failed logins across many names are limited per address" {
    const t = try TestApp.start(allocator, .{});
    defer t.deinit();
    _ = try register(t, "quinn");

    var buffer: [16]u8 = undefined;
    for (0..50) |i| try expectEqual(401, (try login(t, try std.fmt.bufPrint(&buffer, "guess{d}", .{i}), password)).status);
    try expectEqual(429, (try login(t, "quinn", password)).status);
    // A refused address stops creating per-name buckets.
    try expectEqual(429, (try login(t, "another", password)).status);
    try expectEqual(0, try t.count("select count(*) from rate_limits where bucket like 'login:another:%'"));
}

test "a proxy that appends its own forwarded header wins over the client's" {
    const t = try TestApp.start(allocator, .{ .trust_proxy = true });
    defer t.deinit();

    var name_buffer: [8]u8 = undefined;
    var forged_buffer: [16]u8 = undefined;
    for (0..6) |i| {
        const body = try std.json.Stringify.valueAlloc(t.arena.allocator(), .{ .username = try std.fmt.bufPrint(&name_buffer, "rita{d}", .{i}), .password = password }, .{});
        const response = try t.request(.POST, "/v1/auth/register", &.{
            .{ .name = "x-forwarded-for", .value = try std.fmt.bufPrint(&forged_buffer, "203.0.113.{d}", .{i}) },
            .{ .name = "x-forwarded-for", .value = "198.51.100.1" },
        }, body);
        try expectEqual(@as(u16, if (i < 5) 201 else 429), response.status);
    }
}

test "a login verified against a password that has since changed gets no session" {
    const t = try TestApp.start(allocator, .{});
    defer t.deinit();
    _ = try register(t, "sam");
    const account = try femme.auth.login(&t.app, t.arena.allocator(), "sam", password, "test");
    const conn = try t.pool.acquire();
    defer t.pool.release(conn);
    try expect(try femme.auth.createLoginToken(&t.app, conn, account, .session) != null);
    _ = try conn.exec("update users set password_hash = 'changed'", .{});
    try expectEqual(null, try femme.auth.createLoginToken(&t.app, conn, account, .session));
}

test "IPv6 clients are rate limited by their /64" {
    var arena: std.heap.ArenaAllocator = .init(allocator);
    defer arena.deinit();
    const a = arena.allocator();
    const first = try femme.auth.clientIp(a, false, try std.Io.net.IpAddress.parseLiteral("[2001:db8:1:2::1]:1000"), null);
    const second = try femme.auth.clientIp(a, false, try std.Io.net.IpAddress.parseLiteral("[2001:db8:1:2:ffff::9]:2000"), null);
    const other = try femme.auth.clientIp(a, false, try std.Io.net.IpAddress.parseLiteral("[2001:db8:1:3::1]:1000"), null);
    const mapped = try femme.auth.clientIp(a, false, try std.Io.net.IpAddress.parseLiteral("[::ffff:192.0.2.1]:1000"), null);
    const plain = try femme.auth.clientIp(a, false, try std.Io.net.IpAddress.parseLiteral("192.0.2.1:2000"), null);
    try std.testing.expectEqualStrings(plain, mapped);
    try expectString(first, second);
    try expect(!std.mem.eql(u8, first, other));
}
