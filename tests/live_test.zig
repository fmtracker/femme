const std = @import("std");
const femme = @import("femme");
const harness = @import("harness.zig");

const TestApp = harness.TestApp;
const system = std.posix.system;
const allocator = std.testing.allocator;
const io = std.testing.io;
const expect = std.testing.expect;
const expectEqual = std.testing.expectEqual;
const expectString = std.testing.expectEqualStrings;

/// Reads a stream as it comes, which the HTTP client of the other tests cannot.
const Watcher = struct {
    stream: std.Io.net.Stream,
    buffer: [16 * 1024]u8 = undefined,
    start: usize = 0,
    end: usize = 0,

    fn open(t: *TestApp, user: []const u8, token: ?[]const u8) !Watcher {
        const address: std.Io.net.IpAddress = .{ .ip4 = .loopback(t.port) };
        const watcher: Watcher = .{ .stream = try address.connect(io, .{ .mode = .stream }) };
        const authorization = if (token) |text| try std.fmt.allocPrint(t.arena.allocator(), "Authorization: Bearer {s}\r\n", .{text}) else "";
        const request = try std.fmt.allocPrint(t.arena.allocator(), "GET /v1/users/{s}/now-playing HTTP/1.1\r\nHost: x\r\n{s}\r\n", .{ user, authorization });
        try expectEqual(@as(isize, @intCast(request.len)), @as(isize, @intCast(system.sendto(watcher.stream.socket.handle, request.ptr, request.len, system.MSG.NOSIGNAL, null, 0))));
        return watcher;
    }

    fn close(watcher: *Watcher) void {
        watcher.stream.close(io);
    }

    /// The next text up to an empty line, null once the server closed the stream.
    fn next(watcher: *Watcher, separator: []const u8) !?[]const u8 {
        while (true) {
            const waiting = watcher.buffer[watcher.start..watcher.end];
            if (std.mem.find(u8, waiting, separator)) |length| {
                watcher.start += length + separator.len;
                return waiting[0..length];
            }
            var fds = [_]std.posix.pollfd{.{ .fd = watcher.stream.socket.handle, .events = std.posix.POLL.IN, .revents = 0 }};
            if (try std.posix.poll(&fds, 10_000) == 0) return error.NothingCame;
            const read = try std.posix.read(watcher.stream.socket.handle, watcher.buffer[watcher.end..]);
            if (read == 0) return null;
            watcher.end += read;
        }
    }

    fn status(watcher: *Watcher) !u16 {
        const head = (try watcher.next("\r\n\r\n")).?;
        const code = try std.fmt.parseInt(u16, head[9..12], 10);
        if (code == 200) try expect(std.ascii.findIgnoreCase(head, "content-type: text/event-stream") != null);
        return code;
    }

    /// The title of the next event, or "nothing".
    fn playing(watcher: *Watcher, t: *TestApp) ![]const u8 {
        const prefix = "event: now_playing\ndata: ";
        const text = (try watcher.next("\n\n")) orelse return error.StreamEnded;
        try expect(std.mem.startsWith(u8, text, prefix));
        const Data = struct { track: struct { title: []const u8 } };
        const data = try std.json.parseFromSliceLeaky(?Data, t.arena.allocator(), text[prefix.len..], .{ .ignore_unknown_fields = true, .allocate = .alloc_always });
        return if (data) |found| found.track.title else "nothing";
    }
};

fn play(t: *TestApp, user: TestApp.User, title: []const u8) !void {
    try expectEqual(204, (try t.json(.PUT, "/v1/now-playing", user.token, .{ .artist = "A B", .title = title })).status);
}

test "a stream tells what one user plays, and each change once" {
    const t = try TestApp.start(allocator, .{});
    defer t.deinit();
    const ada = try t.user("ada");
    const ben = try t.user("ben");
    try play(t, ben, "Other");
    var watcher = try Watcher.open(t, "ada", null);
    defer watcher.close();
    var other = try Watcher.open(t, "BEN", null);
    defer other.close();
    try expectEqual(200, try watcher.status());
    try expectString("nothing", try watcher.playing(t));
    try expectEqual(200, try other.status());
    try expectString("Other", try other.playing(t));

    try play(t, ada, "One");
    try expectString("One", try watcher.playing(t));
    try expectEqual(201, (try t.json(.POST, "/v1/me/corrections", ada.token, .{ .kind = "tracks", .from = .{ .artist = "A B", .title = "One" }, .to = .{ .artist = "A B", .title = "Two" } })).status);
    try expectString("Two", try watcher.playing(t));
    // No request announces that a track ran out.
    _ = try t.pool.exec("update now_playing set expires_at = now() where user_id = $1", .{ada.id});
    try expectString("nothing", try watcher.playing(t));

    // The other stream had none of it.
    try expectEqual(204, (try t.json(.DELETE, "/v1/now-playing", ben.token, null)).status);
    try expectString("nothing", try other.playing(t));
}

test "a stream ends for everyone who may no longer see the user" {
    const t = try TestApp.start(allocator, .{});
    defer t.deinit();
    const user = try t.user("cleo");
    const other = try t.user("dan");
    var public = try Watcher.open(t, "cleo", other.token);
    defer public.close();
    var own = try Watcher.open(t, "cleo", user.token);
    defer own.close();
    for ([_]*Watcher{ &public, &own }) |watcher| {
        try expectEqual(200, try watcher.status());
        try expectString("nothing", try watcher.playing(t));
    }
    try expectEqual(200, (try t.json(.PATCH, "/v1/me", user.token, .{ .is_private = true })).status);
    try expectEqual(null, try public.next("\n\n"));
    for ([_]?[]const u8{ null, other.token }) |token| {
        var refused = try Watcher.open(t, "cleo", token);
        defer refused.close();
        try expectEqual(404, try refused.status());
    }

    try play(t, user, "Secret");
    try expectString("Secret", try own.playing(t));
    try expectEqual(204, (try t.json(.POST, "/v1/auth/logout", user.token, null)).status);
    try expectEqual(null, try own.next("\n\n"));
}

test "what someone hides is seen by nobody else, on any way to read it" {
    const t = try TestApp.start(allocator, .{});
    defer t.deinit();
    const user = try t.user("gil");
    const other = try t.user("hal");
    try expectEqual(204, (try t.json(.PUT, "/v1/me/following/gil", other.token, null)).status);
    var public = try Watcher.open(t, "gil", other.token);
    defer public.close();
    var own = try Watcher.open(t, "gil", user.token);
    defer own.close();
    for ([_]*Watcher{ &public, &own }) |watcher| {
        try expectEqual(200, try watcher.status());
        try expectString("nothing", try watcher.playing(t));
    }
    try play(t, user, "One");
    for ([_]*Watcher{ &public, &own }) |watcher| try expectString("One", try watcher.playing(t));

    try expectEqual(200, (try t.json(.PATCH, "/v1/me", user.token, .{ .widget = .{ .visibility = "me" } })).status);
    try expectString("nothing", try public.playing(t));
    try play(t, user, "Secret");
    try expectString("Secret", try own.playing(t));
    const paths = [_][]const u8{ "/v1/users/gil", "/v1/me/following/activity", "/2.0/?method=user.getrecenttracks&user=gil&api_key=x&format=json" };
    for (paths) |path| {
        const answer = try t.json(.GET, path, other.token, null);
        try expectEqual(200, answer.status);
        try expect(std.mem.find(u8, answer.body, "Secret") == null);
    }
    try expect(std.mem.find(u8, (try t.json(.GET, "/v1/users/gil", user.token, null)).body, "Secret") != null);
    var late = try Watcher.open(t, "gil", null);
    defer late.close();
    try expectEqual(200, try late.status());
    try expectString("nothing", try late.playing(t));

    try expectEqual(200, (try t.json(.PATCH, "/v1/me", user.token, .{ .widget = .{ .visibility = "everyone" } })).status);
    for ([_]*Watcher{ &public, &late }) |watcher| try expectString("Secret", try watcher.playing(t));
}

test "a stream stays open while the database fails, and goes on after" {
    const t = try TestApp.start(allocator, .{});
    defer t.deinit();
    t.app.live.beat = .fromSeconds(1);
    const user = try t.user("fay");
    var watcher = try Watcher.open(t, "fay", null);
    defer watcher.close();
    try expectEqual(200, try watcher.status());
    try expectString("nothing", try watcher.playing(t));

    try play(t, user, "One");
    _ = try t.pool.exec("alter table now_playing rename to gone", .{});
    // The change may have been seen just before the table went.
    var comments: usize = 0;
    while (comments < 3) {
        if (std.mem.eql(u8, (try watcher.next("\n\n")).?, ":")) comments += 1;
    }
    _ = try t.pool.exec("alter table gone rename to now_playing", .{});
    try play(t, user, "Two");
    while (true) {
        const text = (try watcher.next("\n\n")).?;
        if (std.mem.find(u8, text, "Two") != null) break;
    }
}

test "one address holds a limited number of streams, and a closed one frees its place" {
    const t = try TestApp.start(allocator, .{});
    defer t.deinit();
    _ = try t.user("eve");
    var watchers: [femme.live.max_per_address]Watcher = undefined;
    var open: usize = 0;
    defer for (watchers[0..open]) |*watcher| watcher.close();
    for (&watchers) |*watcher| {
        watcher.* = try Watcher.open(t, "eve", null);
        open += 1;
        try expectEqual(200, try watcher.status());
    }
    {
        var refused = try Watcher.open(t, "eve", null);
        defer refused.close();
        try expectEqual(429, try refused.status());
    }
    open -= 1;
    watchers[open].close();
    for (0..50) |_| {
        var again = try Watcher.open(t, "eve", null);
        defer again.close();
        if (try again.status() == 200) return;
        try io.sleep(.fromMilliseconds(100), .awake);
    }
    return error.PlaceNotFreed;
}
