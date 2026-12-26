//! Images in a bucket. The stand-in checks what a real service would, except the signature itself,
//! which `s3.zig` compares with another implementation.
const std = @import("std");
const femme = @import("femme");
const httpz = femme.httpz;
const harness = @import("harness.zig");

const io = std.testing.io;
const TestApp = harness.TestApp;
const allocator = std.testing.allocator;
const expect = std.testing.expect;
const expectEqual = std.testing.expectEqual;
const expectString = std.testing.expectEqualStrings;

const png = "\x89PNG\r\n\x1a\n-pixels";
const jpeg = "\xff\xd8\xff-pixels";

const Bucket = struct {
    arena: std.heap.ArenaAllocator = .init(allocator),
    mutex: std.Io.Mutex = .init,
    objects: std.StringArrayHashMapUnmanaged([]const u8) = .empty,
    down: bool = false,

    pub fn handle(bucket: *Bucket, req: *httpz.Request, res: *httpz.Response) void {
        bucket.answer(req, res) catch {
            res.status = 500;
        };
    }

    fn answer(bucket: *Bucket, req: *httpz.Request, res: *httpz.Response) !void {
        try bucket.mutex.lock(io);
        defer bucket.mutex.unlock(io);
        if (bucket.down) {
            res.status = 503;
            return;
        }
        const body = req.body() orelse "";
        const digest = std.fmt.bytesToHex(femme.objects.digestOf(body), .lower);
        const authorization = req.header("authorization") orelse "";
        const name = std.mem.cutPrefix(u8, req.url.path, "/images/");
        if (name == null or !std.mem.startsWith(u8, authorization, "AWS4-HMAC-SHA256 Credential=id/") or !std.mem.eql(u8, &digest, req.header("x-amz-content-sha256") orelse "")) {
            res.status = 403;
            return;
        }
        const arena = bucket.arena.allocator();
        switch (req.method) {
            .PUT => try bucket.objects.put(arena, try arena.dupe(u8, name.?), try arena.dupe(u8, body)),
            .GET => res.body = bucket.objects.get(name.?) orelse {
                res.status = 404;
                return;
            },
            .DELETE => {
                _ = bucket.objects.swapRemove(name.?);
                res.status = 204;
            },
            else => res.status = 405,
        }
    }
};

const Service = struct {
    bucket: Bucket = .{},
    server: httpz.Server(*Bucket) = undefined,
    thread: std.Thread = undefined,
    config: femme.s3.Bucket = undefined,

    fn start(service: *Service) !void {
        service.server = try .init(io, allocator, .{ .address = .{ .ip = .{ .ip4 = .loopback(0) } }, .request = .{ .max_body_size = 4 * 1024 * 1024 } }, &service.bucket);
        service.thread = try service.server.listenInNewThread();
        var address: std.os.linux.sockaddr.in = undefined;
        var length: std.os.linux.socklen_t = @sizeOf(std.os.linux.sockaddr.in);
        if (std.posix.system.getsockname(service.server._listener.?, @ptrCast(&address), &length) != 0) return error.ServerNotListening;
        const endpoint = try std.fmt.allocPrint(service.bucket.arena.allocator(), "http://127.0.0.1:{d}", .{std.mem.bigToNative(u16, address.port)});
        service.config = .{ .endpoint = endpoint, .name = "images", .access_key = "id", .secret_key = "secret" };
    }

    fn stop(service: *Service) void {
        service.server.stop();
        service.thread.join();
        service.server.deinit();
        service.bucket.arena.deinit();
    }
};

fn put(t: *TestApp, path: []const u8, token: []const u8, image: []const u8) !u16 {
    const bearer = try std.fmt.allocPrint(t.arena.allocator(), "Bearer {s}", .{token});
    return (try t.request(.PUT, path, &.{.{ .name = "authorization", .value = bearer }}, image)).status;
}

fn avatar(t: *TestApp) ![]const u8 {
    return (try t.parse(struct { avatar: ?[]const u8 }, try t.json(.GET, "/v1/users/ada", null, null))).avatar.?;
}

fn cover(t: *TestApp) ![]const u8 {
    const History = struct { scrobbles: []const struct { cover: ?[]const u8 } };
    return (try t.parse(History, try t.json(.GET, "/v1/users/ada/scrobbles", null, null))).scrobbles[0].cover.?;
}

fn play(t: *TestApp, token: []const u8) !void {
    try expectEqual(200, (try t.json(.POST, "/v1/scrobbles", token, .{ .scrobbles = .{.{ .artist = "A", .title = "T", .listened_at = 1_700_000_000 }} })).status);
}

fn tidy(t: *TestApp, tidier: *femme.objects.Tidier) !void {
    while (try tidier.tick(&t.app, t.arena.allocator())) {}
}

test "images go to the bucket, and are served, replaced and deleted there" {
    var service: Service = .{};
    try service.start();
    defer service.stop();
    const t = try TestApp.start(allocator, .{ .s3 = service.config });
    defer t.deinit();
    const user = try t.user("ada");
    const stored = &service.bucket.objects;
    try play(t, user.token);
    try expectEqual(204, try put(t, "/v1/me/avatar", user.token, png));
    try expectEqual(204, try put(t, "/v1/me/covers/1", user.token, jpeg));
    try expectEqual(2, stored.count());
    try expectEqual(0, try t.count("select count(image) from (select image from covers union all select image from profile_images) i"));
    try expectEqual(0, try t.count("select count(*) from unused_objects"));

    const shown = try t.request(.GET, try avatar(t), &.{}, null);
    try expectString(png, shown.body);
    try expectString("image/png", shown.header("content-type").?);
    try expectString(jpeg, (try t.request(.GET, try cover(t), &.{}, null)).body);
    const exported = (try t.json(.GET, "/v1/me/export", user.token, null)).body;
    const encoder = std.base64.standard.Encoder;
    for ([_][]const u8{ png, jpeg }) |image| try expect(std.mem.find(u8, exported, encoder.encode(try t.arena.allocator().alloc(u8, encoder.calcSize(image.len)), image)) != null);

    // The same image is not sent again; another one replaces it.
    const first = try avatar(t);
    try expectEqual(204, try put(t, "/v1/me/avatar", user.token, png));
    try expectString(first, try avatar(t));
    try expectEqual(204, try put(t, "/v1/me/avatar", user.token, jpeg));
    var tidier: femme.objects.Tidier = .{};
    try tidy(t, &tidier);
    try expectEqual(2, stored.count());
    try expectString(jpeg, (try t.request(.GET, try avatar(t), &.{}, null)).body);

    // Deleting the account goes through no code of ours that knows of images.
    _ = try t.pool.exec("delete from users", .{});
    try tidy(t, &tidier);
    try expectEqual(0, stored.count());
    try expectEqual(0, try t.count("select count(*) from unused_objects"));
}

test "the worker moves images from the database to a new bucket" {
    var service: Service = .{};
    try service.start();
    defer service.stop();
    const t = try TestApp.start(allocator, .{});
    defer t.deinit();
    const user = try t.user("ada");
    try play(t, user.token);
    try expectEqual(204, try put(t, "/v1/me/avatar", user.token, png));
    try expectEqual(204, try put(t, "/v1/me/covers/1", user.token, jpeg));
    const paths = [_][]const u8{ try avatar(t), try cover(t) };

    t.app.config.s3 = service.config;
    var tidier: femme.objects.Tidier = .{};
    try tidy(t, &tidier);
    try expectEqual(2, service.bucket.objects.count());
    try expectEqual(0, try t.count("select count(image) from (select image from covers union all select image from profile_images) i"));
    try expectString(png, (try t.request(.GET, paths[0], &.{}, null)).body);
    try expectString(jpeg, (try t.request(.GET, paths[1], &.{}, null)).body);
}

test "while the bucket is down nothing is lost, and what was half stored goes later" {
    var service: Service = .{};
    try service.start();
    defer service.stop();
    const t = try TestApp.start(allocator, .{ .s3 = service.config });
    defer t.deinit();
    const user = try t.user("ada");
    try expectEqual(204, try put(t, "/v1/me/avatar", user.token, png));
    const before = try avatar(t);

    service.bucket.down = true;
    try expectEqual(500, try put(t, "/v1/me/avatar", user.token, jpeg));
    try expectEqual(500, (try t.request(.GET, before, &.{}, null)).status);
    const sent = try t.json(.POST, "/v1/scrobbles", user.token, .{ .scrobbles = .{.{ .artist = "A", .title = "T", .listened_at = 1_700_000_000, .cover = "/9j/LXBpeGVscw==" }} });
    try expectEqual(200, sent.status);
    try expectEqual(1, (try t.parse(struct { covers_refused: u32 }, sent)).covers_refused);

    service.bucket.down = false;
    try expectString(before, try avatar(t));
    try expectString(png, (try t.request(.GET, before, &.{}, null)).body);
    try expectEqual(2, try t.count("select count(*) from unused_objects where delete_after > now()"));
    _ = try t.pool.exec("update unused_objects set delete_after = now()", .{});
    var tidier: femme.objects.Tidier = .{};
    try tidy(t, &tidier);
    try expectEqual(0, try t.count("select count(*) from unused_objects"));
    try expectEqual(1, service.bucket.objects.count());
}
