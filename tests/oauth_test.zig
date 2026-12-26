//! Third-party apps: registration, both OAuth flows, what a scope allows, and read limits.
const std = @import("std");
const harness = @import("harness.zig");

const TestApp = harness.TestApp;
const Response = harness.Response;
const allocator = std.testing.allocator;
const expect = std.testing.expect;
const expectEqual = std.testing.expectEqual;
const expectString = std.testing.expectEqualStrings;

/// The example pair of RFC 7636, appendix B.
const verifier = "dBjftJeZ4CVP-mB92K27uhbUJU1p1r_wW1gFWFOEjXk";
const challenge = "E9Melhoa2OwvFrEMTJguCHaoeK1t8URWbuGJSstw-cM";

const loopback = "http://127.0.0.1:9000/cb";

const App = struct { client_id: []const u8 };

fn register(t: *TestApp, owner: TestApp.User) !App {
    const response = try t.json(.POST, "/v1/me/apps", owner.token, .{ .name = "Bot", .redirect_uris = .{ loopback, "https://bot.example/cb" } });
    try expectEqual(201, response.status);
    return t.parse(App, response);
}

fn form(t: *TestApp, path: []const u8, comptime format: []const u8, args: anytype) !Response {
    const body = try std.fmt.allocPrint(t.arena.allocator(), format, args);
    return t.request(.POST, path, &.{.{ .name = "content-type", .value = "application/x-www-form-urlencoded" }}, body);
}

fn expectOauthError(t: *TestApp, response: Response, code: []const u8) !void {
    try expectEqual(400, response.status);
    try expectString(code, (try t.parse(struct { @"error": []const u8 }, response)).@"error");
}

/// The user approves on the website; returns the code the app receives.
fn approve(t: *TestApp, user: TestApp.User, app: App, scope: []const u8) ![]const u8 {
    const response = try t.json(.POST, "/v1/me/oauth/authorize", user.token, .{
        .client_id = app.client_id,
        .redirect_uri = loopback,
        .scope = scope,
        .state = "a b",
        .code_challenge = challenge,
        .approve = true,
    });
    try expectEqual(200, response.status);
    const redirect = (try t.parse(struct { redirect_to: []const u8 }, response)).redirect_to;
    const prefix = loopback ++ "?code=";
    try expect(std.mem.startsWith(u8, redirect, prefix));
    try expect(std.mem.endsWith(u8, redirect, "&state=a%20b"));
    return redirect[prefix.len..][0..32];
}

fn exchange(t: *TestApp, app: App, code: []const u8, proof: []const u8) !Response {
    return form(t, "/oauth/token", "grant_type=authorization_code&code={s}&client_id={s}&redirect_uri={s}&code_verifier={s}", .{ code, app.client_id, loopback, proof });
}

fn grant(t: *TestApp, user: TestApp.User, app: App, scope: []const u8) ![]const u8 {
    const response = try exchange(t, app, try approve(t, user, app, scope), verifier);
    try expectEqual(200, response.status);
    return (try t.parse(struct { access_token: []const u8 }, response)).access_token;
}

fn status(t: *TestApp, method: std.http.Method, path: []const u8, token: ?[]const u8) !u16 {
    return (try t.json(method, path, token, null)).status;
}

const play = .{ .scrobbles = .{.{ .artist = "Portishead", .title = "Roads", .listened_at = 1700000000 }} };

test "an app signs a user in with a public key and PKCE, never a secret" {
    const t = try TestApp.start(allocator, .{ .web_url = "http://web.invalid" });
    defer t.deinit();
    const owner = try t.user("dev");
    const user = try t.user("ann");
    const app = try register(t, owner);
    try expectEqual(32, app.client_id.len);

    const start = try t.request(.GET, try std.fmt.allocPrint(t.arena.allocator(), "/oauth/authorize?response_type=code&client_id={s}&redirect_uri={s}&scope=scrobble&state=xyz&code_challenge={s}&code_challenge_method=S256", .{ app.client_id, loopback, challenge }), &.{}, null);
    try expectEqual(302, start.status);
    try expect(std.mem.startsWith(u8, start.header("location").?, "http://web.invalid/oauth/authorize?client_id="));

    const about = try t.parse(struct { name: []const u8, owner: []const u8 }, try t.json(.GET, try std.fmt.allocPrint(t.arena.allocator(), "/v1/apps/{s}", .{app.client_id}), null, null));
    try expectString("Bot", about.name);
    try expectString("dev", about.owner);

    const code = try approve(t, user, app, "scrobble");
    try expectOauthError(t, try exchange(t, app, code, "wrong-wrong-wrong-wrong-wrong-wrong-wrong-w"), "invalid_grant");
    // A failed attempt spends the code.
    try expectOauthError(t, try exchange(t, app, code, verifier), "invalid_grant");

    const second = try approve(t, user, app, "scrobble");
    const granted = try exchange(t, app, second, verifier);
    try expectEqual(200, granted.status);
    try expectString("no-store", granted.header("cache-control").?);
    const token = try t.parse(struct { access_token: []const u8, token_type: []const u8, scope: []const u8 }, granted);
    try expectString("Bearer", token.token_type);
    try expectString("scrobble", token.scope);
    try expectOauthError(t, try exchange(t, app, second, verifier), "invalid_grant");

    const me = try t.parse(struct { username: []const u8 }, try t.json(.GET, "/v1/me", token.access_token, null));
    try expectString("ann", me.username);
}

test "authorization requests never redirect to an address the app did not register" {
    const t = try TestApp.start(allocator, .{ .web_url = "http://web.invalid" });
    defer t.deinit();
    const owner = try t.user("dev");
    const app = try register(t, owner);
    const a = t.arena.allocator();

    const foreign = try t.request(.GET, try std.fmt.allocPrint(a, "/oauth/authorize?response_type=code&client_id={s}&redirect_uri=https://evil.example/cb&code_challenge={s}&code_challenge_method=S256", .{ app.client_id, challenge }), &.{}, null);
    try expectEqual(400, foreign.status);
    // Loopback ports are picked at run time, so only the port may differ.
    const other_port = try t.request(.GET, try std.fmt.allocPrint(a, "/oauth/authorize?response_type=code&client_id={s}&redirect_uri=http://127.0.0.1:51000/cb&code_challenge={s}&code_challenge_method=S256", .{ app.client_id, challenge }), &.{}, null);
    try expectEqual(302, other_port.status);
    // Without PKCE the app is told, at its own address.
    const no_pkce = try t.request(.GET, try std.fmt.allocPrint(a, "/oauth/authorize?response_type=code&client_id={s}&redirect_uri=https://bot.example/cb&state=s", .{app.client_id}), &.{}, null);
    try expectEqual(302, no_pkce.status);
    try expectString("https://bot.example/cb?error=invalid_request&state=s", no_pkce.header("location").?);

    for ([_][]const u8{ "http://bot.example/cb", "javascript:alert(1)", "https://bot.example/cb#x", "https://bot.example/a b" }) |uri| {
        try expectEqual(400, (try t.json(.POST, "/v1/me/apps", owner.token, .{ .name = "x", .redirect_uris = .{uri} })).status);
    }
}

test "a terminal app signs in with a code the user types on the website" {
    const t = try TestApp.start(allocator, .{ .web_url = "http://web.invalid" });
    defer t.deinit();
    const owner = try t.user("dev");
    const user = try t.user("bea");
    const app = try register(t, owner);

    const started = try form(t, "/oauth/device_authorization", "client_id={s}&scope=scrobble", .{app.client_id});
    try expectEqual(200, started.status);
    const device = try t.parse(struct { device_code: []const u8, user_code: []const u8, verification_uri: []const u8, interval: u32 }, started);
    try expectString("http://web.invalid/oauth/device", device.verification_uri);
    try expectEqual(5, device.interval);
    try expectEqual(9, device.user_code.len);

    const poll = "grant_type=urn:ietf:params:oauth:grant-type:device_code&device_code={s}&client_id={s}";
    const args = .{ device.device_code, app.client_id };
    try expectOauthError(t, try form(t, "/oauth/token", poll, args), "authorization_pending");
    try expectOauthError(t, try form(t, "/oauth/token", poll, args), "slow_down");

    // Typed in lower case and without the dash.
    var typed: [8]u8 = undefined;
    _ = std.ascii.lowerString(typed[0..4], device.user_code[0..4]);
    _ = std.ascii.lowerString(typed[4..], device.user_code[5..]);
    const shown = try t.parse(struct { name: []const u8, scope: []const u8 }, try t.json(.GET, try std.fmt.allocPrint(t.arena.allocator(), "/v1/me/oauth/device/{s}", .{typed}), user.token, null));
    try expectString("Bot", shown.name);
    try expectString("scrobble", shown.scope);
    try expectEqual(204, (try t.json(.POST, "/v1/me/oauth/device", user.token, .{ .user_code = device.user_code, .approve = true })).status);

    _ = try t.pool.exec("update oauth_devices set polled_at = now() - interval '6 seconds'", .{});
    const granted = try form(t, "/oauth/token", poll, args);
    try expectEqual(200, granted.status);
    const token = (try t.parse(struct { access_token: []const u8 }, granted)).access_token;
    try expectEqual(200, (try t.json(.POST, "/v1/scrobbles", token, play)).status);
    try expectOauthError(t, try form(t, "/oauth/token", poll, args), "invalid_grant");

    const refused = try t.parse(struct { device_code: []const u8, user_code: []const u8 }, try form(t, "/oauth/device_authorization", "client_id={s}", .{app.client_id}));
    try expectEqual(204, (try t.json(.POST, "/v1/me/oauth/device", user.token, .{ .user_code = refused.user_code, .approve = false })).status);
    try expectOauthError(t, try form(t, "/oauth/token", poll, .{ refused.device_code, app.client_id }), "access_denied");
}

test "an app token does only what its scopes say, in every protocol" {
    const t = try TestApp.start(allocator, .{});
    defer t.deinit();
    const owner = try t.user("dev");
    const user = try t.user("cat");
    const app = try register(t, owner);
    const writer = try grant(t, user, app, "scrobble");
    const reader = try grant(t, user, app, "read:private");
    const nothing = try grant(t, user, app, "");
    try expectEqual(200, (try t.json(.PATCH, "/v1/me", user.token, .{ .is_private = true })).status);

    try expectEqual(200, (try t.json(.POST, "/v1/scrobbles", writer, play)).status);
    try expectEqual(403, (try t.json(.POST, "/v1/scrobbles", reader, play)).status);
    try expectEqual(403, (try t.json(.PUT, "/v1/now-playing", nothing, .{ .artist = "a", .title = "b" })).status);
    try expectEqual(403, try status(t, .DELETE, "/v1/now-playing", reader));

    try expectEqual(200, try status(t, .GET, "/v1/users/cat", reader));
    try expectEqual(404, try status(t, .GET, "/v1/users/cat", writer));
    try expectEqual(404, try status(t, .GET, "/v1/users/cat/scrobbles", nothing));
    try expectEqual(200, try status(t, .GET, "/v1/me/recommendations?kind=artists", reader));
    try expectEqual(200, try status(t, .GET, "/v1/me/neighbours", reader));
    try expectEqual(403, try status(t, .GET, "/v1/me/recommendations?kind=artists", writer));
    try expectEqual(403, try status(t, .GET, "/v1/users/dev/similarity", writer));

    // Never the account itself, whatever the scopes.
    const all = try grant(t, user, app, "scrobble read:private");
    try expectEqual(403, (try t.json(.PATCH, "/v1/me", all, .{ .is_private = false })).status);
    try expectEqual(403, (try t.json(.DELETE, "/v1/me", all, .{ .password = "whatever-password" })).status);
    try expectEqual(403, try status(t, .GET, "/v1/me/tokens", all));
    try expectEqual(403, try status(t, .GET, "/v1/me/apps", all));
    try expectEqual(403, try status(t, .GET, "/v1/me/authorizations", all));
    try expectEqual(403, (try t.json(.POST, "/v1/me/oauth/authorize", all, .{ .client_id = app.client_id, .redirect_uri = loopback, .code_challenge = challenge, .approve = true })).status);
    try expectEqual(403, try status(t, .DELETE, "/v1/scrobbles/1", all));

    const listen = .{ .listen_type = "single", .payload = .{.{ .listened_at = 1700000500, .track_metadata = .{ .artist_name = "a", .track_name = "b" } }} };
    const body = try std.json.Stringify.valueAlloc(t.arena.allocator(), listen, .{});
    for ([_]struct { token: []const u8, status: u16, valid: []const u8 }{
        .{ .token = reader, .status = 401, .valid = "\"valid\":false" },
        .{ .token = writer, .status = 200, .valid = "\"valid\":true" },
    }) |case| {
        const headers = [_]std.http.Header{.{ .name = "authorization", .value = try std.fmt.allocPrint(t.arena.allocator(), "Token {s}", .{case.token}) }};
        try expectEqual(case.status, (try t.request(.POST, "/1/submit-listens", &headers, body)).status);
        try expect(std.mem.find(u8, (try t.request(.GET, "/1/validate-token", &headers, null)).body, case.valid) != null);
    }
    try expectEqual(403, (try form(t, "/2.0/", "method=track.scrobble&api_key=x&sk={s}&artist=a&track=b&timestamp=1700000900", .{reader})).status);
    try expectEqual(200, (try form(t, "/2.0/", "method=track.scrobble&api_key=x&sk={s}&artist=a&track=b&timestamp=1700000900", .{writer})).status);
    // Roads, the ListenBrainz play and the Last.fm one.
    try expectEqual(3, try t.count("select count(*) from scrobbles"));
}

test "revoking ends access at once, by the user, the app or its deletion" {
    const t = try TestApp.start(allocator, .{});
    defer t.deinit();
    const owner = try t.user("dev");
    const user = try t.user("dan");
    const app = try register(t, owner);
    const first = try grant(t, user, app, "scrobble");
    const second = try grant(t, user, app, "read:private");

    const listed = try t.parse(struct { authorizations: []const struct { client_id: []const u8, name: []const u8, scope: []const u8 } }, try t.json(.GET, "/v1/me/authorizations", user.token, null));
    try expectEqual(1, listed.authorizations.len);
    try expectString("scrobble read:private", listed.authorizations[0].scope);
    // App tokens are not player tokens.
    try expectString("{\"tokens\":[]}", (try t.json(.GET, "/v1/me/tokens", user.token, null)).body);

    try expectEqual(200, (try form(t, "/oauth/revoke", "token={s}", .{first})).status);
    // A token that is already gone gets the same answer.
    try expectString("{}", (try form(t, "/oauth/revoke", "token={s}", .{first})).body);
    try expectEqual(401, try status(t, .GET, "/v1/me", first));
    try expectEqual(200, try status(t, .GET, "/v1/me", second));

    const path = try std.fmt.allocPrint(t.arena.allocator(), "/v1/me/authorizations/{s}", .{app.client_id});
    const unspent = try approve(t, user, app, "scrobble");
    try expectEqual(204, try status(t, .DELETE, path, user.token));
    try expectEqual(401, try status(t, .GET, "/v1/me", second));
    try expectOauthError(t, try exchange(t, app, unspent, verifier), "invalid_grant");
    try expectEqual(404, try status(t, .DELETE, path, user.token));

    const third = try grant(t, user, app, "");
    const listed_apps = try t.parse(struct { apps: []const struct { id: i64 } }, try t.json(.GET, "/v1/me/apps", owner.token, null));
    const app_path = try std.fmt.allocPrint(t.arena.allocator(), "/v1/me/apps/{d}", .{listed_apps.apps[0].id});
    try expectEqual(404, try status(t, .DELETE, app_path, user.token));
    try expectEqual(204, try status(t, .DELETE, app_path, owner.token));
    try expectEqual(401, try status(t, .GET, "/v1/me", third));
}

test "anonymous reads are limited, a key raises the limit and a signed-in user has none" {
    const t = try TestApp.start(allocator, .{ .anon_rate = 2, .key_rate = 4 });
    defer t.deinit();
    const owner = try t.user("dev");
    const app = try register(t, owner);
    const a = t.arena.allocator();

    for (0..2) |_| try expectEqual(200, try status(t, .GET, "/v1/users/dev", null));
    const limited = try t.request(.GET, "/v1/users/dev", &.{}, null);
    try expectEqual(429, limited.status);
    try expectString("60", limited.header("retry-after").?);
    // A made-up token is no way around it.
    try expectEqual(429, try status(t, .GET, "/v1/users/dev", "00000000000000000000000000000000"));

    const keyed = [_]std.http.Header{.{ .name = "x-api-key", .value = app.client_id }};
    for (0..3) |_| try expectEqual(200, (try t.request(.GET, "/v1/users/dev", &keyed, null)).status);
    try expectEqual(200, try status(t, .GET, try std.fmt.allocPrint(a, "/v1/users/dev?api_key={s}", .{app.client_id}), null));
    try expectEqual(429, (try t.request(.GET, "/v1/users/dev", &keyed, null)).status);
    // More keys from the same address buy nothing.
    const other = try register(t, owner);
    try expectEqual(429, (try t.request(.GET, "/v1/users/dev", &.{.{ .name = "x-api-key", .value = other.client_id }}, null)).status);

    for (0..5) |_| try expectEqual(200, try status(t, .GET, "/v1/users/dev", owner.token));
}

test "without a website the OAuth routes fail in the shape OAuth libraries read" {
    const t = try TestApp.start(allocator, .{});
    defer t.deinit();
    for ([_]Response{
        try form(t, "/oauth/device_authorization", "client_id=x", .{}),
        try t.request(.GET, "/oauth/authorize", &.{}, null),
    }) |response| {
        try expectEqual(500, response.status);
        try expectString("server_error", (try t.parse(struct { @"error": []const u8 }, response)).@"error");
    }
}

test "unknown API keys are refused and counted like anonymous reads" {
    const t = try TestApp.start(allocator, .{ .anon_rate = 2 });
    defer t.deinit();
    _ = try t.user("dev");
    for (0..2) |_| try expectEqual(401, try status(t, .GET, "/v1/users/dev?api_key=nope", null));
    try expectEqual(429, try status(t, .GET, "/v1/users/dev?api_key=00000000000000000000000000000000", null));
}

test "changing the password drops approvals that were not exchanged yet" {
    const t = try TestApp.start(allocator, .{ .web_url = "http://web.invalid" });
    defer t.deinit();
    const owner = try t.user("dev");
    const registered = try t.json(.POST, "/v1/auth/register", null, .{ .username = "eve", .password = "first-password" });
    const user: TestApp.User = .{ .id = 0, .name = "eve", .token = (try t.parse(struct { token: []const u8 }, registered)).token };
    const app = try register(t, owner);

    const code = try approve(t, user, app, "read:private");
    const device = try t.parse(struct { device_code: []const u8, user_code: []const u8 }, try form(t, "/oauth/device_authorization", "client_id={s}", .{app.client_id}));
    try expectEqual(204, (try t.json(.POST, "/v1/me/oauth/device", user.token, .{ .user_code = device.user_code, .approve = true })).status);

    try expectEqual(204, (try t.json(.POST, "/v1/me/password", user.token, .{ .current_password = "first-password", .new_password = "second-password" })).status);
    try expectOauthError(t, try exchange(t, app, code, verifier), "invalid_grant");
    try expectOauthError(t, try form(t, "/oauth/token", "grant_type=urn:ietf:params:oauth:grant-type:device_code&device_code={s}&client_id={s}", .{ device.device_code, app.client_id }), "invalid_grant");
}

test "nothing asked for while the password changes outlives the change" {
    const t = try TestApp.start(allocator, .{ .web_url = "http://web.invalid" });
    defer t.deinit();
    const app = try register(t, try t.user("dev"));
    try expectEqual(201, (try t.json(.POST, "/v1/auth/register", null, .{ .username = "eve", .password = "first-password" })).status);
    const eve = try t.count("select id from users where username = 'eve'");
    const device = try t.parse(struct { user_code: []const u8 }, try form(t, "/oauth/device_authorization", "client_id={s}", .{app.client_id}));
    const request_token: [32]u8 = @splat('a');
    _ = try t.pool.exec("insert into lastfm_requests (token_hash, api_key, expires_at) values (sha256(decode($1, 'hex')), 'key', now() + interval '1 hour')", .{&request_token});

    const Case = struct { path: []const u8, body: []const u8, want: u16 = 401 };
    const a = t.arena.allocator();
    for ([_]Case{
        .{ .path = "/v1/me/tokens", .body = "{\"name\":\"player\"}" },
        .{ .path = "/v1/me/oauth/authorize", .body = try std.fmt.allocPrint(a, "{{\"client_id\":\"{s}\",\"redirect_uri\":\"{s}\",\"code_challenge\":\"{s}\",\"approve\":true}}", .{ app.client_id, loopback, challenge }) },
        .{ .path = "/v1/me/oauth/device", .body = try std.fmt.allocPrint(a, "{{\"user_code\":\"{s}\",\"approve\":true}}", .{device.user_code}) },
        .{ .path = "/v1/me/lastfm/authorize", .body = "{\"callback\":\"https://app.example/\",\"api_key\":\"key\"}" },
        .{ .path = "/v1/me/lastfm/approve", .body = "{\"token\":\"" ++ request_token ++ "\"}" },
        // The old password was right when it was checked.
        .{ .path = "/v1/me/password", .body = "{\"current_password\":\"first-password\",\"new_password\":\"stolen-password\"}", .want = 403 },
    }) |case| {
        const headers = [_]std.http.Header{.{ .name = "authorization", .value = try std.fmt.allocPrint(a, "Bearer {s}", .{try t.newToken(eve, .session)}) }};
        const holder = try t.pool.acquire();
        defer t.pool.release(holder);
        // What a password change does, stopped before its commit.
        try holder.begin();
        _ = try holder.exec("update users set password_hash = password_hash || 'x' where id = $1", .{eve});
        _ = try holder.exec("delete from tokens where user_id = $1", .{eve});
        const io = std.testing.io;
        var asking = try io.concurrent(TestApp.request, .{ t, .POST, case.path, &headers, case.body });
        var waited: usize = 0;
        while (try t.count("select count(*) from pg_stat_activity where datname = current_database() and wait_event_type = 'Lock'") == 0 and waited < 1000) : (waited += 1) try io.sleep(.fromMilliseconds(5), .awake);
        try holder.commit();
        const response = try asking.await(io);
        expectEqual(case.want, response.status) catch |err| {
            std.debug.print("{s}: {s}\n", .{ case.path, response.body });
            return err;
        };
        _ = try t.pool.exec("update users set password_hash = rtrim(password_hash, 'x') where id = $1", .{eve});
    }
    try expectEqual(0, try t.count("select (select count(*) from tokens where user_id <> 1) + (select count(*) from oauth_codes) + (select count(*) from oauth_devices where user_id is not null) + (select count(*) from lastfm_requests where user_id is not null)"));
}

test "app names cannot hide or reorder characters" {
    const t = try TestApp.start(allocator, .{});
    defer t.deinit();
    const owner = try t.user("dev");
    for ([_][]const u8{ "a\u{202E}b", "fem\u{200B}me", "\u{2066}x", "a\u{0085}" }) |name| {
        try expectEqual(400, (try t.json(.POST, "/v1/me/apps", owner.token, .{ .name = name })).status);
    }
    try expectEqual(201, (try t.json(.POST, "/v1/me/apps", owner.token, .{ .name = "Björk ボット" })).status);
}
