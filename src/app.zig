//! The process-wide state, the HTTP server and its route table.
const std = @import("std");
const httpz = @import("httpz");
const pg = @import("pg");
const Config = @import("config.zig").Config;
const api = @import("api/common.zig");
const accounts = @import("api/accounts.zig");
const scrobble_api = @import("api/scrobbles.zig");
const listenbrainz = @import("api/listenbrainz.zig");
const lastfm = @import("api/lastfm.zig");
const stats_api = @import("api/stats.zig");
const catalog_api = @import("api/catalog.zig");
const discovery = @import("api/discovery.zig");
const art = @import("art.zig");
const auth = @import("auth.zig");

const log = std.log.scoped(.app);

pub const App = struct {
    io: std.Io,
    allocator: std.mem.Allocator,
    pool: *pg.Pool,
    config: Config,
    http_client: std.http.Client,
    password_slots: std.Io.Semaphore = .{ .permits = 4 },
    /// Upstream art fetches under way, and how long each may take.
    art_fetches: std.atomic.Value(u32) = .init(0),
    art_timeout: std.Io.Duration = .fromSeconds(5),

    pub fn init(io: std.Io, allocator: std.mem.Allocator, pool: *pg.Pool, config: Config) App {
        return .{
            .io = io,
            .allocator = allocator,
            .pool = pool,
            .config = config,
            .http_client = .{ .io = io, .allocator = allocator },
        };
    }

    pub fn deinit(app: *App) void {
        app.http_client.deinit();
    }

    pub fn dispatch(app: *App, action: httpz.Action(*RequestContext), req: *httpz.Request, res: *httpz.Response) !void {
        var context: RequestContext = .{ .app = app };
        try action(&context, req, res);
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
        if (std.mem.startsWith(u8, req.url.path, "/2.0")) return lastfm.fail(req, res, bad_request);
        const message = if (bad_request) "malformed percent escape" else "internal error";
        if (std.mem.startsWith(u8, req.url.path, "/1/")) return listenbrainz.fail(res, if (bad_request) 400 else 500, message);
        try api.fail(res, if (bad_request) .invalid_request else .internal, message);
    }
};

pub const RequestContext = struct {
    app: *App,

    /// Who the `Authorization: <scheme> <token>` header names, if it names anyone.
    pub fn identify(context: *RequestContext, req: *httpz.Request, scheme: []const u8) !?auth.Identity {
        const header = req.header("authorization") orelse return null;
        if (header.len <= scheme.len or !std.ascii.startsWithIgnoreCase(header, scheme) or header[scheme.len] != ' ') return null;
        const conn = try context.app.pool.acquire();
        defer context.app.pool.release(conn);
        return auth.authenticate(conn, req.arena, header[scheme.len + 1 ..]);
    }

    pub const Access = enum {
        /// Any live token: player tokens may scrobble and read.
        any,
        /// Account management needs a signed-in session.
        session,
    };

    /// The `/v1` caller. Answers 401 or 403 itself and returns null when the request may not proceed.
    pub fn require(context: *RequestContext, req: *httpz.Request, res: *httpz.Response, access: Access) !?auth.Identity {
        const caller = try context.identify(req, "Bearer") orelse {
            try api.fail(res, .unauthorized, "missing or invalid token");
            return null;
        };
        if (access == .session and caller.kind != .session) {
            try api.fail(res, .forbidden, "this needs a signed-in session");
            return null;
        }
        return caller;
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

/// Builds the server in place; `server` must not move afterwards.
pub fn initServer(server: *Server, app: *App) !void {
    server.* = try Server.init(app.io, app.allocator, .{
        .address = .{ .ip = app.config.listen },
        .request = .{ .max_body_size = 2 * 1024 * 1024, .max_form_count = 640, .buffer_size = 8192 },
        .workers = .{ .max_conn = 512 },
        .thread_pool = .{ .count = 32 },
        .timeout = .{ .request = 10, .keepalive = 60 },
    }, app);
    errdefer server.deinit();

    var middlewares: [1]httpz.Middleware(*App) = undefined;
    var count: usize = 0;
    if (app.config.cors_origin) |origin| {
        middlewares[0] = try server.middleware(httpz.middleware.Cors, .{
            .origin = origin,
            .headers = "Authorization, Content-Type",
            .methods = "GET, POST, PUT, PATCH, DELETE",
            .max_age = "86400",
        });
        count = 1;
    }
    const router = try server.router(.{ .middlewares = middlewares[0..count] });
    router.get("/healthz", healthz, .{});
    router.get("/openapi.yaml", openapi, .{});
    accounts.routes(router);
    scrobble_api.routes(router);
    listenbrainz.routes(router);
    lastfm.routes(router);
    stats_api.routes(router);
    catalog_api.routes(router);
    discovery.routes(router);
    art.routes(router);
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
