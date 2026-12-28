//! The `/v1` error shape and body parsing shared by the handlers.
const std = @import("std");
const httpz = @import("httpz");
const pg = @import("pg");

pub const Code = enum {
    invalid_request,
    unauthorized,
    forbidden,
    not_found,
    username_taken,
    conflict,
    too_large,
    rate_limited,
    unavailable,
    internal,

    fn status(code: Code) u16 {
        return switch (code) {
            .invalid_request => 400,
            .unauthorized => 401,
            .forbidden => 403,
            .not_found => 404,
            .username_taken, .conflict => 409,
            .too_large => 413,
            .rate_limited => 429,
            .unavailable => 503,
            .internal => 500,
        };
    }
};

/// The answer when the caller's token stopped working during the request.
pub fn signedOut(res: *httpz.Response, conn: *pg.Conn) !void {
    try conn.rollback();
    return fail(res, .unauthorized, "missing or invalid token");
}

/// `fail` with a message that names a limit.
pub fn failWith(res: *httpz.Response, code: Code, comptime format: []const u8, args: anytype) !void {
    return fail(res, code, try std.fmt.allocPrint(res.arena, format, args));
}

/// The answer to something new while its switch is off.
pub fn turnedOff(res: *httpz.Response, comptime what: []const u8) !void {
    return fail(res, .forbidden, what ++ " are turned off here");
}

pub fn fail(res: *httpz.Response, code: Code, message: []const u8) !void {
    res.status = code.status();
    try res.json(.{ .@"error" = .{ .code = @tagName(code), .message = message } }, .{});
}

/// The JSON body as `T`, ignoring unknown fields. Slices live as long as the request.
pub fn parseBody(comptime T: type, req: *httpz.Request) error{ InvalidRequest, OutOfMemory }!T {
    const body = req.body() orelse return error.InvalidRequest;
    return std.json.parseFromSliceLeaky(T, req.arena, body, .{ .ignore_unknown_fields = true }) catch |err| switch (err) {
        error.OutOfMemory => error.OutOfMemory,
        else => error.InvalidRequest,
    };
}

/// Query times are bounded well inside what a timestamp column can hold.
pub const max_unix_seconds = 100_000_000_000;

/// An optional Unix time in seconds.
pub fn timeParam(text: ?[]const u8) error{InvalidRequest}!?i64 {
    if (text == null) return null;
    return try intParam(i64, text, 0, -max_unix_seconds, max_unix_seconds);
}

/// An integer query parameter within `min..max`, or `default` when absent.
pub fn intParam(comptime T: type, text: ?[]const u8, default: T, min: T, max: T) error{InvalidRequest}!T {
    const value = std.fmt.parseInt(T, text orelse return default, 10) catch return error.InvalidRequest;
    if (value < min or value > max) return error.InvalidRequest;
    return value;
}
