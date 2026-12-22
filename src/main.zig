const std = @import("std");
const lib = @import("femme");

pub fn main(init: std.process.Init) !void {
    var buf: [1024]u8 = undefined;
    var stdout: std.Io.File.Writer = .init(.stdout(), init.io, &buf);
    try lib.greeting(&stdout.interface, "femme");
    try stdout.interface.flush();
}
