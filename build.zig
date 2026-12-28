const std = @import("std");
const manifest = @import("build.zig.zon");

pub fn build(b: *std.Build) void {
    const target = b.standardTargetOptions(.{});
    const optimize = b.standardOptimizeOption(.{});

    const mod = b.addModule("femme", .{
        .root_source_file = b.path("src/root.zig"),
        .target = target,
        .optimize = optimize,
    });
    const httpz = b.dependency("httpz", .{ .target = target, .optimize = optimize }).module("httpz");
    const pg = b.dependency("pg", .{ .target = target, .optimize = optimize }).module("pg");
    mod.addImport("httpz", httpz);
    mod.addImport("pg", pg);
    const options = b.addOptions();
    options.addOption([]const u8, "version", manifest.version);
    mod.addOptions("build_options", options);
    mod.addAnonymousImport("openapi.yaml", .{ .root_source_file = b.path("openapi/openapi.yaml") });

    const exe = b.addExecutable(.{
        .name = "femme",
        .root_module = b.createModule(.{
            .root_source_file = b.path("src/main.zig"),
            .target = target,
            .optimize = optimize,
            .imports = &.{.{ .name = "femme", .module = mod }},
        }),
    });
    b.installArtifact(exe);

    const run_cmd = b.addRunArtifact(exe);
    run_cmd.step.dependOn(b.getInstallStep());
    run_cmd.addPassthruArgs();
    b.step("run", "Run the app").dependOn(&run_cmd.step);

    const test_step = b.step("test", "Run tests (needs TEST_DATABASE_URL, see scripts/with-postgres.sh)");
    const filters = b.option([]const []const u8, "test-filter", "Run only tests with this in their name") orelse &.{};
    // Compile-only step: ZLS runs it on save for diagnostics, `check fast` runs it as the quick gate.
    const check_step = b.step("check", "Compile without installing or running");
    check_step.dependOn(&exe.step);

    // The slowest files are programs of their own, so they run beside the rest.
    const test_roots: []const []const u8 = b.option([]const []const u8, "test-root", "Integration tests to compile, such as oauth_test (default: all)") orelse
        &.{ "root", "accounts_test", "history_test", "live_test" };
    const test_modules = b.allocator.alloc(*std.Build.Module, 2 + test_roots.len) catch @panic("OOM");
    test_modules[0..2].* = .{ mod, exe.root_module };
    for (test_roots, test_modules[2..]) |name, *module| {
        module.* = b.createModule(.{
            .root_source_file = b.path(b.fmt("tests/{s}.zig", .{name})),
            .target = target,
            .optimize = optimize,
            .imports = &.{
                .{ .name = "femme", .module = mod },
                .{ .name = "httpz", .module = httpz },
                .{ .name = "pg", .module = pg },
            },
        });
    }

    for (test_modules) |module| {
        const tests = b.addTest(.{ .root_module = module, .filters = filters });
        check_step.dependOn(&tests.step);
        const run_tests = b.addRunArtifact(tests);
        // The database is an input the build graph cannot see, so never reuse a result.
        run_tests.has_side_effects = true;
        test_step.dependOn(&run_tests.step);
    }
}
