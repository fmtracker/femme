const std = @import("std");
const lib = @import("femme");

pub const std_options: std.Options = .{ .logFn = lib.process.log };

pub fn main(init: std.process.Init) !void {
    lib.process.avoidHugePages();
    const args = try init.minimal.args.toSlice(init.arena.allocator());
    const command = lib.parseCommand(args[1..]) orelse {
        std.debug.print("usage: femme <serve|migrate|worker|split ARTIST_ID|admin USERNAME>\n", .{});
        std.process.exit(2);
    };
    const config = lib.Config.fromEnv(init.environ_map) catch |err| {
        std.debug.print("configuration error: {t}\n", .{err});
        std.process.exit(2);
    };
    try lib.run(command, init.io, init.gpa, config);
}
