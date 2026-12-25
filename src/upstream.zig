//! One GET to another service, with the deadline and size limit `std.http.Client` does not have.
const std = @import("std");
const build_options = @import("build_options");

const Allocator = std.mem.Allocator;

const user_agent = "femme/" ++ build_options.version ++ " ( https://github.com/fmtracker/femme )";

pub const Error = error{ NotFound, Busy, Unavailable, BadResponse, OutOfMemory, Canceled };

pub const Options = struct { timeout: std.Io.Duration, max_body: usize };

/// Both slices live in the arena given to `get`.
pub const Response = struct { content_type: []const u8, body: []const u8 };

/// Follows redirects and returns the body of a 200. 429 and 503 are `Busy`; network failures,
/// other 5xx and a missed deadline are `Unavailable`.
pub fn get(io: std.Io, http: *std.http.Client, arena: Allocator, url: []const u8, options: Options) Error!Response {
    const Outcome = union(enum) {
        response: Error!Response,
        deadline: std.Io.Cancelable!void,
    };
    var buffer: [2]Outcome = undefined;
    var select: std.Io.Select(Outcome) = .init(io, &buffer);
    // Joins the loser before returning, so `arena` is no longer in use.
    defer select.cancelDiscard();
    select.concurrent(.response, fetch, .{ http, arena, url, options.max_body }) catch return error.Unavailable;
    select.concurrent(.deadline, std.Io.sleep, .{ io, options.timeout, .awake }) catch return error.Unavailable;
    return switch (try select.await()) {
        .response => |response| response,
        .deadline => error.Unavailable,
    };
}

fn fetch(http: *std.http.Client, arena: Allocator, url: []const u8, max_body: usize) Error!Response {
    const uri = std.Uri.parse(url) catch return error.BadResponse;
    try keepTime(http);
    var request = http.request(.GET, uri, .{
        .headers = .{ .user_agent = .{ .override = user_agent }, .accept_encoding = .omit },
    }) catch |err| return transport(err);
    defer request.deinit();
    request.sendBodiless() catch |err| return transport(err);
    var redirects: [8 * 1024]u8 = undefined;
    var response = request.receiveHead(&redirects) catch |err| return transport(err);
    const status: u16 = @backingInt(response.head.status);
    if (status == 404) return error.NotFound;
    if (status == 429 or status == 503) return error.Busy;
    if (status >= 500) return error.Unavailable;
    if (status != 200) return error.BadResponse;
    // The head is overwritten once the body is read.
    const content_type = try arena.dupe(u8, response.head.content_type orelse "");
    const reader = response.reader(&.{});
    const body = reader.allocRemaining(arena, .limited(max_body)) catch |err| switch (err) {
        error.OutOfMemory => return error.OutOfMemory,
        error.StreamTooLong => return error.BadResponse,
        error.ReadFailed => return error.Unavailable,
    };
    return .{ .content_type = content_type, .body = body };
}

/// The client reads the clock only once, and would refuse every certificate issued after that.
fn keepTime(http: *std.http.Client) std.Io.Cancelable!void {
    try http.ca_bundle_lock.lock(http.io);
    defer http.ca_bundle_lock.unlock(http.io);
    const known = http.now orelse return;
    const now: std.Io.Timestamp = .now(http.io, .real);
    // Rarely, because connections being opened read it without the lock.
    if (known.durationTo(now).toMilliseconds() > std.time.ms_per_hour) http.now = now;
}

fn transport(err: anyerror) Error {
    return switch (err) {
        error.OutOfMemory => error.OutOfMemory,
        error.Canceled => error.Canceled,
        else => error.Unavailable,
    };
}

/// Appends `text` percent-encoded as a query string value.
pub fn encode(arena: Allocator, out: *std.ArrayList(u8), text: []const u8) !void {
    for (text) |c| {
        if (std.ascii.isAlphanumeric(c) or c == '-' or c == '.' or c == '_' or c == '~') {
            try out.append(arena, c);
        } else try out.print(arena, "%{X:0>2}", .{c});
    }
}
