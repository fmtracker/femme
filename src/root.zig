//! fmtracker's api
const std = @import("std");
pub const httpz = @import("httpz");
pub const pg = @import("pg");
pub const Config = @import("config.zig").Config;
pub const process = @import("process.zig");
pub const db = @import("db/db.zig");
pub const app = @import("app.zig");
pub const auth = @import("auth.zig");
pub const catalog = @import("catalog.zig");
pub const scrobbles = @import("scrobbles.zig");
pub const stats = @import("stats.zig");
pub const musicbrainz = @import("musicbrainz.zig");
pub const enrich = @import("enrich.zig");
pub const worker = @import("worker.zig");
pub const taste = @import("taste.zig");
pub const art = @import("art.zig");
pub const covers = @import("covers.zig");
pub const objects = @import("objects.zig");
pub const s3 = @import("s3.zig");
pub const profiles = @import("profiles.zig");
pub const corrections = @import("corrections.zig");
pub const redirects = @import("redirects.zig");
pub const search = @import("search.zig");
pub const imports = @import("imports.zig");
pub const live = @import("live.zig");
pub const connections = @import("connections.zig");
pub const settings = @import("settings.zig");

pub const Command = union(enum) { serve, migrate, worker, split: i64, admin: []const u8 };

/// Runs one command to completion; `serve` and `worker` only return on failure.
pub fn run(command: Command, io: std.Io, gpa: std.mem.Allocator, config: Config) !void {
    const conns = try pg.Pool.initUri(io, gpa, try std.Uri.parse(config.database_url), .{
        // The worker holds one connection for its lock and works on another.
        .size = if (command == .serve) config.db_pool else 2,
    });
    defer conns.deinit();
    switch (command) {
        .migrate => try db.migrate(conns, &db.migrations),
        .split => |id| {
            try db.checkSchema(conns, &db.migrations);
            const conn = try conns.acquire();
            defer conns.release(conn);
            var arena: std.heap.ArenaAllocator = .init(gpa);
            defer arena.deinit();
            if (!try redirects.split(conn, arena.allocator(), id)) return error.NotJoined;
            std.log.info("artist {d} is on its own again", .{id});
        },
        .admin => |name| {
            try db.checkSchema(conns, &db.migrations);
            // Also the way back when every owner is suspended.
            if (try conns.exec("update users set role = 'owner', is_private = coalesce(private_before, is_private), suspended_at = null, suspended_reason = null, private_before = null where username_key = lower($1)", .{name}) != 1) return error.NoSuchUser;
            std.log.info("{s} is an admin", .{name});
        },
        .serve => {
            try db.checkSchema(conns, &db.migrations);
            var state: app.App = .init(io, gpa, conns, config);
            defer state.deinit();
            var server: app.Server = undefined;
            // Before the first request, which must not find a switch in the wrong place.
            try state.settings.read(&state);
            try app.initServer(&server, &state);
            defer server.deinit();
            std.log.info("listening on {f}", .{config.listen});
            try server.listen();
        },
        .worker => {
            try db.checkSchema(conns, &db.migrations);
            var state: app.App = .init(io, gpa, conns, config);
            defer state.deinit();
            try state.settings.read(&state);
            try worker.run(&state, .{});
        },
    }
}

/// `args` is argv without the program name: one command name, with an artist id for `split` and a
/// username for `admin`; or null.
pub fn parseCommand(args: []const [:0]const u8) ?Command {
    if (args.len == 2 and std.mem.eql(u8, args[0], "split")) return .{ .split = std.fmt.parseInt(i64, args[1], 10) catch return null };
    if (args.len == 2 and std.mem.eql(u8, args[0], "admin")) return if (auth.validUsername(args[1])) .{ .admin = args[1] } else null;
    if (args.len != 1) return null;
    inline for (.{ Command.serve, Command.migrate, Command.worker }) |command| if (std.mem.eql(u8, args[0], @tagName(command))) return command;
    return null;
}

test "parseCommand accepts exactly one known command" {
    try std.testing.expectEqual(Command.serve, parseCommand(&.{"serve"}));
    try std.testing.expectEqual(Command.migrate, parseCommand(&.{"migrate"}));
    try std.testing.expectEqual(Command.worker, parseCommand(&.{"worker"}));
    try std.testing.expectEqual(Command{ .split = 12 }, parseCommand(&.{ "split", "12" }));
    try std.testing.expectEqualStrings("ada", parseCommand(&.{ "admin", "ada" }).?.admin);
    for ([_][]const [:0]const u8{ &.{"split"}, &.{ "split", "x" }, &.{ "serve", "12" }, &.{"admin"}, &.{ "admin", "no spaces" } }) |args| try std.testing.expectEqual(null, parseCommand(args));
    try std.testing.expectEqual(null, parseCommand(&.{}));
    try std.testing.expectEqual(null, parseCommand(&.{"Serve"}));
    try std.testing.expectEqual(null, parseCommand(&.{ "serve", "migrate" }));
}

test {
    _ = Config;
    _ = db;
    _ = app;
    _ = auth;
    _ = catalog;
    _ = scrobbles;
    _ = stats;
    _ = musicbrainz;
    _ = enrich;
    _ = worker;
    _ = taste;
    _ = art;
    _ = profiles;
    _ = s3;
    _ = imports;
    _ = settings;
}
