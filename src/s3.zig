//! The three calls we make to an S3-compatible bucket, signed with AWS Signature Version 4.
const std = @import("std");
const upstream = @import("upstream.zig");

const Allocator = std.mem.Allocator;
const Sha256 = std.crypto.hash.sha2.Sha256;
const Hmac = std.crypto.auth.hmac.sha2.HmacSha256;

/// The bucket is named in the path, which every compatible service accepts.
pub const Bucket = struct {
    /// Such as `https://s3.eu-central-1.amazonaws.com`, without a slash at the end.
    endpoint: []const u8,
    name: []const u8,
    region: []const u8 = "us-east-1",
    access_key: []const u8,
    secret_key: []const u8,
};

const timeout: std.Io.Duration = .fromSeconds(15);

pub fn put(io: std.Io, http: *std.http.Client, arena: Allocator, bucket: Bucket, name: []const u8, content_type: []const u8, body: []const u8) upstream.Error!void {
    _ = try send(io, http, arena, bucket, .PUT, name, content_type, body, 64 * 1024);
}

pub fn get(io: std.Io, http: *std.http.Client, arena: Allocator, bucket: Bucket, name: []const u8, max_body: usize) upstream.Error![]const u8 {
    return (try send(io, http, arena, bucket, .GET, name, null, null, max_body)).body;
}

/// Fine when there is no such object.
pub fn delete(io: std.Io, http: *std.http.Client, arena: Allocator, bucket: Bucket, name: []const u8) upstream.Error!void {
    _ = send(io, http, arena, bucket, .DELETE, name, null, null, 64 * 1024) catch |err| switch (err) {
        error.NotFound => {},
        else => return err,
    };
}

fn send(io: std.Io, http: *std.http.Client, arena: Allocator, bucket: Bucket, method: std.http.Method, name: []const u8, content_type: ?[]const u8, body: ?[]const u8, max_body: usize) upstream.Error!upstream.Response {
    const url = try std.fmt.allocPrint(arena, "{s}/{s}/{s}", .{ bucket.endpoint, bucket.name, name });
    const digest = hexDigest(body orelse "");
    const time = timestamp(std.Io.Timestamp.now(io, .real).toSeconds());
    const authorization = try sign(arena, bucket, @tagName(method), url, &digest, &time);
    return upstream.request(io, http, arena, .{
        .method = method,
        .url = url,
        .body = body,
        .content_type = content_type,
        // A redirect would need another signature.
        .redirects = false,
        .headers = &.{
            .{ .name = "x-amz-content-sha256", .value = &digest },
            .{ .name = "x-amz-date", .value = &time },
        },
        .authorization = authorization,
    }, .{ .timeout = timeout, .max_body = max_body });
}

/// The `Authorization` header. Names are lowercase letters, digits and slashes, so nothing in the
/// path needs encoding.
fn sign(arena: Allocator, bucket: Bucket, method: []const u8, url: []const u8, digest: []const u8, time: *const [16]u8) ![]const u8 {
    const authority_start = (std.mem.find(u8, url, "://") orelse 0) + 3;
    const path_start = std.mem.findScalarPos(u8, url, authority_start, '/') orelse url.len;
    const signed_headers = "host;x-amz-content-sha256;x-amz-date";
    const request = try std.fmt.allocPrint(arena, "{s}\n{s}\n\nhost:{s}\nx-amz-content-sha256:{s}\nx-amz-date:{s}\n\n{s}\n{s}", .{
        method, url[path_start..], url[authority_start..path_start], digest, time, signed_headers, digest,
    });
    const scope = try std.fmt.allocPrint(arena, "{s}/{s}/s3/aws4_request", .{ time[0..8], bucket.region });
    const text = try std.fmt.allocPrint(arena, "AWS4-HMAC-SHA256\n{s}\n{s}\n{s}", .{ time, scope, hexDigest(request) });

    var key: [Hmac.mac_length]u8 = undefined;
    Hmac.create(&key, time[0..8], try std.mem.concat(arena, u8, &.{ "AWS4", bucket.secret_key }));
    for ([_][]const u8{ bucket.region, "s3", "aws4_request", text }) |part| {
        const last = key;
        Hmac.create(&key, part, &last);
    }
    return std.fmt.allocPrint(arena, "AWS4-HMAC-SHA256 Credential={s}/{s}, SignedHeaders={s}, Signature={s}", .{ bucket.access_key, scope, signed_headers, std.fmt.bytesToHex(key, .lower) });
}

fn hexDigest(bytes: []const u8) [64]u8 {
    var digest: [Sha256.digest_length]u8 = undefined;
    Sha256.hash(bytes, &digest, .{});
    return std.fmt.bytesToHex(digest, .lower);
}

/// `20130524T000000Z`
fn timestamp(seconds: i64) [16]u8 {
    const epoch: std.time.epoch.EpochSeconds = .{ .secs = @intCast(seconds) }; // the clock is past 1970
    const day = epoch.getEpochDay().calculateYearDay();
    const month = day.calculateMonthDay();
    const clock = epoch.getDaySeconds();
    var out: [16]u8 = undefined;
    _ = std.fmt.bufPrint(&out, "{d:0>4}{d:0>2}{d:0>2}T{d:0>2}{d:0>2}{d:0>2}Z", .{
        day.year, month.month.numeric(), month.day_index + 1, clock.getHoursIntoDay(), clock.getMinutesIntoHour(), clock.getSecondsIntoMinute(),
    }) catch unreachable; // exactly 16 bytes until the year 10000
    return out;
}

test "a signature is what another implementation makes of the same request" {
    var arena: std.heap.ArenaAllocator = .init(std.testing.allocator);
    defer arena.deinit();
    const time = timestamp(1_369_353_600);
    try std.testing.expectEqualStrings("20130524T000000Z", &time);
    const bucket: Bucket = .{ .endpoint = "http://127.0.0.1:3900", .name = "femme", .region = "garage", .access_key = "id", .secret_key = "secret" };
    try std.testing.expectEqualStrings(
        "AWS4-HMAC-SHA256 Credential=id/20130524/garage/s3/aws4_request, SignedHeaders=host;x-amz-content-sha256;x-amz-date, Signature=2094e684483875f98f1723b377b6b0d4fcb941ee1f1676a3ba775167ce496b7d",
        try sign(arena.allocator(), bucket, "PUT", "http://127.0.0.1:3900/femme/covers/0123", &hexDigest("hello"), &time),
    );
}
