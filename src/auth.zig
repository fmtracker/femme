//! Passwords, tokens and rate limits.
const std = @import("std");
const pg = @import("pg");
const App = @import("app.zig").App;
const db = @import("db/db.zig");

const Allocator = std.mem.Allocator;
const argon2 = std.crypto.pwhash.argon2;

pub const TokenKind = enum { session, api, lastfm };

/// The owner of the token a request carries.
pub const Identity = struct { user_id: i64, token_id: i64, kind: TokenKind, username: []const u8 };

/// A new token. `text` is the only copy of the secret.
pub const Token = struct { id: i64, created_at: i64, text: [32]u8 };

pub fn validUsername(name: []const u8) bool {
    if (name.len < 2 or name.len > 32) return false;
    for (name) |c| if (!std.ascii.isAlphanumeric(c) and c != '_' and c != '-') return false;
    return true;
}

pub fn validPassword(password: []const u8) bool {
    return password.len >= 8 and password.len <= 128;
}

/// The lookup key of a valid username.
pub fn usernameKey(arena: Allocator, name: []const u8) ![]const u8 {
    return std.ascii.allocLowerString(arena, name);
}

pub fn hashPassword(app: *App, arena: Allocator, password: []const u8) ![]const u8 {
    // Each hash holds 19 MiB, so only a few run at once.
    try app.password_slots.wait(app.io);
    defer app.password_slots.post(app.io);
    const out = try arena.alloc(u8, 128);
    return argon2.strHash(password, .{ .allocator = app.allocator, .params = .owasp_2id }, out, app.io);
}

/// Verified for unknown usernames so their answer takes as long as a wrong password.
const dummy_hash = "$argon2id$v=19$m=19456,t=2,p=1$c29tZXNhbHRzb21lc2FsdA$AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA";

fn passwordMatches(app: *App, hash: []const u8, password: []const u8) !bool {
    try app.password_slots.wait(app.io);
    defer app.password_slots.post(app.io);
    argon2.strVerify(hash, password, .{ .allocator = app.allocator }, app.io) catch |err| switch (err) {
        error.PasswordVerificationFailed => return false,
        else => return err,
    };
    return true;
}

pub const Account = struct { id: i64, username: []const u8, is_private: bool, created_at: i64 };

pub const account_columns = "id, username, is_private, extract(epoch from created_at)::bigint";

pub const LoginError = error{ BadCredentials, RateLimited };

/// Checks a username and password, counting failures per name and client address.
pub fn login(app: *App, arena: Allocator, username: []const u8, password: []const u8, ip: []const u8) !Account {
    const valid = validUsername(username) and validPassword(password);
    // Invalid names share one bucket per address, so they cannot grow the table without bound.
    const key = if (valid) try usernameKey(arena, username) else "";
    const bucket = try std.fmt.allocPrint(arena, "login:{s}:{s}", .{ key, ip });

    const conn = try app.pool.acquire();
    defer app.pool.release(conn);
    // Counted before the check so concurrent guesses cannot slip past the limit.
    if (try hit(conn, bucket, 15 * 60) > 10) return error.RateLimited;

    const Row = struct { id: i64, username: []const u8, is_private: bool, created_at: i64, password_hash: []const u8 };
    const found = if (valid) try db.one(Row, conn, arena, "select " ++ account_columns ++ ", password_hash from users where username_key = $1", .{key}) else null;
    const matches = try passwordMatches(app, if (found) |row| row.password_hash else dummy_hash, password);
    const row = found orelse return error.BadCredentials;
    if (!matches) return error.BadCredentials;

    _ = try conn.exec("update rate_limits set count = count - 1 where bucket = $1", .{bucket});
    return .{ .id = row.id, .username = row.username, .is_private = row.is_private, .created_at = row.created_at };
}

/// Adds one to the bucket, starting over once its window has passed, and returns the count.
pub fn hit(conn: *pg.Conn, bucket: []const u8, window_seconds: i32) !i32 {
    var row = (try conn.row(
        \\insert into rate_limits as r (bucket, window_start, count) values ($1, now(), 1)
        \\on conflict (bucket) do update set
        \\  window_start = case when r.window_start < now() - make_interval(secs => $2::int) then now() else r.window_start end,
        \\  count = case when r.window_start < now() - make_interval(secs => $2::int) then 1 else r.count + 1 end
        \\returning count
    , .{ bucket, window_seconds })).?;
    const count = try row.get(i32, 0);
    try row.deinit();
    return count;
}

/// Sessions expire after 30 days; other tokens last until revoked.
pub fn createToken(app: *App, conn: *pg.Conn, user_id: i64, kind: TokenKind, name: ?[]const u8) !Token {
    const secret = try newSecret(app.io);
    var row = (try conn.row(
        \\insert into tokens (user_id, kind, name, token_hash, expires_at)
        \\values ($1, $2, $3, $4, case when $2 = 'session' then now() + interval '30 days' end)
        \\returning id, extract(epoch from created_at)::bigint
    , .{ user_id, @tagName(kind), name, &tokenHash(secret) })).?;
    const token: Token = .{ .id = try row.get(i64, 0), .created_at = try row.get(i64, 1), .text = std.fmt.bytesToHex(secret, .lower) };
    try row.deinit();
    return token;
}

pub fn newSecret(io: std.Io) ![16]u8 {
    var secret: [16]u8 = undefined;
    try io.randomSecure(&secret);
    return secret;
}

/// The secret behind 32 hex characters, or null when `text` is something else.
pub fn parseSecret(text: []const u8) ?[16]u8 {
    var secret: [16]u8 = undefined;
    if (text.len != 32) return null;
    _ = std.fmt.hexToBytes(&secret, text) catch return null;
    return secret;
}

/// What the database stores instead of a secret.
pub fn tokenHash(secret: [16]u8) [32]u8 {
    var out: [32]u8 = undefined;
    std.crypto.hash.sha2.Sha256.hash(&secret, &out, .{});
    return out;
}

/// The identity behind a live token, or null when it is malformed, unknown or expired.
pub fn authenticate(conn: *pg.Conn, arena: Allocator, text: []const u8) !?Identity {
    const secret = parseSecret(text) orelse return null;
    const Row = struct { user_id: i64, token_id: i64, kind: []const u8, username: []const u8 };
    const row = try db.one(Row, conn, arena,
        \\select u.id, t.id, t.kind, u.username from tokens t join users u on u.id = t.user_id
        \\where t.token_hash = $1 and (t.expires_at is null or t.expires_at > now())
    , .{&tokenHash(secret)}) orelse return null;
    return .{
        .user_id = row.user_id,
        .token_id = row.token_id,
        .kind = std.meta.stringToEnum(TokenKind, row.kind) orelse return error.UnknownTokenKind,
        .username = row.username,
    };
}

/// The client address used for rate limits: the proxy's last `X-Forwarded-For` entry when trusted.
pub fn clientIp(arena: Allocator, trust_proxy: bool, address: std.Io.net.IpAddress, forwarded: ?[]const u8) ![]const u8 {
    if (trust_proxy) if (forwarded) |list| {
        const start = if (std.mem.findScalarLast(u8, list, ',')) |comma| comma + 1 else 0;
        const last = std.mem.trim(u8, list[start..], " ");
        if (last.len > 0) return last;
    };
    var without_port = address;
    switch (without_port) {
        inline else => |*ip| ip.port = 0,
    }
    return std.fmt.allocPrint(arena, "{f}", .{without_port});
}
