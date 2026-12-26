//! Settings of the whole process.
const std = @import("std");

/// The standard format, but with the scope after the colon: log viewers know `info:` as a level, not `info(db):`.
pub fn log(comptime level: std.log.Level, comptime scope: @EnumLiteral(), comptime format: []const u8, args: anytype) void {
    const prefix = if (scope == .default) "" else "(" ++ @tagName(scope) ++ ") ";
    std.log.defaultLog(level, .default, prefix ++ format, args);
}

/// Where the system always uses huge pages, each thread's stack can take 2 MB for the few KB it needs.
pub fn avoidHugePages() void {
    if (@import("builtin").os.tag != .linux) return;
    const linux = std.os.linux;
    // An old kernel may refuse, which only costs memory.
    _ = linux.prctl(@backingInt(linux.PR.SET_THP_DISABLE), 1, 0, 0, 0);
}
