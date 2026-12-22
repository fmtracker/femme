//! The `/v1` error shape and body parsing shared by the handlers.
const std = @import("std");
const httpz = @import("httpz");

pub const Code = enum {
    invalid_request,
    unauthorized,
    forbidden,
    not_found,
    username_taken,
    rate_limited,
    internal,

    fn status(code: Code) u16 {
        return switch (code) {
            .invalid_request => 400,
            .unauthorized => 401,
            .forbidden => 403,
            .not_found => 404,
            .username_taken => 409,
            .rate_limited => 429,
            .internal => 500,
        };
    }
};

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
