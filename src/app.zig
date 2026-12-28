//! The process-wide state, the HTTP server and its route table.
const std = @import("std");
const httpz = @import("httpz");
const pg = @import("pg");
const db = @import("db/db.zig");
const Config = @import("config.zig").Config;
const api = @import("api/common.zig");
const accounts = @import("api/accounts.zig");
const scrobble_api = @import("api/scrobbles.zig");
const listenbrainz = @import("api/listenbrainz.zig");
const lastfm = @import("api/lastfm.zig");
const stats_api = @import("api/stats.zig");
const catalog_api = @import("api/catalog.zig");
const discovery = @import("api/discovery.zig");
const users_api = @import("api/users.zig");
const profiles_api = @import("api/profiles.zig");
const follows = @import("api/follows.zig");
const playlists = @import("api/playlists.zig");
const charts = @import("api/charts.zig");
const loves_api = @import("api/loves.zig");
const corrections_api = @import("api/corrections.zig");
const transfers = @import("api/transfers.zig");
const art = @import("art.zig");
const oauth = @import("api/oauth.zig");
const connections_api = @import("api/connections.zig");
const admin = @import("api/admin.zig");
const site = @import("api/site.zig");
const settings = @import("settings.zig");
const live = @import("live.zig");
const auth = @import("auth.zig");

const log = std.log.scoped(.app);

pub const App = struct {
    io: std.Io,
    allocator: std.mem.Allocator,
    pool: db.Pool,
    config: Config,
    http_client: std.http.Client,
    password_slots: std.Io.Semaphore = .{ .permits = 4 },
    /// Cover uploads being stored, so that slow writes leave database connections for everything else.
    cover_slots: std.Io.Semaphore = .{ .permits = 4 },
    transfers: transfers.Slots = .{},
    live: live.Live = .{},
    /// Upstream art fetches under way, and how long each may take.
    art_fetches: art.Fetches = .{},
    art_timeout: std.Io.Duration = .fromSeconds(5),
    settings: settings.Cache,

    pub fn init(io: std.Io, allocator: std.mem.Allocator, pool: *pg.Pool, config: Config) App {
        return .{
            .io = io,
            .allocator = allocator,
            .pool = .{ .conns = pool },
            .config = config,
            .http_client = .{ .io = io, .allocator = allocator },
            .settings = .{ .values = .from(config) },
        };
    }

    /// The switches and limits that hold now.
    pub fn values(app: *App) settings.Values {
        return app.settings.current(app.io);
    }

    pub fn deinit(app: *App) void {
        app.live.deinit(app.io, app.allocator);
        app.http_client.deinit();
    }

    pub fn dispatch(app: *App, action: httpz.Action(*RequestContext), req: *httpz.Request, res: *httpz.Response) !void {
        app.settings.refresh(app);
        var context: RequestContext = .{ .app = app };
        // A browser hides every other header from a page on another origin.
        if (app.config.cors_origin != null) res.header("Access-Control-Expose-Headers", "ETag, Retry-After, X-RateLimit-Limit, X-RateLimit-Remaining, X-RateLimit-Reset-In");
        // Art is exempt: one page shows many images, and upstream fetches have their own cap per address.
        if (req.method == .GET and std.mem.startsWith(u8, req.url.path, "/v1/") and !std.mem.startsWith(u8, req.url.path, "/v1/art/")) {
            context.is_read = true;
            if (!try context.admitRead(req, res)) return;
        }
        try action(&context, req, res);
        if (context.is_read and req.method == .GET) try answerUnchanged(req, res);
    }

    /// Names the body with a hash, and leaves it out when the client already has that one.
    fn answerUnchanged(req: *httpz.Request, res: *httpz.Response) !void {
        // A stream or an export has already been sent.
        if (res.written or res.chunked or res.status != 200) return;
        const buffered = res.buffer.writer.buffered();
        const body = if (buffered.len > 0) buffered else res.body;
        // Weak, because a proxy may compress the body.
        const tag = try std.fmt.allocPrint(res.arena, "W/\"{x:0>16}\"", .{std.hash.Wyhash.hash(0, body)});
        res.header("ETag", tag);
        // The answer can depend on the caller, and it is only good after asking again.
        res.header("Cache-Control", "private, no-cache");
        if (!matches(req.header("if-none-match") orelse return, tag)) return;
        res.status = 304;
        res.content_type = null;
        res.clearWriter();
        res.body = "";
    }

    fn matches(list: []const u8, tag: []const u8) bool {
        var tags = std.mem.splitScalar(u8, list, ',');
        while (tags.next()) |part| {
            const known = std.mem.trim(u8, part, " \t");
            if (std.mem.eql(u8, known, "*") or std.mem.eql(u8, std.mem.cutPrefix(u8, known, "W/") orelse known, tag[2..])) return true;
        }
        return false;
    }

    pub fn notFound(_: *App, _: *httpz.Request, res: *httpz.Response) !void {
        try api.fail(res, .not_found, "no such route");
    }

    pub fn uncaughtError(_: *App, req: *httpz.Request, res: *httpz.Response, err: anyerror) void {
        const bad_request = err == error.InvalidEscapeSequence;
        // Only the path: query strings and bodies can carry credentials.
        if (!bad_request) log.warn("{t} {s}: {t}", .{ req.method, req.url.path, err });
        writeFailure(req, res, bad_request) catch {
            res.status = 500;
        };
    }

    /// Each protocol reports an internal error in its own shape.
    fn writeFailure(req: *httpz.Request, res: *httpz.Response, bad_request: bool) !void {
        if (std.mem.startsWith(u8, req.url.path, "/oauth/")) return oauth.fail(res, bad_request);
        if (std.mem.startsWith(u8, req.url.path, "/2.0")) return lastfm.fail(req, res, bad_request);
        const message = if (bad_request) "malformed percent escape" else "internal error";
        if (std.mem.startsWith(u8, req.url.path, "/1/") or std.mem.eql(u8, req.url.path, listenbrainz.short_path)) return listenbrainz.fail(res, if (bad_request) 400 else 500, message);
        try api.fail(res, if (bad_request) .invalid_request else .internal, message);
    }
};

pub const RequestContext = struct {
    app: *App,
    /// The `Bearer` caller once looked up.
    bearer: ??auth.Identity = null,
    /// Whether the answer is data to be read, and not a token or the result of a change.
    is_read: bool = false,

    /// Who the `Authorization: <scheme> <token>` header names, if it names anyone.
    pub fn identify(context: *RequestContext, req: *httpz.Request, scheme: []const u8) !?auth.Identity {
        const is_bearer = std.mem.eql(u8, scheme, "Bearer");
        if (is_bearer) if (context.bearer) |known| return known;
        const found: ?auth.Identity = found: {
            const header = req.header("authorization") orelse break :found null;
            if (header.len <= scheme.len or !std.ascii.startsWithIgnoreCase(header, scheme) or header[scheme.len] != ' ') break :found null;
            const conn = try context.app.pool.acquire();
            defer context.app.pool.release(conn);
            break :found try auth.authenticate(conn, req.arena, header[scheme.len + 1 ..]);
        };
        if (is_bearer) context.bearer = found;
        return found;
    }

    /// The `/v1` caller. Answers 401 or 403 itself and returns null when the request may not proceed.
    pub fn require(context: *RequestContext, req: *httpz.Request, res: *httpz.Response, access: auth.Access) !?auth.Identity {
        const caller = try context.identify(req, "Bearer") orelse {
            try api.fail(res, .unauthorized, "missing or invalid token");
            return null;
        };
        if (!caller.allows(access)) {
            try api.fail(res, .forbidden, "this token may not do that");
            return null;
        }
        return caller;
    }

    /// Signed-in callers read freely; everyone else is counted. Answers the request itself when refused.
    fn admitRead(context: *RequestContext, req: *httpz.Request, res: *httpz.Response) !bool {
        if (try context.identify(req, "Bearer") != null) return true;
        const key = req.header("x-api-key") orelse (try req.query()).get("api_key");
        const read = try context.countRead(req, res, key);
        if (!read.allowed) {
            try api.fail(res, .rate_limited, "too many requests, try again later");
            return false;
        }
        if (key != null and !read.known_key) {
            try api.fail(res, .unauthorized, "unknown api key");
            return false;
        }
        return true;
    }

    /// Counts one read against the client's address, with a higher limit when a known API key is
    /// sent. Keys are public and free to make, so more of them from one address buy nothing.
    /// The response says how much is left.
    pub fn countRead(context: *RequestContext, req: *httpz.Request, res: *httpz.Response, key: ?[]const u8) !struct { allowed: bool, known_key: bool } {
        const values = context.app.values();
        const ip = try context.clientIp(req);
        const conn = try context.app.pool.acquire();
        defer context.app.pool.release(conn);
        // Parsing first keeps bytes the database would reject out of the query.
        const known = if (key) |client_id| auth.parseSecret(client_id) != null and try oauth.appExists(conn, client_id) else false;
        const limit = if (known) values.key_rate else values.anon_rate;
        if (limit == 0) return .{ .allowed = true, .known_key = known };
        const bucket = try std.fmt.allocPrint(req.arena, "{s}:{s}", .{ if (known) "key" else "read", ip });
        // Unknown keys are counted too, or guessing them would be free.
        const hit = try auth.hitWindow(conn, bucket, 60);
        const count: u32 = @intCast(hit.count); // starts at 1 and only grows
        const reset_in = try std.fmt.allocPrint(res.arena, "{d}", .{hit.reset_in});
        res.header("X-RateLimit-Limit", try std.fmt.allocPrint(res.arena, "{d}", .{limit}));
        res.header("X-RateLimit-Remaining", try std.fmt.allocPrint(res.arena, "{d}", .{limit -| count}));
        res.header("X-RateLimit-Reset-In", reset_in);
        if (count > limit) res.header("Retry-After", reset_in);
        return .{ .allowed = count <= limit, .known_key = known };
    }

    pub fn clientIp(context: *RequestContext, req: *httpz.Request) ![]const u8 {
        // A proxy may append its own header line, so the last one counts. httpz drops headers
        // past its limit; a full table may have lost that line, so none of them is trusted.
        var forwarded: ?[]const u8 = null;
        if (req.headers.len < req.headers.keys.len) {
            var headers = req.headers.iterator();
            while (headers.next()) |header| {
                if (std.mem.eql(u8, header.key, "x-forwarded-for")) forwarded = header.value;
            }
        }
        return auth.clientIp(req.arena, context.app.config.trust_proxy, req.address, forwarded);
    }
};

pub const Server = httpz.Server(*App);

/// The largest body of every route but the upload of an import.
const max_body = 2 * 1024 * 1024;

/// httpz hands over larger bodies unread, for the one route that takes them.
const BodyLimit = struct {
    cors_origin: ?[]const u8,

    pub const Config = struct { cors_origin: ?[]const u8 };

    pub fn init(config: BodyLimit.Config) !BodyLimit {
        return .{ .cors_origin = config.cors_origin };
    }

    pub fn execute(limit: *const BodyLimit, req: *httpz.Request, res: *httpz.Response, executor: anytype) !void {
        // Reading the rest of a refused body would let a slow client keep the thread.
        defer if (req.unread_body > 0) {
            req.conn.handover = .close;
        };
        if (req.unread_body > 0 and !std.mem.eql(u8, req.url.path, transfers.upload_path)) {
            // The CORS middleware comes after this one, and a browser hides an answer without its header.
            if (limit.cors_origin) |origin| res.header("Access-Control-Allow-Origin", origin);
            return api.fail(res, .too_large, "a request is at most 2 MB");
        }
        return executor.next();
    }
};

/// Builds the server in place; `server` must not move afterwards.
pub fn initServer(server: *Server, app: *App) !void {
    server.* = try Server.init(app.io, app.allocator, .{
        .address = .{ .ip = app.config.listen },
        .request = .{ .max_body_size = max_body, .lazy_read_size = max_body + 1, .max_form_count = 640, .buffer_size = 8192 },
        // 16 of the large buffers exist from the start. A larger body gets its own.
        .workers = .{ .max_conn = 512, .large_buffer_size = 64 * 1024 },
        .thread_pool = .{ .count = 32 },
        .timeout = .{ .request = 10, .keepalive = 60 },
    }, app);
    errdefer server.deinit();

    var middlewares: [2]httpz.Middleware(*App) = undefined;
    middlewares[0] = try server.middleware(BodyLimit, .{ .cors_origin = app.config.cors_origin });
    var count: usize = 1;
    if (app.config.cors_origin) |origin| {
        middlewares[1] = try server.middleware(httpz.middleware.Cors, .{
            .origin = origin,
            .headers = "Authorization, Content-Type, If-None-Match, X-Api-Key",
            .methods = "GET, POST, PUT, PATCH, DELETE",
            .max_age = "86400",
        });
        count = 2;
    }
    const router = try server.router(.{ .middlewares = middlewares[0..count] });
    router.get("/healthz", healthz, .{});
    router.get("/openapi.yaml", openapi, .{});
    accounts.routes(router);
    users_api.routes(router);
    profiles_api.routes(router);
    follows.routes(router);
    playlists.routes(router);
    scrobble_api.routes(router);
    listenbrainz.routes(router);
    lastfm.routes(router);
    stats_api.routes(router);
    charts.routes(router);
    catalog_api.routes(router);
    discovery.routes(router);
    loves_api.routes(router);
    corrections_api.routes(router);
    transfers.routes(router);
    art.routes(router);
    oauth.routes(router);
    connections_api.routes(router);
    admin.routes(router);
    site.routes(router);
}

fn openapi(_: *RequestContext, _: *httpz.Request, res: *httpz.Response) !void {
    res.header("Content-Type", "application/yaml");
    res.body = @embedFile("openapi.yaml");
}

fn healthz(context: *RequestContext, _: *httpz.Request, res: *httpz.Response) !void {
    _ = context.app.pool.exec("select 1", .{}) catch |err| {
        log.warn("healthz: {t}", .{err});
        res.status = 503;
        return res.json(.{ .status = "unavailable" }, .{});
    };
    try res.json(.{ .status = "ok" }, .{});
}
