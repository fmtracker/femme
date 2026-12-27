//! Shared fixtures: a fresh database per test on the server named by TEST_DATABASE_URL.
const std = @import("std");
const pg = @import("pg");
const femme = @import("femme");

const io = std.testing.io;
const Allocator = std.mem.Allocator;

pub const TestDb = struct {
    allocator: Allocator,
    name: []const u8,
    url: []const u8,

    pub fn create(allocator: Allocator) !TestDb {
        const admin = std.testing.environ.getPosix("TEST_DATABASE_URL") orelse {
            std.debug.print("TEST_DATABASE_URL is not set; run through scripts/with-postgres.sh\n", .{});
            return error.MissingTestDatabaseUrl;
        };
        var random: [8]u8 = undefined;
        io.random(&random);
        const name = try std.fmt.allocPrint(allocator, "femme_t_{x}", .{&random});
        errdefer allocator.free(name);
        const slash = std.mem.findScalarLast(u8, admin, '/') orelse return error.InvalidTestDatabaseUrl;
        const url = try std.fmt.allocPrint(allocator, "{s}/{s}", .{ admin[0..slash], name });
        errdefer allocator.free(url);
        try adminExec(allocator, "create database {s}", name);
        return .{ .allocator = allocator, .name = name, .url = url };
    }

    /// Removes the database, disconnecting anyone still using it.
    pub fn drop(db: *const TestDb) !void {
        try adminExec(db.allocator, "drop database if exists {s} with (force)", db.name);
    }

    pub fn destroy(db: *TestDb) void {
        db.drop() catch |err| std.debug.print("could not drop {s}: {t}\n", .{ db.name, err });
        db.allocator.free(db.url);
        db.allocator.free(db.name);
    }

    pub fn pool(db: *const TestDb, size: u16) !*pg.Pool {
        return pg.Pool.initUri(io, db.allocator, try std.Uri.parse(db.url), .{ .size = size, .connect_on_init_count = 0 });
    }

    fn adminExec(allocator: Allocator, comptime format: []const u8, name: []const u8) !void {
        const admin = std.testing.environ.getPosix("TEST_DATABASE_URL").?;
        const conns = try pg.Pool.initUri(io, allocator, try std.Uri.parse(admin), .{ .size = 1, .connect_on_init_count = 0 });
        defer conns.deinit();
        // Database names cannot be parameters; this one is generated above.
        const sql = try std.fmt.allocPrint(allocator, format, .{name});
        defer allocator.free(sql);
        _ = try conns.exec(sql, .{});
    }
};

pub const Response = struct {
    status: u16,
    /// The raw response head.
    head: []const u8,
    body: []const u8,

    pub fn header(response: Response, name: []const u8) ?[]const u8 {
        var lines = std.mem.splitSequence(u8, response.head, "\r\n");
        _ = lines.next(); // status line
        while (lines.next()) |line| {
            const colon = std.mem.findScalar(u8, line, ':') orelse continue;
            if (std.ascii.eqlIgnoreCase(line[0..colon], name)) return std.mem.trim(u8, line[colon + 1 ..], " ");
        }
        return null;
    }
};

/// A migrated database and a real server on a free localhost port.
pub const TestApp = struct {
    allocator: Allocator,
    /// Owns every response.
    arena: std.heap.ArenaAllocator,
    db: TestDb,
    pool: *pg.Pool,
    app: femme.app.App,
    server: femme.app.Server,
    thread: std.Thread,
    client: std.http.Client,
    port: u16,

    /// Fields of `Config` a test may change.
    pub const Options = struct {
        cors_origin: ?[]const u8 = null,
        trust_proxy: bool = false,
        web_url: ?[]const u8 = null,
        public_url: ?[]const u8 = null,
        mb_mirror_url: ?[]const u8 = null,
        mb_public_url: []const u8 = "http://127.0.0.1:1",
        liebe_url: []const u8 = "http://127.0.0.1:1",
        caa_url: []const u8 = "http://127.0.0.1:1",
        anon_rate: u32 = 120,
        key_rate: u32 = 600,
        s3: ?femme.s3.Bucket = null,
        connections_key: ?femme.connections.Key = null,
        services: std.EnumArray(femme.connections.Service, femme.connections.Addresses) = femme.connections.addresses,
    };

    pub fn start(allocator: Allocator, options: Options) !*TestApp {
        const self = try allocator.create(TestApp);
        errdefer allocator.destroy(self);
        self.allocator = allocator;
        self.arena = .init(allocator);
        errdefer self.arena.deinit();
        self.db = try TestDb.create(allocator);
        errdefer self.db.destroy();
        self.pool = try self.db.pool(8);
        errdefer self.pool.deinit();
        try femme.db.migrate(self.pool, &femme.db.migrations);

        var config: femme.Config = .{
            .database_url = self.db.url,
            .listen = .{ .ip4 = .loopback(0) },
            .mb_min_interval_ms = 0,
        };
        inline for (@typeInfo(Options).@"struct".field_names) |name| @field(config, name) = @field(options, name);
        self.app = .init(io, allocator, self.pool, config);
        errdefer self.app.deinit();
        try femme.app.initServer(&self.server, &self.app);
        errdefer self.server.deinit();
        self.thread = try self.server.listenInNewThread();
        errdefer {
            self.server.stop();
            self.thread.join();
        }

        var address: std.os.linux.sockaddr.in = undefined;
        var length: std.os.linux.socklen_t = @sizeOf(std.os.linux.sockaddr.in);
        const listener = self.server._listener orelse return error.ServerNotListening;
        if (std.posix.system.getsockname(listener, @ptrCast(&address), &length) != 0) return error.ServerNotListening;
        self.port = std.mem.bigToNative(u16, address.port);
        self.client = .{ .io = io, .allocator = allocator };
        return self;
    }

    pub fn deinit(self: *TestApp) void {
        self.client.deinit();
        self.server.stop();
        self.thread.join();
        self.server.deinit();
        self.app.deinit();
        self.pool.deinit();
        self.db.destroy();
        self.arena.deinit();
        self.allocator.destroy(self);
    }

    /// Sends `body` as JSON with `Authorization: Bearer <token>` when a token is given.
    pub fn json(self: *TestApp, method: std.http.Method, path: []const u8, token: ?[]const u8, body: anytype) !Response {
        const arena = self.arena.allocator();
        const bytes: ?[]const u8 = if (@TypeOf(body) == @TypeOf(null)) null else try std.json.Stringify.valueAlloc(arena, body, .{});
        if (token) |t| return self.request(method, path, &.{.{ .name = "authorization", .value = try std.fmt.allocPrint(arena, "Bearer {s}", .{t}) }}, bytes);
        return self.request(method, path, &.{}, bytes);
    }

    pub const User = struct { id: i64, name: []const u8, token: []const u8 };

    /// A signed-in user created directly, skipping password hashing and the registration limit.
    pub fn user(self: *TestApp, name: []const u8) !User {
        const conn = try self.pool.acquire();
        defer self.pool.release(conn);
        var row = (try conn.row("insert into users (username, username_key, password_hash) values ($1, lower($1), 'unused') returning id", .{name})).?;
        const id = try row.get(i64, 0);
        try row.deinit();
        return .{ .id = id, .name = name, .token = try self.newToken(id, .session) };
    }

    pub fn newToken(self: *TestApp, user_id: i64, kind: femme.auth.TokenKind) ![]const u8 {
        const conn = try self.pool.acquire();
        defer self.pool.release(conn);
        const created = try femme.auth.createToken(&self.app, conn, user_id, kind, null);
        return self.arena.allocator().dupe(u8, &created.text);
    }

    /// The single integer a query returns.
    pub fn count(self: *TestApp, sql: []const u8) !i64 {
        var row = (try self.pool.row(sql, .{})).?;
        const value = try row.get(i64, 0);
        try row.deinit();
        return value;
    }

    pub fn parse(self: *TestApp, comptime T: type, response: Response) !T {
        return std.json.parseFromSliceLeaky(T, self.arena.allocator(), response.body, .{ .ignore_unknown_fields = true });
    }

    pub fn request(self: *TestApp, method: std.http.Method, path: []const u8, headers: []const std.http.Header, body: ?[]const u8) !Response {
        const arena = self.arena.allocator();
        const url = try std.fmt.allocPrint(arena, "http://127.0.0.1:{d}{s}", .{ self.port, path });
        var outgoing = try self.client.request(method, try std.Uri.parse(url), .{
            .redirect_behavior = .unhandled,
            .extra_headers = headers,
            .headers = .{ .accept_encoding = .omit },
            .keep_alive = false,
        });
        defer outgoing.deinit();
        // After a failed write the client would use the broken connection again.
        errdefer if (outgoing.connection) |connection| {
            connection.closing = true;
        };
        if (body) |bytes| {
            try outgoing.sendBodyComplete(try arena.dupe(u8, bytes));
        } else if (method.requestHasBody()) {
            try outgoing.sendBodyComplete(&.{});
        } else {
            try outgoing.sendBodiless();
        }
        var incoming = try outgoing.receiveHead(&.{});
        const head = try arena.dupe(u8, incoming.head.bytes);
        const status: u16 = @backingInt(incoming.head.status);
        // 204, 304 and HEAD responses have no body to wait for.
        if (status == 204 or status == 304 or method == .HEAD) return .{ .status = status, .head = head, .body = "" };
        const reader = incoming.reader(&.{});
        return .{ .status = status, .head = head, .body = try reader.allocRemaining(arena, .unlimited) };
    }
};

test "a test database exists until it is dropped" {
    var db = try TestDb.create(std.testing.allocator);
    defer db.destroy();

    const conns = try db.pool(1);
    defer conns.deinit();
    var row = (try conns.row("select current_database()", .{})).?;
    try std.testing.expectEqualStrings(db.name, try row.get([]const u8, 0));
    try row.deinit();

    try db.drop();
    try std.testing.expectError(error.PG, conns.exec("select 1", .{}));
}
