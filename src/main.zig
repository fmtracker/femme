const std = @import("std");
const lib = @import("femme");

pub fn main(init: std.process.Init) !void {
    const args = try init.minimal.args.toSlice(init.arena.allocator());
    const command = lib.parseCommand(args[1..]) orelse {
        std.debug.print("usage: femme <serve|migrate|worker>\n", .{});
        std.process.exit(2);
    };
    switch (command) {
        .serve, .migrate, .worker => {},
    }
}
