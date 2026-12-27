//! Accounts at other services: connecting them, and storing the plays of those that have any.
//!
//! A new service is a value of `Service`, its `About`, and a branch in `parseAccount`. One whose plays
//! can be read also needs a branch in `parsePlays`.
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

pub const About = struct {
    auth_url: []const u8,
    api_url: []const u8,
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
            .auth_url = "https://accounts.spotify.com",
            .api_url = "https://api.spotify.com",
            .authorize_path = "/authorize",
            .token_path = "/api/token",
            .scope = "user-read-recently-played",
            .account_path = "/v1/me",
            .plays_path = "/v1/me/player/recently-played?limit=50&after=",
        },
    };
}

/// Our app at a service.
pub const Client = struct { id: []const u8, secret: []const u8, auth_url: []const u8, api_url: []const u8 };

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

fn parsePlays(service: Service, arena: Allocator, body: []const u8) !Plays {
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
            for (page.items) |item| {
                const ended = imports.utcSeconds(item.played_at) orelse return error.BadResponse;
                last = @max(last orelse ended, ended);
                const track = item.track orelse continue;
                if (track.artists.len == 0) continue;
                const seconds: i32 = @intCast(@divFloor(scrobbles.validDuration(track.duration_ms) orelse 0, 1000));
                try items.append(arena, .{
                    .artist = track.artists[0].name,
                    .title = track.name,
                    .album = if (track.album) |album| album.name else null,
                    .album_artist = if (track.album) |album| if (album.artists.len > 0) album.artists[0].name else null else null,
                    .listened_at = ended - seconds,
                    .duration_ms = scrobbles.validDuration(track.duration_ms),
                    .client = "Spotify",
                    .rule = .client,
                    // Another scrobbler may have told us about it. Less than the track, which may be on repeat.
                    .slack_s = @divFloor(seconds, 2),
                });
            }
            return .{ .items = items.items, .ended = last };
        },
    }
}

fn send(app: *App, arena: Allocator, call: upstream.Call) upstream.Error!upstream.Response {
    return upstream.request(app.io, &app.http_client, arena, call, .{ .timeout = .fromSeconds(10), .max_body = 1024 * 1024 });
}

fn ask(app: *App, arena: Allocator, client: Client, path: []const u8, access: []const u8, refusal: *upstream.Refusal) upstream.Error![]const u8 {
    return (try send(app, arena, .{
        .url = try std.mem.concat(arena, u8, &.{ client.api_url, path }),
        .authorization = try std.mem.concat(arena, u8, &.{ "Bearer ", access }),
        .redirects = false,
        .refusal = refusal,
    })).body;
}

const Tokens = struct { access_token: []const u8, refresh_token: ?[]const u8 = null, expires_in: ?i32 = null };

fn askTokens(app: *App, arena: Allocator, service: Service, client: Client, fields: []const struct { []const u8, []const u8 }, refusal: *upstream.Refusal) !Tokens {
    var form: std.ArrayList(u8) = .empty;
    for (fields, 0..) |field, i| {
        if (i > 0) try form.append(arena, '&');
        try form.print(arena, "{s}=", .{field[0]});
        try upstream.encode(arena, &form, field[1]);
    }
    const pair = try std.fmt.allocPrint(arena, "{s}:{s}", .{ client.id, client.secret });
    const encoder = std.base64.standard.Encoder;
    const encoded = encoder.encode(try arena.alloc(u8, encoder.calcSize(pair.len)), pair);
    const answer = try send(app, arena, .{
        .method = .POST,
        .url = try std.mem.concat(arena, u8, &.{ client.auth_url, about(service).token_path }),
        .body = form.items,
        .content_type = "application/x-www-form-urlencoded",
        .authorization = try std.mem.concat(arena, u8, &.{ "Basic ", encoded }),
        .redirects = false,
        .refusal = refusal,
    });
    return parse(Tokens, arena, answer.body);
}

/// Our app at the service, or null while the service cannot be connected here.
pub fn clientOf(app: *const App, service: Service) ?Client {
    if (app.config.web_url == null) return null;
    return app.config.clients.get(service);
}

/// The page of the website the service sends users back to. It has to be registered there.
fn returnUrl(app: *const App, arena: Allocator, service: Service) ![]const u8 {
    return std.fmt.allocPrint(arena, "{s}/settings/connections/{t}", .{ app.config.web_url.?, service });
}

/// Whether the service asked for no more requests for now. In the database, so that a restart, the server
/// and the worker all know.
pub fn paused(app: *App, service: Service) !bool {
    return try app.pool.exec("select 1 from service_pauses where service = $1 and ends_at > now()", .{@tagName(service)}) == 1;
}

fn pause(app: *App, service: Service, refusal: upstream.Refusal) !void {
    const seconds = @max(refusal.retry_after orelse 0, 60);
    _ = try app.pool.exec("insert into service_pauses (service, ends_at) values ($1, now() + make_interval(secs => $2::int))" ++
        " on conflict (service) do update set ends_at = greatest(service_pauses.ends_at, excluded.ends_at)", .{ @tagName(service), seconds });
    log.warn("{t} limits requests, leaving it alone for {d} s", .{ service, seconds });
}

const request_seconds = 10 * 60;

/// Where to send the user's browser.
pub fn start(app: *App, arena: Allocator, user_id: i64, service: Service, client: Client) ![]const u8 {
    const secret = try auth.newSecret(app.io);
    const conn = try app.pool.acquire();
    defer app.pool.release(conn);
    _ = try conn.exec("delete from connection_requests where expires_at < now()", .{});
    _ = try conn.exec("insert into connection_requests (state_hash, user_id, service, expires_at) values ($1, $2, $3, now() + make_interval(secs => $4::int))", .{ &auth.tokenHash(secret), user_id, @tagName(service), @as(i32, request_seconds) });

    var url: std.ArrayList(u8) = .empty;
    try url.print(arena, "{s}{s}?response_type=code", .{ client.auth_url, about(service).authorize_path });
    // The dialog lets someone who is signed in there with another account switch.
    for ([_][2][]const u8{
        .{ "client_id", client.id },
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
pub fn finish(app: *App, arena: Allocator, user_id: i64, service: Service, client: Client, state: []const u8, code: []const u8) !Outcome {
    const secret = auth.parseSecret(state) orelse return .stale;
    if (try app.pool.exec("delete from connection_requests where state_hash = $1 and user_id = $2 and service = $3 and expires_at > now()", .{ &auth.tokenHash(secret), user_id, @tagName(service) }) != 1) return .stale;

    // It may have begun while the user was away.
    if (try paused(app, service)) return .unavailable;

    var refusal: upstream.Refusal = .{};
    const tokens = askTokens(app, arena, service, client, &.{
        .{ "grant_type", "authorization_code" },
        .{ "code", code },
        .{ "redirect_uri", try returnUrl(app, arena, service) },
    }, &refusal) catch |err| return failed(app, service, "code", err, refusal);
    const body = ask(app, arena, client, about(service).account_path, tokens.access_token, &refusal) catch |err| {
        // Spotify answers this to people its app may not serve.
        if (refusal.status == 403) {
            log.warn("{t} does not let someone connect: {s}", .{ service, refusal.body[0..@min(refusal.body.len, 200)] });
            return .not_allowed;
        }
        return failed(app, service, "account", err, refusal);
    };
    const account = parseAccount(service, arena, body) catch |err| return failed(app, service, "account", err, refusal);
    const reads = about(service).plays_path != null;
    // The same account again goes on where it stopped; another one starts now.
    _ = try app.pool.exec(
        \\insert into connections (user_id, service, account_id, account_name, account_url, scrobbles, access_token, refresh_token, access_expires_at, read_through)
        \\values ($1, $2, $3, $4, $5, $6, $7, $8, now() + make_interval(secs => $9::int), $10)
        \\on conflict (user_id, service) do update set account_id = excluded.account_id, account_name = excluded.account_name, account_url = excluded.account_url,
        \\  access_token = excluded.access_token, refresh_token = excluded.refresh_token, access_expires_at = excluded.access_expires_at, expired = false,
        \\  next_check_at = now(), read_through = case when connections.account_id = excluded.account_id then connections.read_through else excluded.read_through end
    , .{
        user_id,                                                                                     @tagName(service),
        account.id,                                                                                  account.name,
        if (account.url) |url| if (std.mem.startsWith(u8, url, "https://")) url else null else null, reads,
        if (reads) tokens.access_token else null,                                                    if (reads) tokens.refresh_token else null,
        tokens.expires_in,                                                                           std.Io.Clock.real.now(app.io).toMilliseconds(),
    });
    return .connected;
}

fn failed(app: *App, service: Service, what: []const u8, err: anyerror, refusal: upstream.Refusal) !Outcome {
    switch (err) {
        error.OutOfMemory, error.Canceled => return err,
        error.Busy => try pause(app, service, refusal),
        else => {},
    }
    log.warn("{t} {s}: {t} {d}", .{ service, what, err, refusal.status });
    return .unavailable;
}

// The worker's part.

/// A service that is being listened to is asked often, others rarely: requests of all users count
/// together. 50 plays of 30 seconds, the most one answer has, take longer than either.
const busy_seconds = 3 * 60;
const quiet_seconds = 15 * 60;
const busy_for_ms = 30 * std.time.ms_per_min;

const Due = struct { id: i64, user_id: i64, access_token: []const u8, refresh_token: ?[]const u8, fresh: bool, read_through: i64 };

/// Reads the plays of the user who has waited longest. False when nobody is due.
pub fn readNext(app: *App, arena: Allocator) !bool {
    var worked = false;
    for (std.enums.values(Service)) |service| {
        if (about(service).plays_path == null) continue;
        const client = clientOf(app, service) orelse continue;
        if (try paused(app, service)) continue;
        const due = due: {
            const conn = try app.pool.acquire();
            defer app.pool.release(conn);
            // Moved on first, so that one that keeps failing does not hold up the others.
            break :due try db.one(Due, conn, arena,
                \\update connections set next_check_at = now() + interval '5 minutes' where id = (select id from connections
                \\  where service = $1 and scrobbles and not expired and next_check_at <= now() order by next_check_at limit 1)
                \\returning id, user_id, access_token, refresh_token, coalesce(access_expires_at > now() + interval '1 minute', true), read_through
            , .{@tagName(service)}) orelse continue;
        };
        worked = true;
        var refusal: upstream.Refusal = .{};
        read(app, arena, service, client, due, &refusal) catch |err| switch (err) {
            error.OutOfMemory, error.Canceled => return err,
            error.Busy => try pause(app, service, refusal),
            else => log.warn("{t} plays of connection {d}: {t} {d}", .{ service, due.id, err, refusal.status }),
        };
    }
    return worked;
}

fn read(app: *App, arena: Allocator, service: Service, client: Client, due: Due, refusal: *upstream.Refusal) !void {
    const path = try std.fmt.allocPrint(arena, "{s}{d}", .{ about(service).plays_path.?, due.read_through });
    var access = due.access_token;
    if (!due.fresh) access = try refresh(app, arena, service, client, due, refusal) orelse return;
    const body = ask(app, arena, client, path, access, refusal) catch |err| again: {
        if (refusal.status != 401) return err;
        if (!due.fresh) return expire(app, service, due.id, access);
        refusal.* = .{};
        access = try refresh(app, arena, service, client, due, refusal) orelse return;
        break :again ask(app, arena, client, path, access, refusal) catch |second| {
            if (refusal.status == 401) return expire(app, service, due.id, access);
            return second;
        };
    };
    const plays = try parsePlays(service, arena, body);
    if (plays.items.len > 0) _ = try scrobbles.submit(app, arena, due.user_id, .connection, plays.items);
    // No two plays end within a second.
    const through = @max(due.read_through, if (plays.ended) |ended| (ended + 1) * 1000 else 0);
    const busy = std.Io.Clock.real.now(app.io).toMilliseconds() - through < busy_for_ms;
    _ = try app.pool.exec("update connections set read_through = greatest(read_through, $2), checked_at = now(), next_check_at = now() + make_interval(secs => $3::int) where id = $1", .{ due.id, through, @as(i32, if (busy) busy_seconds else quiet_seconds) });
}

/// A new access token, or null when the user has to connect again, or has changed the connection meanwhile.
fn refresh(app: *App, arena: Allocator, service: Service, client: Client, due: Due, refusal: *upstream.Refusal) !?[]const u8 {
    const old = due.refresh_token orelse {
        try expire(app, service, due.id, due.access_token);
        return null;
    };
    const tokens = askTokens(app, arena, service, client, &.{ .{ "grant_type", "refresh_token" }, .{ "refresh_token", old } }, refusal) catch |err| {
        // Anything else can be our mistake or theirs, and the token may still be good.
        if (std.mem.find(u8, refusal.body, "invalid_grant") == null) return err;
        try expire(app, service, due.id, due.access_token);
        return null;
    };
    const kept = try app.pool.exec(
        \\update connections set access_token = $3, refresh_token = $4, access_expires_at = now() + make_interval(secs => $5::int)
        \\where id = $1 and access_token = $2
    , .{ due.id, due.access_token, tokens.access_token, tokens.refresh_token orelse old, tokens.expires_in });
    return if (kept == 1) tokens.access_token else null;
}

fn expire(app: *App, service: Service, id: i64, access: []const u8) !void {
    const expired = try app.pool.exec("update connections set expired = true, access_token = null, refresh_token = null where id = $1 and access_token = $2", .{ id, access });
    if (expired == 1) log.info("connection {d} to {t} has to be made again", .{ id, service });
}
