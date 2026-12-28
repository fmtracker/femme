//! The accounts at other services that a user connected.
const std = @import("std");
const httpz = @import("httpz");
const api = @import("common.zig");
const auth = @import("../auth.zig");
const connections = @import("../connections.zig");
const db = @import("../db/db.zig");
const RequestContext = @import("../app.zig").RequestContext;

pub fn routes(router: anytype) void {
    router.get("/v1/me/connections", list, .{});
    router.post("/v1/me/connections/:service/authorize", authorize, .{});
    router.post("/v1/me/connections/:service", connect, .{});
    router.patch("/v1/me/connections/:service", change, .{});
    router.delete("/v1/me/connections/:service", disconnect, .{});
}

const max_per_hour = 30;

const Connection = struct {
    service: []const u8,
    account_name: []const u8,
    account_url: ?[]const u8,
    client_id: []const u8,
    shown: bool,
    scrobbles: bool,
    expired: bool,
    checked_at: ?i64,
    created_at: i64,
};

/// Every service that can be connected here, or was.
fn list(context: *RequestContext, req: *httpz.Request, res: *httpz.Response) !void {
    const caller = try context.require(req, res, .session) orelse return;
    const conn = try context.app.pool.acquire();
    defer context.app.pool.release(conn);
    const made = try db.all(Connection, conn, req.arena, "select service, account_name, account_url, client_id, shown, scrobbles, expired, extract(epoch from checked_at)::bigint, extract(epoch from created_at)::bigint from connections where user_id = $1", .{caller.user_id});
    const Listed = struct { service: connections.Service, available: bool, redirect_uri: ?[]const u8, can_scrobble: bool, connection: ?Connection };
    var listed: std.ArrayList(Listed) = .empty;
    const available = connections.available(context.app);
    for (std.enums.values(connections.Service)) |service| {
        const connection = for (made) |one| {
            if (std.mem.eql(u8, one.service, @tagName(service))) break one;
        } else null;
        if (!available and connection == null) continue;
        try listed.append(req.arena, .{ .service = service, .available = available, .redirect_uri = if (available) try connections.returnUrl(context.app, req.arena, service) else null, .can_scrobble = connections.about(service).plays_path != null, .connection = connection });
    }
    try res.json(.{ .services = listed.items }, .{});
}

fn serviceOf(req: *httpz.Request, res: *httpz.Response) !?connections.Service {
    return std.meta.stringToEnum(connections.Service, req.param("service").?) orelse {
        try api.fail(res, .not_found, "no such service");
        return null;
    };
}

fn authorize(context: *RequestContext, req: *httpz.Request, res: *httpz.Response) !void {
    const caller = try context.require(req, res, .session) orelse return;
    const service = try serviceOf(req, res) orelse return;
    if (!connections.available(context.app)) return api.fail(res, .not_found, "this service cannot be connected here");
    if (!context.app.values().connections) return api.turnedOff(res, "new connections");
    const body = api.parseBody(struct { client_id: []const u8 }, req) catch return api.fail(res, .invalid_request, "expected client_id");
    if (!connections.validClientId(service, body.client_id)) return api.fail(res, .invalid_request, "this is not the client id of an app at the service");
    if (try connections.paused(context.app, service, body.client_id)) return api.fail(res, .unavailable, "the service takes no requests of this app for now, try again later");
    const attempts = attempts: {
        const conn = try context.app.pool.acquire();
        defer context.app.pool.release(conn);
        break :attempts try auth.hit(conn, try std.fmt.allocPrint(req.arena, "connect:{d}", .{caller.user_id}), 60 * 60);
    };
    if (attempts > max_per_hour) return api.fail(res, .rate_limited, "too many attempts, try again later");
    try res.json(.{ .redirect_to = try connections.start(context.app, req.arena, caller.user_id, service, body.client_id) }, .{});
}

fn connect(context: *RequestContext, req: *httpz.Request, res: *httpz.Response) !void {
    const caller = try context.require(req, res, .session) orelse return;
    const service = try serviceOf(req, res) orelse return;
    if (!connections.available(context.app)) return api.fail(res, .not_found, "this service cannot be connected here");
    if (!context.app.values().connections) return api.turnedOff(res, "new connections");
    const body = api.parseBody(struct { code: []const u8, state: []const u8 }, req) catch return api.fail(res, .invalid_request, "expected code and state");
    switch (try connections.finish(context.app, req.arena, caller.user_id, service, body.state, body.code)) {
        .connected => res.status = 204,
        .stale => try api.fail(res, .conflict, "this took too long or was started elsewhere, connect again"),
        .not_allowed => try api.fail(res, .forbidden, "the service does not let this account connect"),
        .unavailable => try api.fail(res, .unavailable, "the service did not answer as expected, try again later"),
    }
}

fn change(context: *RequestContext, req: *httpz.Request, res: *httpz.Response) !void {
    const caller = try context.require(req, res, .session) orelse return;
    const service = try serviceOf(req, res) orelse return;
    const expected = "expected shown or scrobbles";
    const body = api.parseBody(struct { shown: ?bool = null, scrobbles: ?bool = null }, req) catch return api.fail(res, .invalid_request, expected);
    if (body.shown == null and body.scrobbles == null) return api.fail(res, .invalid_request, expected);
    if (body.scrobbles == true and connections.about(service).plays_path == null) return api.fail(res, .invalid_request, "this service has no plays");
    // What was played while it was off stays out.
    const changed = try context.app.pool.exec(
        \\update connections set shown = coalesce($3, shown), scrobbles = coalesce($4, scrobbles),
        \\  read_through = case when $4 and not scrobbles then $5 else read_through end
        \\where user_id = $1 and service = $2
    , .{ caller.user_id, @tagName(service), body.shown, body.scrobbles, std.Io.Clock.real.now(context.app.io).toMilliseconds() });
    if (changed != 1) return api.fail(res, .not_found, "not connected");
    res.status = 204;
}

/// The plays it brought stay: `DELETE /v1/scrobbles?source=connection` removes those.
fn disconnect(context: *RequestContext, req: *httpz.Request, res: *httpz.Response) !void {
    const caller = try context.require(req, res, .session) orelse return;
    const service = try serviceOf(req, res) orelse return;
    _ = try context.app.pool.exec("delete from connections where user_id = $1 and service = $2", .{ caller.user_id, @tagName(service) });
    res.status = 204;
}
