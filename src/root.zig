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
pub const corrections = @import("corrections.zig");
pub const imports = @import("imports.zig");
pub const live = @import("live.zig");

pub const Command = enum { serve, migrate, worker };

/// Runs one command to completion; `serve` and `worker` only return on failure.
pub fn run(command: Command, io: std.Io, gpa: std.mem.Allocator, config: Config) !void {
    const conns = try pg.Pool.initUri(io, gpa, try std.Uri.parse(config.database_url), .{
        // The worker holds one connection for its lock and works on another.
        .size = if (command == .serve) config.db_pool else 2,
    });
    defer conns.deinit();
    switch (command) {
        .migrate => try db.migrate(conns, &db.migrations),
        .serve => {
            try db.checkSchema(conns, &db.migrations);
            var state: app.App = .init(io, gpa, conns, config);
            defer state.deinit();
            var server: app.Server = undefined;
            try app.initServer(&server, &state);
            defer server.deinit();
            std.log.info("listening on {f}", .{config.listen});
            try server.listen();
        },
        .worker => {
            try db.checkSchema(conns, &db.migrations);
            var state: app.App = .init(io, gpa, conns, config);
            defer state.deinit();
            try worker.run(&state, .{});
        },
    }
}

/// `args` is argv without the program name: exactly one command name, or null.
pub fn parseCommand(args: []const [:0]const u8) ?Command {
    if (args.len != 1) return null;
    return std.meta.stringToEnum(Command, args[0]);
}

test "parseCommand accepts exactly one known command" {
    try std.testing.expectEqual(Command.serve, parseCommand(&.{"serve"}));
    try std.testing.expectEqual(Command.migrate, parseCommand(&.{"migrate"}));
    try std.testing.expectEqual(Command.worker, parseCommand(&.{"worker"}));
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
    _ = imports;
}
