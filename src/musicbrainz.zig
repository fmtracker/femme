//! A small MusicBrainz web service client: the mirror first, the paced public service as fallback.
const std = @import("std");
const build_options = @import("build_options");

const log = std.log.scoped(.musicbrainz);
const Allocator = std.mem.Allocator;

const user_agent = "femme/" ++ build_options.version ++ " ( https://github.com/fmtracker/femme )";
const max_body = 8 * 1024 * 1024;

pub const Error = error{ NotFound, Unavailable, BadResponse, OutOfMemory, Canceled };

pub const Client = struct {
    io: std.Io,
    http: *std.http.Client,
    mirror_url: ?[]const u8,
    public_url: []const u8,
    /// Between the starts of two calls to the public service.
    min_interval: std.Io.Duration,
    timeout: std.Io.Duration = .fromSeconds(10),
    last_public: ?std.Io.Timestamp = null,

    /// The body of `GET <server><path>`. Not safe to call from two tasks at once.
    pub fn get(client: *Client, arena: Allocator, path: []const u8) Error![]const u8 {
        if (client.mirror_url) |mirror| {
            if (client.timed(arena, mirror, path)) |body| return body else |err| switch (err) {
                error.Unavailable => log.warn("mirror unavailable, using the public service", .{}),
                else => return err,
            }
        }
        if (client.last_public) |last| {
            const wait = client.min_interval.nanoseconds - last.untilNow(client.io, .awake).nanoseconds;
            if (wait > 0) try client.io.sleep(.{ .nanoseconds = wait }, .awake);
        }
        client.last_public = .now(client.io, .awake);
        return client.timed(arena, client.public_url, path);
    }

    /// `fetch` with a deadline, which `std.http.Client` does not have.
    fn timed(client: *Client, arena: Allocator, base: []const u8, path: []const u8) Error![]const u8 {
        const url = try std.mem.concat(arena, u8, &.{ base, path });
        const Outcome = union(enum) {
            response: Error![]const u8,
            deadline: std.Io.Cancelable!void,
        };
        var buffer: [2]Outcome = undefined;
        var select: std.Io.Select(Outcome) = .init(client.io, &buffer);
        // Joins the loser before returning, so `arena` is no longer in use.
        defer select.cancelDiscard();
        select.concurrent(.response, fetch, .{ client.http, arena, url }) catch return error.Unavailable;
        select.concurrent(.deadline, std.Io.sleep, .{ client.io, client.timeout, .awake }) catch return error.Unavailable;
        return switch (try select.await()) {
            .response => |response| response,
            .deadline => error.Unavailable,
        };
    }
};

fn fetch(http: *std.http.Client, arena: Allocator, url: []const u8) Error![]const u8 {
    const uri = std.Uri.parse(url) catch return error.BadResponse;
    var request = http.request(.GET, uri, .{
        .headers = .{ .user_agent = .{ .override = user_agent }, .accept_encoding = .omit },
        .extra_headers = &.{.{ .name = "accept", .value = "application/json" }},
    }) catch |err| return transport(err);
    defer request.deinit();
    request.sendBodiless() catch |err| return transport(err);
    var redirects: [4096]u8 = undefined;
    var response = request.receiveHead(&redirects) catch |err| return transport(err);
    const status: u16 = @backingInt(response.head.status);
    if (status == 404) return error.NotFound;
    if (status == 429 or status >= 500) return error.Unavailable;
    if (status != 200) return error.BadResponse;
    const reader = response.reader(&.{});
    return reader.allocRemaining(arena, .limited(max_body)) catch |err| switch (err) {
        error.OutOfMemory => error.OutOfMemory,
        error.StreamTooLong => error.BadResponse,
        error.ReadFailed => error.Unavailable,
    };
}

fn transport(err: anyerror) Error {
    return switch (err) {
        error.OutOfMemory => error.OutOfMemory,
        error.Canceled => error.Canceled,
        else => error.Unavailable,
    };
}
