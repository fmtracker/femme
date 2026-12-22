//! The process-wide state, the HTTP server and its route table.
const std = @import("std");
const httpz = @import("httpz");
const pg = @import("pg");
const Config = @import("config.zig").Config;
const api = @import("api/common.zig");

const log = std.log.scoped(.app);

pub const App = struct {
    io: std.Io,
    allocator: std.mem.Allocator,
    pool: *pg.Pool,
    config: Config,
    http_client: std.http.Client,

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
        // Only the path: query strings and bodies can carry credentials.
        log.warn("{t} {s}: {t}", .{ req.method, req.url.path, err });
        api.fail(res, .internal, "internal error") catch {
            res.status = 500;
        };
    }
};

pub const RequestContext = struct {
    app: *App,
};

pub const Server = httpz.Server(*App);

/// Builds the server in place; `server` must not move afterwards.
pub fn initServer(server: *Server, app: *App) !void {
    server.* = try Server.init(app.io, app.allocator, .{
        .address = .{ .ip = app.config.listen },
        .request = .{ .max_body_size = 2 * 1024 * 1024, .max_form_count = 512, .buffer_size = 8192 },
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
}

fn healthz(context: *RequestContext, _: *httpz.Request, res: *httpz.Response) !void {
    _ = context.app.pool.exec("select 1", .{}) catch |err| {
        log.warn("healthz: {t}", .{err});
        res.status = 503;
        return res.json(.{ .status = "unavailable" }, .{});
    };
    try res.json(.{ .status = "ok" }, .{});
}
