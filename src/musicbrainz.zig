//! A small MusicBrainz web service client: the mirror first, the paced public service as fallback.
const std = @import("std");
const upstream = @import("upstream.zig");

const log = std.log.scoped(.musicbrainz);
const Allocator = std.mem.Allocator;

const max_body = 8 * 1024 * 1024;

pub const Error = upstream.Error;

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

    fn timed(client: *Client, arena: Allocator, base: []const u8, path: []const u8) Error![]const u8 {
        const url = try std.mem.concat(arena, u8, &.{ base, path });
        const response = try upstream.get(client.io, client.http, arena, url, .{ .timeout = client.timeout, .max_body = max_body });
        return response.body;
    }
};
