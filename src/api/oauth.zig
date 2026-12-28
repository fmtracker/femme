//! Third-party apps and OAuth 2.0: the authorization code flow with PKCE (RFC 7636) and the
//! device flow (RFC 8628). Apps are public clients: the `client_id` is the API key and there is no
//! secret, so nothing has to be hidden inside a program or typed in by its users.
const std = @import("std");
const httpz = @import("httpz");
const pg = @import("pg");
const api = @import("common.zig");
const auth = @import("../auth.zig");
const db = @import("../db/db.zig");
const upstream = @import("../upstream.zig");
const RequestContext = @import("../app.zig").RequestContext;

const Allocator = std.mem.Allocator;

const max_redirect_uris = 5;
const code_lifetime_seconds = 10 * 60;
const poll_interval_seconds = 5;
const device_grant = "urn:ietf:params:oauth:grant-type:device_code";

pub fn routes(router: anytype) void {
    router.get("/v1/me/apps", listApps, .{});
    router.post("/v1/me/apps", createApp, .{});
    router.delete("/v1/me/apps/:id", deleteApp, .{});
    router.get("/v1/apps/:client_id", about, .{});
    router.get("/oauth/authorize", startAuthorization, .{});
    router.post("/v1/me/oauth/authorize", decideAuthorization, .{});
    router.post("/oauth/device_authorization", startDevice, .{});
    router.get("/v1/me/oauth/device/:user_code", showDevice, .{});
    router.post("/v1/me/oauth/device", decideDevice, .{});
    router.post("/oauth/token", issueToken, .{});
    router.post("/oauth/revoke", revoke, .{});
    router.get("/v1/me/authorizations", listAuthorizations, .{});
    router.delete("/v1/me/authorizations/:client_id", deleteAuthorization, .{});
}

const ErrorCode = enum {
    invalid_request,
    invalid_client,
    invalid_grant,
    invalid_scope,
    unsupported_grant_type,
    authorization_pending,
    slow_down,
    access_denied,
    expired_token,
    temporarily_unavailable,
    server_error,
};

/// The error shape of RFC 6749, which OAuth libraries read.
fn oauthError(res: *httpz.Response, code: ErrorCode, description: []const u8) !void {
    res.status = switch (code) {
        .server_error => 500,
        .temporarily_unavailable => 429,
        else => 400,
    };
    try res.json(.{ .@"error" = @tagName(code), .error_description = description }, .{});
}

/// For errors no handler answered.
pub fn fail(res: *httpz.Response, bad_request: bool) !void {
    if (bad_request) return oauthError(res, .invalid_request, "malformed percent escape");
    try oauthError(res, .server_error, "internal error");
}

pub fn appExists(conn: *pg.Conn, client_id: []const u8) !bool {
    var row = try conn.row("select 1 from apps where client_id = $1", .{client_id}) orelse return false;
    try row.deinit();
    return true;
}

const Client = struct { id: i64, name: []const u8, owner: []const u8, redirect_uris: []const u8 };

fn findApp(conn: *pg.Conn, arena: Allocator, client_id: []const u8) !?Client {
    // Client ids are hex, which also keeps bytes the database would reject out of the query.
    if (auth.parseSecret(client_id) == null) return null;
    return db.one(Client, conn, arena,
        \\select a.id, a.name, u.username, a.redirect_uris from apps a join users u on u.id = a.owner_id
        \\where a.client_id = $1
    , .{client_id});
}

/// `https`, a loopback address for programs on the user's machine, or a reverse-domain scheme for
/// installed apps (RFC 8252). The domain dot rules out `javascript:` and `data:`.
fn validRedirectUri(uri: []const u8) bool {
    if (uri.len > 500) return false;
    for (uri) |c| if (c <= ' ' or c >= 0x7f or c == '#') return false;
    if (std.mem.startsWith(u8, uri, "https://")) return uri.len > "https://".len;
    if (loopbackParts(uri) != null) return true;
    const colon = std.mem.findScalar(u8, uri, ':') orelse return false;
    const scheme = uri[0..colon];
    for (scheme) |c| if (!std.ascii.isAlphanumeric(c) and c != '.' and c != '-' and c != '+') return false;
    return scheme.len > 0 and std.ascii.isAlphabetic(scheme[0]) and std.mem.findScalar(u8, scheme, '.') != null;
}

/// A loopback redirect URI without its port: what comes before and after it.
fn loopbackParts(uri: []const u8) ?struct { host: []const u8, rest: []const u8 } {
    for ([_][]const u8{ "http://127.0.0.1", "http://[::1]" }) |host| {
        if (!std.mem.startsWith(u8, uri, host)) continue;
        var end = host.len;
        if (end < uri.len and uri[end] == ':') {
            end += 1;
            while (end < uri.len and std.ascii.isDigit(uri[end])) end += 1;
        }
        if (end < uri.len and uri[end] != '/' and uri[end] != '?') return null;
        return .{ .host = host, .rest = uri[end..] };
    }
    return null;
}

/// Exact match, except that a loopback redirect may use any port.
fn registered(client: Client, uri: []const u8) bool {
    if (!validRedirectUri(uri)) return false;
    var known = std.mem.tokenizeScalar(u8, client.redirect_uris, '\n');
    while (known.next()) |candidate| {
        if (std.mem.eql(u8, candidate, uri)) return true;
        const a = loopbackParts(candidate) orelse continue;
        const b = loopbackParts(uri) orelse continue;
        if (std.mem.eql(u8, a.host, b.host) and std.mem.eql(u8, a.rest, b.rest)) return true;
    }
    return false;
}

/// `uri` with the non-null parameters appended to its query.
pub fn withParams(arena: Allocator, uri: []const u8, params: []const struct { []const u8, ?[]const u8 }) ![]const u8 {
    var out: std.ArrayList(u8) = .empty;
    try out.appendSlice(arena, uri);
    var separator: u8 = if (std.mem.findScalar(u8, uri, '?') == null) '?' else '&';
    for (params) |param| {
        const value = param[1] orelse continue;
        try out.print(arena, "{c}{s}=", .{ separator, param[0] });
        try upstream.encode(arena, &out, value);
        separator = '&';
    }
    return out.items;
}

/// An S256 challenge is 32 bytes in unpadded base64url.
fn validChallenge(challenge: []const u8) bool {
    if (challenge.len != 43) return false;
    for (challenge) |c| if (!std.ascii.isAlphanumeric(c) and c != '-' and c != '_') return false;
    return true;
}

fn verifierMatches(verifier: []const u8, challenge: []const u8) bool {
    if (verifier.len < 43 or verifier.len > 128) return false;
    var digest: [32]u8 = undefined;
    std.crypto.hash.sha2.Sha256.hash(verifier, &digest, .{});
    var encoded: [43]u8 = undefined;
    _ = std.base64.url_safe_no_pad.Encoder.encode(&encoded, &digest);
    return std.mem.eql(u8, &encoded, challenge);
}

// Developers.

/// Whether valid UTF-8 has no control, zero-width or direction-changing code point, any of which
/// could make one app's name look like another's on the consent page.
fn showsAsWritten(name: []const u8) bool {
    var points: std.unicode.Utf8Iterator = .{ .bytes = name, .i = 0 };
    while (points.nextCodepoint()) |point| switch (point) {
        0...0x1f, 0x7f...0x9f, 0x200b...0x200f, 0x2028...0x202e, 0x2060...0x2069, 0xfeff => return false,
        else => {},
    };
    return true;
}

const AppInput = struct { name: []const u8, redirect_uris: []const []const u8 = &.{} };

fn createApp(context: *RequestContext, req: *httpz.Request, res: *httpz.Response) !void {
    const caller = try context.require(req, res, .session) orelse return;
    const values = context.app.values();
    if (!values.apps) return api.turnedOff(res, "new apps");
    const body = api.parseBody(AppInput, req) catch return api.fail(res, .invalid_request, "expected name and redirect_uris");
    if (body.name.len == 0 or body.name.len > 100 or !std.unicode.utf8ValidateSlice(body.name))
        return api.fail(res, .invalid_request, "names are 1 to 100 bytes");
    if (!showsAsWritten(body.name)) return api.fail(res, .invalid_request, "names have no control or invisible characters");
    if (body.redirect_uris.len > max_redirect_uris) return api.fail(res, .invalid_request, "at most 5 redirect_uris");
    for (body.redirect_uris) |uri| {
        if (!validRedirectUri(uri)) return api.fail(res, .invalid_request, "redirect_uris are https, http://127.0.0.1 or a reverse-domain scheme, without a fragment");
    }
    const client_id = std.fmt.bytesToHex(try auth.newSecret(context.app.io), .lower);
    const uris = try std.mem.join(req.arena, "\n", body.redirect_uris);

    const conn = try context.app.pool.acquire();
    defer context.app.pool.release(conn);
    try conn.begin();
    errdefer db.rollback(conn);
    // Serializes this user's registrations so the limit holds.
    _ = try conn.exec("select 1 from users where id = $1 for update", .{caller.user_id});
    const Created = struct { id: i64, created_at: i64 };
    const created = try db.one(Created, conn, req.arena,
        \\insert into apps (owner_id, name, client_id, redirect_uris)
        \\select $1, $2, $3, $4 where (select count(*) from apps where owner_id = $1) < $5
        \\returning id, extract(epoch from created_at)::bigint
    , .{ caller.user_id, body.name, &client_id, uris, @as(i32, @intCast(values.apps_per_user)) }) orelse {
        try conn.rollback();
        return api.failWith(res, .invalid_request, "at most {d} apps per account", .{values.apps_per_user});
    };
    try conn.commit();
    res.status = 201;
    try res.json(.{ .id = created.id, .client_id = &client_id, .name = body.name, .redirect_uris = body.redirect_uris, .created_at = created.created_at }, .{});
}

fn listApps(context: *RequestContext, req: *httpz.Request, res: *httpz.Response) !void {
    const caller = try context.require(req, res, .session) orelse return;
    const conn = try context.app.pool.acquire();
    defer context.app.pool.release(conn);
    const Row = struct { id: i64, client_id: []const u8, name: []const u8, redirect_uris: []const u8, created_at: i64 };
    const rows = try db.all(Row, conn, req.arena, "select id, client_id, name, redirect_uris, extract(epoch from created_at)::bigint from apps where owner_id = $1 order by id", .{caller.user_id});
    const Listed = struct { id: i64, client_id: []const u8, name: []const u8, redirect_uris: []const []const u8, created_at: i64 };
    const apps = try req.arena.alloc(Listed, rows.len);
    for (rows, apps) |row, *app| {
        var uris: std.ArrayList([]const u8) = .empty;
        var lines = std.mem.tokenizeScalar(u8, row.redirect_uris, '\n');
        while (lines.next()) |uri| try uris.append(req.arena, uri);
        app.* = .{ .id = row.id, .client_id = row.client_id, .name = row.name, .redirect_uris = uris.items, .created_at = row.created_at };
    }
    try res.json(.{ .apps = apps }, .{});
}

fn deleteApp(context: *RequestContext, req: *httpz.Request, res: *httpz.Response) !void {
    const caller = try context.require(req, res, .session) orelse return;
    const id = std.fmt.parseInt(i64, req.param("id").?, 10) catch return api.fail(res, .not_found, "no such app");
    // Its tokens and pending approvals go with it.
    const deleted = try context.app.pool.exec("delete from apps where id = $1 and owner_id = $2", .{ id, caller.user_id });
    if (deleted != 1) return api.fail(res, .not_found, "no such app");
    res.status = 204;
}

/// What the website shows before a user approves.
fn about(context: *RequestContext, req: *httpz.Request, res: *httpz.Response) !void {
    const conn = try context.app.pool.acquire();
    defer context.app.pool.release(conn);
    const client = try findApp(conn, req.arena, req.param("client_id").?) orelse return api.fail(res, .not_found, "no such app");
    try res.json(.{ .name = client.name, .owner = client.owner }, .{});
}

// Authorization code flow.

/// Where an app sends the user's browser. A bad client or redirect URI is answered here; other
/// mistakes go back to the app; a good request moves to the website's consent page.
fn startAuthorization(context: *RequestContext, req: *httpz.Request, res: *httpz.Response) !void {
    const web = context.app.config.web_url orelse return oauthError(res, .server_error, "no website is configured");
    const query = try req.query();
    const client_id = query.get("client_id") orelse "";
    const redirect_uri = query.get("redirect_uri") orelse "";
    const client = client: {
        const conn = try context.app.pool.acquire();
        defer context.app.pool.release(conn);
        break :client try findApp(conn, req.arena, client_id) orelse return oauthError(res, .invalid_client, "unknown client_id");
    };
    if (!registered(client, redirect_uri)) return oauthError(res, .invalid_request, "redirect_uri is not registered for this app");

    const state = query.get("state");
    const scope = query.get("scope") orelse "";
    const challenge = query.get("code_challenge") orelse "";
    const mistake: ?[]const u8 = if (!std.mem.eql(u8, query.get("response_type") orelse "", "code"))
        "unsupported_response_type"
    else if (!validChallenge(challenge) or !std.mem.eql(u8, query.get("code_challenge_method") orelse "", "S256"))
        "invalid_request"
    else if (auth.Scopes.parse(scope) == null)
        "invalid_scope"
    else
        null;

    res.status = 302;
    res.header("Location", if (mistake) |code|
        try withParams(res.arena, redirect_uri, &.{ .{ "error", code }, .{ "state", state } })
    else
        try withParams(res.arena, try std.mem.concat(res.arena, u8, &.{ web, "/oauth/authorize" }), &.{
            .{ "client_id", client_id }, .{ "redirect_uri", redirect_uri }, .{ "scope", scope },
            .{ "state", state },         .{ "code_challenge", challenge },
        }));
}

const Decision = struct {
    client_id: []const u8,
    redirect_uri: []const u8,
    scope: []const u8 = "",
    state: ?[]const u8 = null,
    code_challenge: []const u8,
    approve: bool,
};

/// The website's answer for the signed-in user: where to send the browser next.
fn decideAuthorization(context: *RequestContext, req: *httpz.Request, res: *httpz.Response) !void {
    const caller = try context.require(req, res, .session) orelse return;
    const body = api.parseBody(Decision, req) catch return api.fail(res, .invalid_request, "expected client_id, redirect_uri, code_challenge and approve");
    const scopes = auth.Scopes.parse(body.scope) orelse return api.fail(res, .invalid_request, "unknown scope");
    if (!validChallenge(body.code_challenge)) return api.fail(res, .invalid_request, "invalid code_challenge");
    const secret = try auth.newSecret(context.app.io);

    const conn = try context.app.pool.acquire();
    defer context.app.pool.release(conn);
    const client = try findApp(conn, req.arena, body.client_id) orelse return api.fail(res, .not_found, "no such app");
    if (!registered(client, body.redirect_uri)) return api.fail(res, .invalid_request, "redirect_uri is not registered for this app");
    if (!body.approve) {
        return res.json(.{ .redirect_to = try withParams(req.arena, body.redirect_uri, &.{ .{ "error", "access_denied" }, .{ "state", body.state } }) }, .{});
    }
    _ = try conn.exec("delete from oauth_codes where expires_at < now()", .{});
    try conn.begin();
    errdefer db.rollback(conn);
    if (!try auth.holdToken(conn, caller)) return api.signedOut(res, conn);
    _ = try conn.exec(
        \\insert into oauth_codes (code_hash, app_id, user_id, redirect_uri, code_challenge, scope, expires_at)
        \\values ($1, $2, $3, $4, $5, $6, now() + make_interval(secs => $7::int))
    , .{ &auth.tokenHash(secret), client.id, caller.user_id, body.redirect_uri, body.code_challenge, scopes.text(), @as(i32, code_lifetime_seconds) });
    try conn.commit();
    const code = std.fmt.bytesToHex(secret, .lower);
    try res.json(.{ .redirect_to = try withParams(req.arena, body.redirect_uri, &.{ .{ "code", &code }, .{ "state", body.state } }) }, .{});
}

// Device flow.

/// No vowels, so codes spell no words, and nothing that reads like a digit (RFC 8628, 6.1).
const user_code_alphabet = "BCDFGHJKLMNPQRSTVWXZ";

fn newUserCode(io: std.Io) ![8]u8 {
    var code: [8]u8 = undefined;
    var filled: usize = 0;
    while (filled < code.len) {
        var random: [16]u8 = undefined;
        try io.randomSecure(&random);
        for (random) |byte| {
            // Bytes from 240 up would favour the first letters.
            if (byte >= 240 or filled == code.len) continue;
            code[filled] = user_code_alphabet[byte % user_code_alphabet.len];
            filled += 1;
        }
    }
    return code;
}

/// What a user typed, without dashes and spaces and in upper case.
fn normalizeUserCode(text: []const u8) ?[8]u8 {
    var code: [8]u8 = undefined;
    var length: usize = 0;
    for (text) |c| {
        if (c == '-' or c == ' ') continue;
        const upper = std.ascii.toUpper(c);
        if (length == code.len or std.mem.findScalar(u8, user_code_alphabet, upper) == null) return null;
        code[length] = upper;
        length += 1;
    }
    return if (length == code.len) code else null;
}

fn startDevice(context: *RequestContext, req: *httpz.Request, res: *httpz.Response) !void {
    const web = context.app.config.web_url orelse return oauthError(res, .server_error, "no website is configured");
    const fields = try req.formData();
    const scopes = auth.Scopes.parse(fields.get("scope") orelse "") orelse return oauthError(res, .invalid_scope, "unknown scope");
    const secret = try auth.newSecret(context.app.io);
    const user_code = try newUserCode(context.app.io);
    const bucket = try std.fmt.allocPrint(req.arena, "device:{s}", .{try context.clientIp(req)});

    const conn = try context.app.pool.acquire();
    defer context.app.pool.release(conn);
    // Anyone may start one and each is a row.
    if (try auth.hit(conn, bucket, 60 * 60) > 30) return oauthError(res, .temporarily_unavailable, "too many sign-ins, try again later");
    const client = try findApp(conn, req.arena, fields.get("client_id") orelse "") orelse return oauthError(res, .invalid_client, "unknown client_id");
    _ = try conn.exec("delete from oauth_devices where expires_at < now() - interval '1 hour'", .{});
    _ = try conn.exec(
        \\insert into oauth_devices (device_code_hash, user_code, app_id, scope, expires_at)
        \\values ($1, $2, $3, $4, now() + make_interval(secs => $5::int))
    , .{ &auth.tokenHash(secret), &user_code, client.id, scopes.text(), @as(i32, code_lifetime_seconds) });

    const shown = try std.fmt.allocPrint(req.arena, "{s}-{s}", .{ user_code[0..4], user_code[4..] });
    const verification_uri = try std.mem.concat(req.arena, u8, &.{ web, "/oauth/device" });
    res.header("Cache-Control", "no-store");
    try res.json(.{
        .device_code = &std.fmt.bytesToHex(secret, .lower),
        .user_code = shown,
        .verification_uri = verification_uri,
        .verification_uri_complete = try withParams(req.arena, verification_uri, &.{.{ "user_code", shown }}),
        .expires_in = code_lifetime_seconds,
        .interval = poll_interval_seconds,
    }, .{});
}

/// The signed-in user's view of a typed code. Guesses are limited per user.
fn userCode(res: *httpz.Response, conn: *pg.Conn, arena: Allocator, user_id: i64, text: []const u8) !?[8]u8 {
    const bucket = try std.fmt.allocPrint(arena, "usercode:{d}", .{user_id});
    if (try auth.hit(conn, bucket, 15 * 60) > 20) {
        try api.fail(res, .rate_limited, "too many codes tried, try again later");
        return null;
    }
    return normalizeUserCode(text) orelse {
        try api.fail(res, .not_found, "no such code");
        return null;
    };
}

fn showDevice(context: *RequestContext, req: *httpz.Request, res: *httpz.Response) !void {
    const caller = try context.require(req, res, .session) orelse return;
    const conn = try context.app.pool.acquire();
    defer context.app.pool.release(conn);
    const code = try userCode(res, conn, req.arena, caller.user_id, req.param("user_code").?) orelse return;
    const Row = struct { name: []const u8, owner: []const u8, scope: []const u8 };
    const row = try db.one(Row, conn, req.arena,
        \\select a.name, u.username, d.scope from oauth_devices d
        \\join apps a on a.id = d.app_id join users u on u.id = a.owner_id
        \\where d.user_code = $1 and d.user_id is null and not d.denied and d.expires_at > now()
    , .{&code}) orelse return api.fail(res, .not_found, "no such code");
    try res.json(row, .{});
}

fn decideDevice(context: *RequestContext, req: *httpz.Request, res: *httpz.Response) !void {
    const caller = try context.require(req, res, .session) orelse return;
    const body = api.parseBody(struct { user_code: []const u8, approve: bool }, req) catch
        return api.fail(res, .invalid_request, "expected user_code and approve");
    const conn = try context.app.pool.acquire();
    defer context.app.pool.release(conn);
    const code = try userCode(res, conn, req.arena, caller.user_id, body.user_code) orelse return;
    try conn.begin();
    errdefer db.rollback(conn);
    if (!try auth.holdToken(conn, caller)) return api.signedOut(res, conn);
    const updated = try conn.exec(
        \\update oauth_devices set user_id = case when $3::boolean then $2::bigint end, denied = not $3::boolean
        \\where user_code = $1 and user_id is null and not denied and expires_at > now()
    , .{ &code, caller.user_id, body.approve });
    try conn.commit();
    if (updated != 1) return api.fail(res, .not_found, "no such code");
    res.status = 204;
}

// Tokens.

fn issueToken(context: *RequestContext, req: *httpz.Request, res: *httpz.Response) !void {
    res.header("Cache-Control", "no-store");
    const fields = try req.formData();
    const grant_type = fields.get("grant_type") orelse return oauthError(res, .invalid_request, "grant_type is required");
    if (std.mem.eql(u8, grant_type, "authorization_code")) return exchangeCode(context, req, res);
    if (std.mem.eql(u8, grant_type, device_grant)) return pollDevice(context, req, res);
    try oauthError(res, .unsupported_grant_type, "use authorization_code or the device code grant");
}

fn respondWithToken(res: *httpz.Response, token: []const u8, scope: []const u8) !void {
    try res.json(.{ .access_token = token, .token_type = "Bearer", .scope = scope }, .{});
}

fn exchangeCode(context: *RequestContext, req: *httpz.Request, res: *httpz.Response) !void {
    const fields = try req.formData();
    const secret = auth.parseSecret(fields.get("code") orelse "") orelse return oauthError(res, .invalid_grant, "unknown code");
    const client_id = fields.get("client_id") orelse "";
    const redirect_uri = fields.get("redirect_uri") orelse "";
    const verifier = fields.get("code_verifier") orelse "";

    const conn = try context.app.pool.acquire();
    defer context.app.pool.release(conn);
    try conn.begin();
    errdefer db.rollback(conn);
    const Code = struct { app_id: i64, user_id: i64, client_id: []const u8, redirect_uri: []const u8, code_challenge: []const u8, scope: []const u8 };
    // Deleting first makes the code single use, whether or not the rest is right.
    const code = try db.one(Code, conn, req.arena,
        \\delete from oauth_codes c using apps a
        \\where c.code_hash = $1 and a.id = c.app_id and c.expires_at > now()
        \\returning c.app_id, c.user_id, a.client_id, c.redirect_uri, c.code_challenge, c.scope
    , .{&auth.tokenHash(secret)}) orelse {
        try conn.rollback();
        return oauthError(res, .invalid_grant, "unknown or expired code");
    };
    if (!std.mem.eql(u8, code.client_id, client_id) or !std.mem.eql(u8, code.redirect_uri, redirect_uri) or !verifierMatches(verifier, code.code_challenge)) {
        try conn.commit();
        return oauthError(res, .invalid_grant, "client_id, redirect_uri or code_verifier does not match");
    }
    const token = try auth.createAppToken(context.app, conn, code.user_id, code.app_id, code.scope);
    try conn.commit();
    try respondWithToken(res, &token, code.scope);
}

fn pollDevice(context: *RequestContext, req: *httpz.Request, res: *httpz.Response) !void {
    const fields = try req.formData();
    const secret = auth.parseSecret(fields.get("device_code") orelse "") orelse return oauthError(res, .invalid_grant, "unknown device_code");
    const client_id = fields.get("client_id") orelse "";
    const hash = auth.tokenHash(secret);

    const conn = try context.app.pool.acquire();
    defer context.app.pool.release(conn);
    try conn.begin();
    errdefer db.rollback(conn);
    const Device = struct { app_id: i64, client_id: []const u8, scope: []const u8, user_id: ?i64, denied: bool, expired: bool, too_soon: bool };
    // The row lock makes concurrent polls issue one token.
    const device = try db.one(Device, conn, req.arena,
        \\select d.app_id, a.client_id, d.scope, d.user_id, d.denied, d.expires_at <= now(),
        \\  coalesce(d.polled_at > now() - make_interval(secs => $2::int), false)
        \\from oauth_devices d join apps a on a.id = d.app_id where d.device_code_hash = $1 for update of d
    , .{ &hash, @as(i32, poll_interval_seconds) });
    const found = device orelse {
        try conn.rollback();
        return oauthError(res, .invalid_grant, "unknown device_code");
    };
    if (!std.mem.eql(u8, found.client_id, client_id)) {
        try conn.rollback();
        return oauthError(res, .invalid_grant, "unknown device_code");
    }
    const refusal: ?ErrorCode = if (found.expired)
        .expired_token
    else if (found.denied)
        .access_denied
    else if (found.too_soon)
        .slow_down
    else if (found.user_id == null)
        .authorization_pending
    else
        null;
    if (refusal) |code| {
        _ = try conn.exec("update oauth_devices set polled_at = now() where device_code_hash = $1", .{&hash});
        try conn.commit();
        return oauthError(res, code, switch (code) {
            .expired_token => "the code has expired",
            .access_denied => "the user refused",
            .slow_down => "poll less often",
            else => "the user has not answered yet",
        });
    }
    _ = try conn.exec("delete from oauth_devices where device_code_hash = $1", .{&hash});
    const token = try auth.createAppToken(context.app, conn, found.user_id.?, found.app_id, found.scope);
    try conn.commit();
    try respondWithToken(res, &token, found.scope);
}

/// RFC 7009: holding a token is enough to revoke it, and an unknown one is not an error.
fn revoke(context: *RequestContext, req: *httpz.Request, res: *httpz.Response) !void {
    const fields = try req.formData();
    const text = fields.get("token") orelse return oauthError(res, .invalid_request, "token is required");
    if (auth.parseSecret(text)) |secret| {
        _ = try context.app.pool.exec("delete from tokens where token_hash = $1 and kind = 'app'", .{&auth.tokenHash(secret)});
    }
    // `.{}` is a tuple, which JSON writes as [].
    try res.json(struct {}{}, .{});
}

// Users.

fn listAuthorizations(context: *RequestContext, req: *httpz.Request, res: *httpz.Response) !void {
    const caller = try context.require(req, res, .session) orelse return;
    const conn = try context.app.pool.acquire();
    defer context.app.pool.release(conn);
    const Row = struct { client_id: []const u8, name: []const u8, owner: []const u8, scopes: []const u8, created_at: i64 };
    const rows = try db.all(Row, conn, req.arena,
        \\select a.client_id, a.name, u.username, string_agg(t.scope, ' '), extract(epoch from min(t.created_at))::bigint
        \\from tokens t join apps a on a.id = t.app_id join users u on u.id = a.owner_id
        \\where t.user_id = $1 group by a.id, u.username order by a.id
    , .{caller.user_id});
    const Listed = struct { client_id: []const u8, name: []const u8, owner: []const u8, scope: []const u8, created_at: i64 };
    const authorizations = try req.arena.alloc(Listed, rows.len);
    for (rows, authorizations) |row, *authorization| {
        // Every stored scope is one this server wrote.
        const scopes = auth.Scopes.parse(row.scopes) orelse return error.UnknownScope;
        authorization.* = .{ .client_id = row.client_id, .name = row.name, .owner = row.owner, .scope = scopes.text(), .created_at = row.created_at };
    }
    try res.json(.{ .authorizations = authorizations }, .{});
}

/// Takes back everything the user granted the app, including approvals not yet exchanged.
fn deleteAuthorization(context: *RequestContext, req: *httpz.Request, res: *httpz.Response) !void {
    const caller = try context.require(req, res, .session) orelse return;
    const conn = try context.app.pool.acquire();
    defer context.app.pool.release(conn);
    const client = try findApp(conn, req.arena, req.param("client_id").?) orelse return api.fail(res, .not_found, "no such authorization");
    try conn.begin();
    errdefer db.rollback(conn);
    // Pending approvals first: an exchange under way holds its row until its token exists.
    const codes = try conn.exec("delete from oauth_codes where app_id = $1 and user_id = $2", .{ client.id, caller.user_id });
    const devices = try conn.exec("delete from oauth_devices where app_id = $1 and user_id = $2", .{ client.id, caller.user_id });
    const tokens = try conn.exec("delete from tokens where app_id = $1 and user_id = $2", .{ client.id, caller.user_id });
    try conn.commit();
    if ((codes orelse 0) + (devices orelse 0) + (tokens orelse 0) == 0) return api.fail(res, .not_found, "no such authorization");
    res.status = 204;
}
