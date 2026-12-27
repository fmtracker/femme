//! A stand-in for the HTTP services we call: canned answers, and a record of what was asked.
const std = @import("std");
const httpz = @import("httpz");

const io = std.testing.io;
const Allocator = std.mem.Allocator;

pub const Route = struct {
    /// Matches when the raw request target contains this.
    match: []const u8,
    status: u16 = 200,
    content_type: []const u8 = "application/json",
    body: []const u8 = "{}",
    /// How many requests this route answers before later routes take over.
    times: usize = std.math.maxInt(usize),
    delay_ms: u32 = 0,
    retry_after: ?[]const u8 = null,
};

pub const Seen = struct { target: []const u8, user_agent: []const u8, body: []const u8, at: std.Io.Timestamp };

/// The request handler. Separate from `Fake`, whose server type depends on it.
pub const State = struct {
    arena: std.heap.ArenaAllocator,
    mutex: std.Io.Mutex = .init,
    routes: std.ArrayList(Route) = .empty,
    requests: std.ArrayList(Seen) = .empty,

    pub fn handle(state: *State, req: *httpz.Request, res: *httpz.Response) void {
        const route = state.take(req) catch |err| {
            std.debug.print("fake upstream: {t}\n", .{err});
            res.status = 500;
            return;
        };
        if (route.delay_ms > 0) io.sleep(.fromMilliseconds(route.delay_ms), .awake) catch {};
        res.status = route.status;
        res.header("Content-Type", route.content_type);
        if (route.retry_after) |seconds| res.header("Retry-After", seconds);
        res.body = route.body;
    }

    fn take(state: *State, req: *httpz.Request) !Route {
        try state.mutex.lock(io);
        defer state.mutex.unlock(io);
        const arena = state.arena.allocator();
        try state.requests.append(arena, .{
            .target = try arena.dupe(u8, req.url.raw),
            .user_agent = try arena.dupe(u8, req.header("user-agent") orelse ""),
            .body = try arena.dupe(u8, req.body() orelse ""),
            .at = .now(io, .awake),
        });
        for (state.routes.items) |*route| {
            if (route.times == 0 or std.mem.find(u8, req.url.raw, route.match) == null) continue;
            route.times -= 1;
            return route.*;
        }
        return .{ .match = "", .status = 404 };
    }
};

pub const Fake = struct {
    state: State,
    server: httpz.Server(*State),
    thread: std.Thread,
    url: []const u8,

    pub fn start(allocator: Allocator, routes: []const Route) !*Fake {
        const fake = try allocator.create(Fake);
        errdefer allocator.destroy(fake);
        fake.state = .{ .arena = .init(allocator) };
        errdefer fake.state.arena.deinit();
        try fake.state.routes.appendSlice(fake.state.arena.allocator(), routes);
        fake.server = try .init(io, allocator, .{ .address = .{ .ip = .{ .ip4 = .loopback(0) } } }, &fake.state);
        errdefer fake.server.deinit();
        fake.thread = try fake.server.listenInNewThread();

        var address: std.os.linux.sockaddr.in = undefined;
        var length: std.os.linux.socklen_t = @sizeOf(std.os.linux.sockaddr.in);
        if (std.posix.system.getsockname(fake.server._listener.?, @ptrCast(&address), &length) != 0) return error.ServerNotListening;
        fake.url = try std.fmt.allocPrint(fake.state.arena.allocator(), "http://127.0.0.1:{d}", .{std.mem.bigToNative(u16, address.port)});
        return fake;
    }

    pub fn deinit(fake: *Fake) void {
        const allocator = fake.state.arena.child_allocator;
        fake.server.stop();
        fake.thread.join();
        fake.server.deinit();
        fake.state.arena.deinit();
        allocator.destroy(fake);
    }

    pub fn requests(fake: *Fake) []const Seen {
        return fake.state.requests.items;
    }

    /// How many requests contained `match`.
    pub fn count(fake: *Fake, match: []const u8) !usize {
        try fake.state.mutex.lock(io);
        defer fake.state.mutex.unlock(io);
        var found: usize = 0;
        for (fake.state.requests.items) |seen| {
            if (std.mem.find(u8, seen.target, match) != null) found += 1;
        }
        return found;
    }
};
