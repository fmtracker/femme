//! One request to another service, with the deadline and size limit `std.http.Client` does not have.
const std = @import("std");
const build_options = @import("build_options");

const Allocator = std.mem.Allocator;

const user_agent = "femme/" ++ build_options.version ++ " ( https://github.com/fmtracker/femme )";

pub const Error = error{ NotFound, Busy, Unavailable, BadResponse, OutOfMemory, Canceled };

pub const Options = struct { timeout: std.Io.Duration, max_body: usize };

/// Sent again when the first try gets no answer, so it must be fine to repeat.
pub const Call = struct {
    method: std.http.Method = .GET,
    url: []const u8,
    body: ?[]const u8 = null,
    content_type: ?[]const u8 = null,
    authorization: ?[]const u8 = null,
    headers: []const std.http.Header = &.{},
    redirects: bool = true,
    /// Filled in when the answer is an error.
    refusal: ?*Refusal = null,
};

/// What an error answer said. `status` is 0 when there was no answer.
pub const Refusal = struct { status: u16 = 0, retry_after: ?i32 = null, body: []const u8 = "" };

/// Both slices live in the arena given to `request`.
pub const Response = struct { content_type: []const u8, body: []const u8 };

pub fn get(io: std.Io, http: *std.http.Client, arena: Allocator, url: []const u8, options: Options) Error!Response {
    return request(io, http, arena, .{ .url = url }, options);
}

/// Follows redirects and returns the body of a 200; a 204 has none. 429 and 503 are `Busy`; network failures,
/// other 5xx and a missed deadline are `Unavailable`.
///
/// A connection the client kept may have been closed by the other end since, which shows only when
/// it is used. A request that gets no answer is therefore sent once more, on connections of its own.
pub fn request(io: std.Io, http: *std.http.Client, arena: Allocator, call: Call, options: Options) Error!Response {
    const started: std.Io.Timestamp = .now(io, .awake);
    return attempt(io, http, arena, call, options) catch |err| switch (err) {
        error.Dropped => {
            // Not the kept ones: every host along the redirects may hold several dead ones.
            var fresh: std.http.Client = .{ .io = io, .allocator = http.allocator };
            defer fresh.deinit();
            const left: std.Io.Duration = .fromNanoseconds(options.timeout.nanoseconds - started.untilNow(io, .awake).nanoseconds);
            return attempt(io, &fresh, arena, call, .{ .timeout = left, .max_body = options.max_body }) catch |again| switch (again) {
                error.Dropped => error.Unavailable,
                else => |other| other,
            };
        },
        else => |other| other,
    };
}

/// `Dropped` when the request got no answer at all.
const Attempted = Error || error{Dropped};

fn attempt(io: std.Io, http: *std.http.Client, arena: Allocator, call: Call, options: Options) Attempted!Response {
    const Outcome = union(enum) {
        response: Attempted!Response,
        deadline: std.Io.Cancelable!void,
    };
    var buffer: [2]Outcome = undefined;
    var select: std.Io.Select(Outcome) = .init(io, &buffer);
    // Joins the loser before returning, so `arena` is no longer in use.
    defer select.cancelDiscard();
    select.concurrent(.response, fetch, .{ http, arena, call, options.max_body }) catch return error.Unavailable;
    select.concurrent(.deadline, std.Io.sleep, .{ io, options.timeout, .awake }) catch return error.Unavailable;
    return switch (try select.await()) {
        .response => |response| response,
        .deadline => error.Unavailable,
    };
}

fn fetch(http: *std.http.Client, arena: Allocator, call: Call, max_body: usize) Attempted!Response {
    const uri = std.Uri.parse(call.url) catch return error.BadResponse;
    try keepTime(http);
    var sent = http.request(call.method, uri, .{
        .headers = .{
            .user_agent = .{ .override = user_agent },
            .accept_encoding = .omit,
            .authorization = if (call.authorization) |value| .{ .override = value } else .omit,
            .content_type = if (call.content_type) |value| .{ .override = value } else .omit,
        },
        .extra_headers = call.headers,
        .redirect_behavior = if (call.redirects) .init(3) else .unhandled,
    }) catch |err| return transport(err);
    defer sent.deinit();
    if (call.body) |body| {
        // The client wants to be able to write there.
        sent.sendBodyComplete(try arena.dupe(u8, body)) catch |err| return dropped(&sent, err);
    } else sent.sendBodiless() catch |err| return dropped(&sent, err);
    var redirects: [8 * 1024]u8 = undefined;
    var response = sent.receiveHead(&redirects) catch |err| return dropped(&sent, err);
    const status: u16 = @backingInt(response.head.status);
    if (call.refusal) |refusal| if (status >= 300) {
        refusal.* = .{ .status = status };
        var headers = response.head.iterateHeaders();
        while (headers.next()) |header| if (std.ascii.eqlIgnoreCase(header.name, "retry-after")) {
            refusal.retry_after = std.fmt.parseInt(i32, header.value, 10) catch null;
        };
        // Only for the reason, so without it the status has to do.
        refusal.body = response.reader(&.{}).allocRemaining(arena, .limited(16 * 1024)) catch "";
    };
    if (status == 404) return error.NotFound;
    if (status == 429 or status == 503) return error.Busy;
    if (status >= 500) return error.Unavailable;
    if (status == 204) {
        // Without a length the client would wait for the connection to close.
        sent.response_content_length = 0;
        return .{ .content_type = "", .body = "" };
    }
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

/// A request that was not answered. Its connection must not be kept: the client would keep one that
/// failed while sending.
fn dropped(sent: *std.http.Client.Request, err: anyerror) Attempted {
    if (sent.connection) |connection| connection.closing = true;
    return switch (transport(err)) {
        error.Unavailable => error.Dropped,
        else => |other| other,
    };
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
