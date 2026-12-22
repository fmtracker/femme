//! fmtracker's api
const std = @import("std");
pub const httpz = @import("httpz");
pub const pg = @import("pg");

pub const Command = enum { serve, migrate, worker };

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
