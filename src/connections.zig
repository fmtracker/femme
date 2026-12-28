//! Accounts at other services: connecting them, and storing the plays of those that have any.
//!
//! A new service is a value of `Service`, its `About`, and a branch in `parseAccount`. One whose plays
//! can be read also needs a branch in `parsePlays`.
//!
//! Users make their own app at the service and give us its public id. OAuth with PKCE needs no secret.
const std = @import("std");
const pg = @import("pg");
const App = @import("app.zig").App;
const auth = @import("auth.zig");
const db = @import("db/db.zig");
const imports = @import("imports.zig");
const scrobbles = @import("scrobbles.zig");
const upstream = @import("upstream.zig");

const log = std.log.scoped(.connections);
const Allocator = std.mem.Allocator;

pub const Service = enum { spotify };

pub const Addresses = struct { auth_url: []const u8, api_url: []const u8 };

pub const addresses: std.EnumArray(Service, Addresses) = .init(.{
    .spotify = .{ .auth_url = "https://accounts.spotify.com", .api_url = "https://api.spotify.com" },
});

pub const About = struct {
    authorize_path: []const u8,
    token_path: []const u8,
    scope: []const u8,
    account_path: []const u8,
    /// Where plays are read, followed by the time in milliseconds to start after. Null for a service that
    /// is only shown.
    plays_path: ?[]const u8,
};

pub fn about(service: Service) About {
    return switch (service) {
        .spotify => .{
            .authorize_path = "/authorize",
            .token_path = "/api/token",
            .scope = "user-read-recently-played",
            .account_path = "/v1/me",
            .plays_path = "/v1/me/player/recently-played?limit=50&after=",
        },
    };
}

/// Whether this can be the id of an app, which ends up in addresses.
pub fn validClientId(service: Service, id: []const u8) bool {
    switch (service) {
        .spotify => {
            if (id.len != 32) return false;
            for (id) |c| if (!std.ascii.isHex(c)) return false;
            return true;
        },
    }
}

const Aead = std.crypto.aead.chacha_poly.XChaCha20Poly1305;
pub const Key = [Aead.key_length]u8;

const Stored = struct { access: []const u8, refresh: ?[]const u8 };

/// Bound to the user, so that a row cannot be given the tokens of another.
fn seal(app: *App, arena: Allocator, user_id: i64, tokens: Stored) ![]const u8 {
    const key = app.config.connections_key orelse return error.NoConnectionsKey;
    const text = try std.json.Stringify.valueAlloc(arena, tokens, .{});
    const sealed = try arena.alloc(u8, Aead.nonce_length + Aead.tag_length + text.len);
    const nonce = sealed[0..Aead.nonce_length];
    try app.io.randomSecure(nonce);
    Aead.encrypt(sealed[Aead.nonce_length + Aead.tag_length ..], sealed[Aead.nonce_length..][0..Aead.tag_length], text, std.mem.asBytes(&std.mem.nativeToLittle(i64, user_id)), nonce.*, key);
    return sealed;
}

fn unseal(app: *App, arena: Allocator, user_id: i64, sealed: []const u8) !Stored {
    const key = app.config.connections_key orelse return error.NoConnectionsKey;
    const start_of_text = Aead.nonce_length + Aead.tag_length;
    if (sealed.len < start_of_text) return error.AuthenticationFailed;
    const text = try arena.alloc(u8, sealed.len - start_of_text);
    try Aead.decrypt(text, sealed[start_of_text..], sealed[Aead.nonce_length..][0..Aead.tag_length].*, std.mem.asBytes(&std.mem.nativeToLittle(i64, user_id)), sealed[0..Aead.nonce_length].*, key);
    return parse(Stored, arena, text);
}

const Account = struct { id: []const u8, name: []const u8, url: ?[]const u8 };

fn parse(comptime T: type, arena: Allocator, body: []const u8) !T {
    return std.json.parseFromSliceLeaky(T, arena, body, .{ .ignore_unknown_fields = true }) catch |err| switch (err) {
        error.OutOfMemory => error.OutOfMemory,
        else => error.BadResponse,
    };
}

fn parseAccount(service: Service, arena: Allocator, body: []const u8) !Account {
    switch (service) {
        .spotify => {
            const Me = struct { id: []const u8, display_name: ?[]const u8 = null, external_urls: struct { spotify: ?[]const u8 = null } = .{} };
            const me = try parse(Me, arena, body);
            return .{ .id = me.id, .name = me.display_name orelse me.id, .url = me.external_urls.spotify };
        },
    }
}

/// The plays of one answer, and when the last of them ended in Unix seconds.
const Plays = struct { items: []const scrobbles.Submission, ended: ?i64 };

/// No service counts a play shorter than this, so nothing that begins closer to its end is the same play.
const least_seconds = 30;
/// How far the clocks of a service and of another scrobbler may be apart.
const clock_seconds = 10;

/// `before` is when the last play that was read ended.
fn parsePlays(service: Service, arena: Allocator, body: []const u8, before: ?i64) !Plays {
    switch (service) {
        .spotify => {
            const Named = struct { name: []const u8 };
            const Track = struct {
                name: []const u8,
                duration_ms: i64,
                artists: []const Named = &.{},
                album: ?struct { name: []const u8, artists: []const Named = &.{} } = null,
            };
            const Page = struct { items: []const struct { played_at: []const u8, track: ?Track = null } };
            const page = try parse(Page, arena, body);
            var items: std.ArrayList(scrobbles.Submission) = .empty;
            var last: ?i64 = null;
            const ends = try arena.alloc(i64, page.items.len);
            for (page.items, ends) |item, *ended| {
                ended.* = imports.utcSeconds(item.played_at) orelse return error.BadResponse;
                last = @max(last orelse ended.*, ended.*);
            }
            for (page.items, ends) |item, ended| {
                const track = item.track orelse continue;
                if (track.artists.len == 0) continue;
                const seconds: i32 = @intCast(@divFloor(scrobbles.validDuration(track.duration_ms) orelse 0, 1000));
                var previous: ?i64 = if (before) |end| if (end < ended) end else null else null;
                for (ends) |end| if (end < ended) {
                    previous = @max(previous orelse end, end);
                };
                // Only the end is known. A track that was skipped began later than its length says, but
                // not before the one before it ended.
                const began = @max(ended - seconds, previous orelse ended - seconds);
                const lasted: i32 = @intCast(ended - began); // at most `seconds`
                const room: i32 = if (previous) |end| @intCast(@min(began - end, seconds) + clock_seconds) else seconds;
                try items.append(arena, .{
                    .artist = track.artists[0].name,
                    .title = track.name,
                    .album = if (track.album) |album| album.name else null,
                    .album_artist = if (track.album) |album| if (album.artists.len > 0) album.artists[0].name else null else null,
                    .listened_at = began,
                    .duration_ms = scrobbles.validDuration(track.duration_ms),
                    .played_ms = if (lasted < seconds) lasted * 1000 else null,
                    .client = "Spotify",
                    .rule = .client,
                    // Another scrobbler may have told us about it. Less than the track, which may be on
                    // repeat, and more after than before, as it may have been skipped.
                    .slack_s = @min(@divFloor(seconds, 2), room),
                    .slack_after_s = lasted - @min(least_seconds, @divFloor(lasted, 2)),
                });
            }
            return .{ .items = items.items, .ended = last };
        },
    }
}

fn send(app: *App, arena: Allocator, call: upstream.Call) upstream.Error!upstream.Response {
    return upstream.request(app.io, &app.http_client, arena, call, .{ .timeout = .fromSeconds(10), .max_body = 1024 * 1024 });
}

fn ask(app: *App, arena: Allocator, service: Service, path: []const u8, access: []const u8, refusal: *upstream.Refusal) upstream.Error![]const u8 {
    return (try send(app, arena, .{
        .url = try std.mem.concat(arena, u8, &.{ app.config.services.get(service).api_url, path }),
        .authorization = try std.mem.concat(arena, u8, &.{ "Bearer ", access }),
        .redirects = false,
        .refusal = refusal,
    })).body;
}

const Tokens = struct { access_token: []const u8, refresh_token: ?[]const u8 = null, expires_in: ?i32 = null };

fn askTokens(app: *App, arena: Allocator, service: Service, fields: []const struct { []const u8, []const u8 }, refusal: *upstream.Refusal) !Tokens {
    var form: std.ArrayList(u8) = .empty;
    for (fields, 0..) |field, i| {
        if (i > 0) try form.append(arena, '&');
        try form.print(arena, "{s}=", .{field[0]});
        try upstream.encode(arena, &form, field[1]);
    }
    const answer = try send(app, arena, .{
        .method = .POST,
        .url = try std.mem.concat(arena, u8, &.{ app.config.services.get(service).auth_url, about(service).token_path }),
        .body = form.items,
        .content_type = "application/x-www-form-urlencoded",
        .redirects = false,
        .refusal = refusal,
    });
    return parse(Tokens, arena, answer.body);
}

/// Whether accounts can be connected here.
pub fn available(app: *const App) bool {
    return app.config.web_url != null and app.config.connections_key != null;
}

/// The page of the website the service sends users back to. They have to enter it in their app there.
pub fn returnUrl(app: *const App, arena: Allocator, service: Service) ![]const u8 {
    return std.fmt.allocPrint(arena, "{s}/settings/connections/{t}", .{ app.config.web_url.?, service });
}

/// Whether the service wants no more requests from this app for now. In the database, so that a restart,
/// the server and the worker all know.
pub fn paused(app: *App, service: Service, client_id: []const u8) !bool {
    return try app.pool.exec("select 1 from service_pauses where service = $1 and client_id = $2 and ends_at > now()", .{ @tagName(service), client_id }) == 1;
}

fn pause(app: *App, service: Service, client_id: []const u8, refusal: upstream.Refusal) !void {
    const seconds = @max(refusal.retry_after orelse 0, 60);
    _ = try app.pool.exec("delete from service_pauses where ends_at < now()", .{});
    _ = try app.pool.exec("insert into service_pauses (service, client_id, ends_at) values ($1, $2, now() + make_interval(secs => $3::int))" ++
        " on conflict (service, client_id) do update set ends_at = greatest(service_pauses.ends_at, excluded.ends_at)", .{ @tagName(service), client_id, seconds });
    log.warn("{t} limits requests of an app, leaving it alone for {d} s", .{ service, seconds });
}

const request_seconds = 10 * 60;

/// Where to send the user's browser.
pub fn start(app: *App, arena: Allocator, user_id: i64, service: Service, client_id: []const u8) ![]const u8 {
    const secret = try auth.newSecret(app.io);
    var random: [32]u8 = undefined;
    try app.io.randomSecure(&random);
    const verifier = std.fmt.bytesToHex(random, .lower);
    var digest: [32]u8 = undefined;
    std.crypto.hash.sha2.Sha256.hash(&verifier, &digest, .{});
    var challenge: [43]u8 = undefined;
    _ = std.base64.url_safe_no_pad.Encoder.encode(&challenge, &digest);
    const conn = try app.pool.acquire();
    defer app.pool.release(conn);
    _ = try conn.exec("delete from connection_requests where expires_at < now()", .{});
    _ = try conn.exec("insert into connection_requests (state_hash, user_id, service, client_id, verifier, expires_at) values ($1, $2, $3, $4, $5, now() + make_interval(secs => $6::int))", .{ &auth.tokenHash(secret), user_id, @tagName(service), client_id, @as([]const u8, &verifier), @as(i32, request_seconds) });

    var url: std.ArrayList(u8) = .empty;
    try url.print(arena, "{s}{s}?response_type=code", .{ app.config.services.get(service).auth_url, about(service).authorize_path });
    // The dialog lets someone who is signed in there with another account switch.
    for ([_][2][]const u8{
        .{ "client_id", client_id },
        .{ "code_challenge_method", "S256" },
        .{ "code_challenge", &challenge },
        .{ "scope", about(service).scope },
        .{ "redirect_uri", try returnUrl(app, arena, service) },
        .{ "state", &std.fmt.bytesToHex(secret, .lower) },
        .{ "show_dialog", "true" },
    }) |param| {
        try url.print(arena, "&{s}=", .{param[0]});
        try upstream.encode(arena, &url, param[1]);
    }
    return url.items;
}

pub const Outcome = enum { connected, stale, not_allowed, unavailable };

/// The user is back from the service with a code. `state` proves that this same user left from here.
pub fn finish(app: *App, arena: Allocator, user_id: i64, service: Service, state: []const u8, code: []const u8) !Outcome {
    const secret = auth.parseSecret(state) orelse return .stale;
    const Request = struct { client_id: []const u8, verifier: []const u8 };
    const request = request: {
        const conn = try app.pool.acquire();
        defer app.pool.release(conn);
        break :request try db.one(Request, conn, arena,
            \\delete from connection_requests where state_hash = $1 and user_id = $2 and service = $3 and expires_at > now()
            \\returning client_id, verifier
        , .{ &auth.tokenHash(secret), user_id, @tagName(service) }) orelse return .stale;
    };

    // It may have begun while the user was away.
    if (try paused(app, service, request.client_id)) return .unavailable;

    var refusal: upstream.Refusal = .{};
    const tokens = askTokens(app, arena, service, &.{
        .{ "grant_type", "authorization_code" },
        .{ "client_id", request.client_id },
        .{ "code_verifier", request.verifier },
        .{ "code", code },
        .{ "redirect_uri", try returnUrl(app, arena, service) },
    }, &refusal) catch |err| return failed(app, service, request.client_id, "code", err, refusal);
    const body = ask(app, arena, service, about(service).account_path, tokens.access_token, &refusal) catch |err| {
        // Spotify answers this to people the app may not serve, and when its owner has no Premium.
        if (refusal.status == 403) {
            log.warn("{t} does not let someone connect: {s}", .{ service, refusal.body[0..@min(refusal.body.len, 200)] });
            return .not_allowed;
        }
        return failed(app, service, request.client_id, "account", err, refusal);
    };
    const account = parseAccount(service, arena, body) catch |err| return failed(app, service, request.client_id, "account", err, refusal);
    const reads = about(service).plays_path != null;
    // The same account again goes on where it stopped; another one starts now.
    _ = try app.pool.exec(
        \\insert into connections (user_id, service, account_id, account_name, account_url, client_id, scrobbles, tokens, access_expires_at, read_through)
        \\values ($1, $2, $3, $4, $5, $6, $7, $8, now() + make_interval(secs => $9::int), $10)
        \\on conflict (user_id, service) do update set account_id = excluded.account_id, account_name = excluded.account_name, account_url = excluded.account_url,
        \\  shown = connections.shown and connections.account_id = excluded.account_id,
        \\  client_id = excluded.client_id, tokens = excluded.tokens, access_expires_at = excluded.access_expires_at, expired = false,
        \\  next_check_at = now(), read_through = case when connections.account_id = excluded.account_id then connections.read_through else excluded.read_through end
    , .{
        user_id,
        @tagName(service),
        account.id,
        account.name,
        if (account.url) |url| if (std.mem.startsWith(u8, url, "https://")) url else null else null,
        request.client_id,
        reads,
        if (reads) try seal(app, arena, user_id, .{ .access = tokens.access_token, .refresh = tokens.refresh_token }) else null,
        tokens.expires_in,
        std.Io.Clock.real.now(app.io).toMilliseconds(),
    });
    return .connected;
}

fn failed(app: *App, service: Service, client_id: []const u8, what: []const u8, err: anyerror, refusal: upstream.Refusal) !Outcome {
    switch (err) {
        error.OutOfMemory, error.Canceled => return err,
        error.Busy => try pause(app, service, client_id, refusal),
        else => {},
    }
    log.warn("{t} {s}: {t} {d}", .{ service, what, err, refusal.status });
    return .unavailable;
}

// The worker's part.

const busy_for_ms = 30 * std.time.ms_per_min;

const Due = struct { id: i64, user_id: i64, client_id: []const u8, tokens: []const u8, fresh: bool, read_through: i64, last_ended: ?i64 };

/// Reads the plays of the user who has waited longest. False when nobody is due.
pub fn readNext(app: *App, arena: Allocator) !bool {
    if (app.config.connections_key == null) return false;
    var worked = false;
    for (std.enums.values(Service)) |service| {
        if (about(service).plays_path == null) continue;
        const due = due: {
            const conn = try app.pool.acquire();
            defer app.pool.release(conn);
            // Moved on first, so that one that keeps failing does not hold up the others, and so that nobody
            // else renews the same tokens: the service may accept each refresh token only once.
            break :due try db.one(Due, conn, arena,
                \\update connections set next_check_at = now() + interval '5 minutes' where id = (select id from connections c
                \\  where service = $1 and scrobbles and not expired and next_check_at <= now()
                \\    and not exists (select 1 from users u where u.id = c.user_id and u.suspended_at is not null)
                \\    and not exists (select 1 from service_pauses p where p.service = c.service and p.client_id = c.client_id and p.ends_at > now())
                \\  order by next_check_at limit 1 for update skip locked)
                \\returning id, user_id, client_id, tokens, coalesce(access_expires_at > now() + interval '1 minute', true), read_through, last_ended
            , .{@tagName(service)}) orelse continue;
        };
        worked = true;
        var refusal: upstream.Refusal = .{};
        read(app, arena, service, due, &refusal) catch |err| switch (err) {
            error.OutOfMemory, error.Canceled => return err,
            error.Busy => try pause(app, service, due.client_id, refusal),
            // Another key than the one they were stored with. They stay, in case it comes back.
            error.AuthenticationFailed => log.warn("FEMME_CONNECTIONS_KEY does not open connection {d}", .{due.id}),
            else => log.warn("{t} plays of connection {d}: {t} {d}", .{ service, due.id, err, refusal.status }),
        };
    }
    return worked;
}

fn read(app: *App, arena: Allocator, service: Service, due: Due, refusal: *upstream.Refusal) !void {
    const path = try std.fmt.allocPrint(arena, "{s}{d}", .{ about(service).plays_path.?, due.read_through });
    var held: Held = .{ .tokens = try unseal(app, arena, due.user_id, due.tokens), .sealed = due.tokens };
    if (!due.fresh) held = try refresh(app, arena, service, due, held, refusal) orelse return;
    const body = ask(app, arena, service, path, held.tokens.access, refusal) catch |err| again: {
        if (refusal.status == 403) return expire(app, service, due.id, held);
        if (refusal.status != 401) return err;
        if (!due.fresh) return expire(app, service, due.id, held);
        refusal.* = .{};
        held = try refresh(app, arena, service, due, held, refusal) orelse return;
        break :again ask(app, arena, service, path, held.tokens.access, refusal) catch |second| {
            if (refusal.status == 401 or refusal.status == 403) return expire(app, service, due.id, held);
            return second;
        };
    };
    const plays = try parsePlays(service, arena, body, due.last_ended);
    if (plays.items.len > 0) _ = try scrobbles.submit(app, arena, due.user_id, .connection, plays.items);
    // No two plays end within a second.
    const through = @max(due.read_through, if (plays.ended) |ended| (ended + 1) * 1000 else 0);
    const busy = std.Io.Clock.real.now(app.io).toMilliseconds() - through < busy_for_ms;
    const values = app.values();
    const wait = if (busy) values.connection_busy_seconds else values.connection_quiet_seconds;
    _ = try app.pool.exec("update connections set read_through = greatest(read_through, $2), last_ended = greatest(last_ended, $4), checked_at = now(), next_check_at = now() + make_interval(secs => $3::int) where id = $1", .{ due.id, through, @as(i32, @intCast(wait)), plays.ended });
}

/// Tokens, and what the row has when it still holds them.
const Held = struct { tokens: Stored, sealed: []const u8 };

/// New tokens, stored before they are used, or null when the user has to connect again, or has changed the connection meanwhile.
fn refresh(app: *App, arena: Allocator, service: Service, due: Due, held: Held, refusal: *upstream.Refusal) !?Held {
    const old = held.tokens.refresh orelse {
        try expire(app, service, due.id, held);
        return null;
    };
    const tokens = askTokens(app, arena, service, &.{ .{ "grant_type", "refresh_token" }, .{ "refresh_token", old }, .{ "client_id", due.client_id } }, refusal) catch |err| {
        // The user took the permission back or deleted the app. After anything else the token may still be good.
        if (std.mem.find(u8, refusal.body, "invalid_grant") == null and std.mem.find(u8, refusal.body, "invalid_client") == null) return err;
        try expire(app, service, due.id, held);
        return null;
    };
    const new: Stored = .{ .access = tokens.access_token, .refresh = tokens.refresh_token orelse old };
    const sealed = try seal(app, arena, due.user_id, new);
    const kept = try app.pool.exec(
        \\update connections set tokens = $3, access_expires_at = now() + make_interval(secs => $4::int)
        \\where id = $1 and tokens = $2
    , .{ due.id, held.sealed, sealed, tokens.expires_in });
    return if (kept == 1) .{ .tokens = new, .sealed = sealed } else null;
}

/// The service no longer lets us in. Not when the user has just connected again.
fn expire(app: *App, service: Service, id: i64, held: Held) !void {
    const expired = try app.pool.exec("update connections set expired = true, tokens = null where id = $1 and tokens = $2", .{ id, held.sealed });
    if (expired == 1) log.info("connection {d} to {t} has to be made again", .{ id, service });
}
