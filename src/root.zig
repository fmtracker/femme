//! fmtracker's api
const std = @import("std");

pub fn greeting(writer: *std.Io.Writer, name: []const u8) std.Io.Writer.Error!void {
    try writer.print("hello, {s}\n", .{name});
}

test "greeting names its target" {
    var buf: [32]u8 = undefined;
    var writer: std.Io.Writer = .fixed(&buf);
    try greeting(&writer, "zig");
    try std.testing.expectEqualStrings("hello, zig\n", writer.buffered());
}
