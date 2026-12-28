//! Passwords, tokens and rate limits.
const std = @import("std");
const pg = @import("pg");
const App = @import("app.zig").App;
const db = @import("db/db.zig");
const profiles = @import("profiles.zig");

const Allocator = std.mem.Allocator;
const argon2 = std.crypto.pwhash.argon2;

pub const TokenKind = enum { session, api, lastfm, app };

/// What a user let a third-party app do.
pub const Scopes = struct {
    scrobble: bool = false,
    read_private: bool = false,

    /// The space-separated OAuth form, or null when a name is unknown.
    pub fn parse(string: []const u8) ?Scopes {
        var scopes: Scopes = .{};
        var names = std.mem.tokenizeScalar(u8, string, ' ');
        while (names.next()) |name| {
            if (std.mem.eql(u8, name, "scrobble")) {
                scopes.scrobble = true;
            } else if (std.mem.eql(u8, name, "read:private")) {
                scopes.read_private = true;
            } else return null;
        }
        return scopes;
    }

    pub fn text(scopes: Scopes) []const u8 {
        if (scopes.scrobble and scopes.read_private) return "scrobble read:private";
        if (scopes.scrobble) return "scrobble";
        return if (scopes.read_private) "read:private" else "";
    }
};

/// What a route asks of its caller.
pub const Access = enum {
    /// Submitting plays, now playing, loves and covers.
    scrobble,
    /// Public data computed for the caller, such as similarity.
    read,
    /// The caller's own private data.
    private,
    /// Knowing who the caller is.
    identity,
    /// Account management, which only a signed-in session does.
    session,
};

/// The owner of the token a request carries.
pub const Identity = struct {
    user_id: i64,
    token_id: i64,
    kind: TokenKind,
    username: []const u8,
    /// Only meaningful for app tokens.
    scopes: Scopes = .{},

    /// The one rule every protocol uses for what a token may do.
    pub fn allows(identity: Identity, access: Access) bool {
        return switch (identity.kind) {
            .session => true,
            // Player tokens scrobble and read.
            .api, .lastfm => access == .scrobble or access == .read or access == .identity,
            .app => switch (access) {
                .scrobble => identity.scopes.scrobble,
                .read, .private => identity.scopes.read_private,
                .identity => true,
                .session => false,
            },
        };
    }
};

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

pub const Account = struct { id: i64, username: []const u8, is_private: bool, created_at: i64, display_name: ?[]const u8, avatar: ?[]const u8, banner: ?[]const u8, accent: ?[]const u8, banner_color: ?[]const u8, country: ?[]const u8, role: ?[]const u8, widget_hidden: bool, widget_color: []const u8, widget_visualizer: []const u8, widget_background: []const u8, widget_cover: bool, widget_client: bool };

pub const account_columns = "id, username, is_private, extract(epoch from created_at)::bigint, display_name, " ++
    profiles.address(.avatar, "users.id") ++ ", " ++ profiles.address(.banner, "users.id") ++ ", accent, " ++ profiles.banner_color ++
    ", country, role, widget_hidden, " ++ profiles.widget_columns;

pub const LoginError = error{ BadCredentials, RateLimited };

/// A verified password: the account and the hash it was checked against. `suspended` is why the
/// account may not be used, empty without a reason.
pub const Login = struct { id: i64, username: []const u8, is_private: bool, created_at: i64, display_name: ?[]const u8, avatar: ?[]const u8, banner: ?[]const u8, accent: ?[]const u8, banner_color: ?[]const u8, country: ?[]const u8, role: ?[]const u8, widget_hidden: bool, widget_color: []const u8, widget_visualizer: []const u8, widget_background: []const u8, widget_cover: bool, widget_client: bool, password_hash: []const u8, suspended: ?[]const u8 };

/// Checks a username and password, counting failures per client address and per name and address.
pub fn login(app: *App, arena: Allocator, username: []const u8, password: []const u8, ip: []const u8) !Login {
    const valid = validUsername(username) and validPassword(password);
    // Invalid names share one bucket per address, so they cannot grow the table without bound.
    const key = if (valid) try usernameKey(arena, username) else "";
    const address = try std.fmt.allocPrint(arena, "loginip:{s}", .{ip});
    const bucket = try std.fmt.allocPrint(arena, "login:{s}:{s}", .{ key, ip });

    const found = blk: {
        const conn = try app.pool.acquire();
        defer app.pool.release(conn);
        // Counted before the check so concurrent guesses cannot slip past the limit. The address
        // comes first: once it is refused it creates no more name buckets.
        if (try hit(conn, address, 15 * 60) > app.values().login_failures) return error.RateLimited;
        if (try hit(conn, bucket, 15 * 60) > 10) return error.RateLimited;
        if (!valid) break :blk null;
        break :blk try db.one(Login, conn, arena, "select " ++ account_columns ++ ", password_hash, case when suspended_at is not null then coalesce(suspended_reason, '') end from users where username_key = $1", .{key});
    };
    // No connection is held while waiting for a hash slot.
    const matches = try passwordMatches(app, if (found) |row| row.password_hash else dummy_hash, password);
    const account = found orelse return error.BadCredentials;
    if (!matches) return error.BadCredentials;

    _ = try app.pool.exec("update rate_limits set count = count - 1 where bucket = $1 or bucket = $2", .{ address, bucket });
    return account;
}

/// Adds one to the bucket, starting over once its window has passed, and returns the count.
pub fn hit(conn: *pg.Conn, bucket: []const u8, window_seconds: i32) !i32 {
    return (try hitWindow(conn, bucket, window_seconds)).count;
}

/// The same, with the whole seconds until the bucket starts over.
pub fn hitWindow(conn: *pg.Conn, bucket: []const u8, window_seconds: i32) !struct { count: i32, reset_in: i32 } {
    var row = (try conn.row(
        \\insert into rate_limits as r (bucket, window_start, count) values ($1, now(), 1)
        \\on conflict (bucket) do update set
        \\  window_start = case when r.window_start < now() - make_interval(secs => $2::int) then now() else r.window_start end,
        \\  count = case when r.window_start < now() - make_interval(secs => $2::int) then 1 else r.count + 1 end
        // A request that waited for the row can be older than the window it lands in.
        \\returning count, least($2::int, greatest(1, ceil($2::int - extract(epoch from now() - window_start))))::int
    , .{ bucket, window_seconds })).?;
    const count = try row.get(i32, 0);
    const reset_in = try row.get(i32, 1);
    try row.deinit();
    // A new bucket is when the table grows, so that is when old ones go.
    if (count == 1) _ = try conn.exec("delete from rate_limits where window_start < now() - interval '1 day'", .{});
    return .{ .count = count, .reset_in = reset_in };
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

/// Whether the caller's token still works. Until the transaction ends no password change can get in
/// between, so one either sees what is stored next or has ended the token here. First in its transaction.
pub fn holdToken(conn: *pg.Conn, caller: Identity) !bool {
    _ = try conn.exec("select 1 from users where id = $1 for share", .{caller.user_id});
    // On its own, to see what a change that held the row has committed.
    return try conn.exec("select 1 from tokens where id = $1", .{caller.token_id}) == 1;
}

/// A token for a login, unless the password changed since it was verified or the account is suspended.
pub fn createLoginToken(app: *App, conn: *pg.Conn, account: Login, kind: TokenKind) !?Token {
    const secret = try newSecret(app.io);
    // The share lock makes a concurrent password change either see this token or be seen here.
    var row = try conn.row(
        \\insert into tokens (user_id, kind, token_hash, expires_at)
        \\select u.id, $2::text, $3, case when $2::text = 'session' then now() + interval '30 days' end
        \\from (select id from users where id = $1 and password_hash = $4 and suspended_at is null for share) u
        \\returning id, extract(epoch from created_at)::bigint
    , .{ account.id, @tagName(kind), &tokenHash(secret), account.password_hash }) orelse return null;
    const token: Token = .{ .id = try row.get(i64, 0), .created_at = try row.get(i64, 1), .text = std.fmt.bytesToHex(secret, .lower) };
    try row.deinit();
    return token;
}

/// A token a user granted to an app; it lasts until revoked.
pub fn createAppToken(app: *App, conn: *pg.Conn, user_id: i64, app_id: i64, scope: []const u8) ![32]u8 {
    const secret = try newSecret(app.io);
    _ = try conn.exec("insert into tokens (user_id, kind, token_hash, app_id, scope) values ($1, 'app', $2, $3, $4)", .{ user_id, &tokenHash(secret), app_id, scope });
    return std.fmt.bytesToHex(secret, .lower);
}

/// The identity behind a live token, or null when it is malformed, unknown, expired or of a suspended account.
pub fn authenticate(conn: *pg.Conn, arena: Allocator, text: []const u8) !?Identity {
    const secret = parseSecret(text) orelse return null;
    const Row = struct { user_id: i64, token_id: i64, kind: []const u8, username: []const u8, scope: ?[]const u8 };
    const row = try db.one(Row, conn, arena,
        \\select u.id, t.id, t.kind, u.username, t.scope from tokens t join users u on u.id = t.user_id
        \\where t.token_hash = $1 and (t.expires_at is null or t.expires_at > now()) and u.suspended_at is null
    , .{&tokenHash(secret)}) orelse return null;
    return .{
        .user_id = row.user_id,
        .token_id = row.token_id,
        .kind = std.meta.stringToEnum(TokenKind, row.kind) orelse return error.UnknownTokenKind,
        .username = row.username,
        .scopes = Scopes.parse(row.scope orelse "") orelse return error.UnknownScope,
    };
}

/// The client address used for rate limits: the proxy's last `X-Forwarded-For` entry when given.
/// IPv6 addresses count by their /64, which one client commonly holds whole.
pub fn clientIp(arena: Allocator, trust_proxy: bool, address: std.Io.net.IpAddress, forwarded: ?[]const u8) ![]const u8 {
    var client = address;
    if (trust_proxy) if (forwarded) |list| {
        const start = if (std.mem.findScalarLast(u8, list, ',')) |comma| comma + 1 else 0;
        const last = std.mem.trim(u8, list[start..], " ");
        if (last.len > 0) client = std.Io.net.IpAddress.parse(last, 0) catch return last;
    };
    // A socket that listens on [::] sees IPv4 clients as ::ffff:a.b.c.d, which all share one /64.
    if (client == .ip6 and std.mem.startsWith(u8, &client.ip6.bytes, &(@as([10]u8, @splat(0)) ++ [_]u8{ 0xff, 0xff }))) {
        const bytes = client.ip6.bytes[12..16].*;
        client = .{ .ip4 = .{ .bytes = bytes, .port = 0 } };
    }
    switch (client) {
        .ip4 => |*ip| ip.port = 0,
        .ip6 => |*ip| {
            ip.port = 0;
            @memset(ip.bytes[8..], 0);
        },
    }
    return std.fmt.allocPrint(arena, "{f}", .{client});
}
