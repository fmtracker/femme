const std = @import("std");
const femme = @import("femme");
const harness = @import("harness.zig");

const TestApp = harness.TestApp;
const Submission = femme.scrobbles.Submission;
const allocator = std.testing.allocator;
const expectEqual = std.testing.expectEqual;

fn resolve(t: *TestApp, item: Submission) !femme.catalog.Resolved {
    const conn = try t.pool.acquire();
    defer t.pool.release(conn);
    return femme.catalog.resolve(conn, item);
}

fn textKey(t: *TestApp, function: []const u8, input: []const u8) ![]const u8 {
    const sql = try std.fmt.allocPrint(t.arena.allocator(), "select {s}($1)", .{function});
    var row = (try t.pool.row(sql, .{input})).?;
    const key = try t.arena.allocator().dupe(u8, try row.get([]const u8, 0));
    try row.deinit();
    return key;
}

test "keys ignore case, spacing and Unicode form" {
    const t = try TestApp.start(allocator, .{});
    defer t.deinit();

    try std.testing.expectEqualStrings("björk", try textKey(t, "text_key", "  BJÖRK "));
    try std.testing.expectEqualStrings("sigur rós", try textKey(t, "text_key", "Sigur \t  Ro\u{301}s"));
    try std.testing.expectEqualStrings("acdc", try textKey(t, "match_key", "AC/DC"));
    try std.testing.expectEqualStrings("!!!", try textKey(t, "match_key", "!!!"));
}

test "composed and decomposed spellings are one artist" {
    const t = try TestApp.start(allocator, .{});
    defer t.deinit();

    const composed = try resolve(t, .{ .artist = "Bj\u{f6}rk", .title = "Joga", .listened_at = 0 });
    const decomposed = try resolve(t, .{ .artist = "Bjo\u{308}rk", .title = "JOGA", .listened_at = 0 });
    try expectEqual(composed.track_id, decomposed.track_id);
    try expectEqual(1, try t.count("select count(*) from artists"));
}

test "one title by two artists is two tracks, and albums belong to the album artist" {
    const t = try TestApp.start(allocator, .{});
    defer t.deinit();

    const first = try resolve(t, .{ .artist = "A", .title = "Home", .album = "Mix", .album_artist = "Various", .listened_at = 0 });
    const second = try resolve(t, .{ .artist = "B", .title = "Home", .album = "Mix", .album_artist = "Various", .listened_at = 0 });
    try std.testing.expect(first.track_id != second.track_id);
    try expectEqual(first.album_id.?, second.album_id.?);
    try expectEqual(null, (try resolve(t, .{ .artist = "A", .title = "Home", .listened_at = 0 })).album_id);
    try expectEqual(1, try t.count("select count(*) from albums al join artists a on a.id = al.artist_id where a.name = 'Various'"));
}

test "a duration and MBID fill in once and are never overwritten" {
    const t = try TestApp.start(allocator, .{});
    defer t.deinit();

    _ = try resolve(t, .{ .artist = "A", .title = "T", .listened_at = 0 });
    _ = try resolve(t, .{ .artist = "A", .title = "T", .listened_at = 0, .duration_ms = 1000, .recording_mbid = "0c2d646a-83c2-4a46-adb0-3f89e9670768" });
    _ = try resolve(t, .{ .artist = "A", .title = "T", .listened_at = 0, .duration_ms = 2000 });
    try expectEqual(1, try t.count("select count(*) from tracks where duration_ms = 1000 and mbid = '0c2d646a-83c2-4a46-adb0-3f89e9670768'"));
}

test "eight concurrent resolves of one new track give one row" {
    const t = try TestApp.start(allocator, .{});
    defer t.deinit();

    var futures: [8]std.Io.Future(@typeInfo(@TypeOf(resolve)).@"fn".return_type.?) = undefined;
    for (&futures) |*future| future.* = try std.testing.io.concurrent(resolve, .{ t, Submission{ .artist = "New", .title = "Song", .album = "Debut", .listened_at = 0 } });
    var first: ?femme.catalog.Resolved = null;
    var failure: ?anyerror = null;
    for (&futures) |*future| {
        const resolved = future.await(std.testing.io) catch |err| {
            failure = err;
            continue;
        };
        if (first) |f| try expectEqual(f.track_id, resolved.track_id) else first = resolved;
    }
    if (failure) |err| return err;
    try expectEqual(1, try t.count("select count(*) from tracks"));
    try expectEqual(1, try t.count("select count(*) from artists"));
    try expectEqual(1, try t.count("select count(*) from albums"));
}
