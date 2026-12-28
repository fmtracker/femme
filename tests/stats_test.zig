//! Every expected number below is worked out by hand from the four plays in `seed`.
const std = @import("std");
const femme = @import("femme");
const harness = @import("harness.zig");

const TestApp = harness.TestApp;
const allocator = std.testing.allocator;
const expectEqual = std.testing.expectEqual;
const expectString = std.testing.expectEqualStrings;

// 2026-01-01T00:00:00Z
const new_year = 1_767_225_600;
const day = 86_400;

/// 2026-01-01 23:30 and 01-02 00:10 Björk Hyperballad; 01-02 12:00 Roads; 01-04 12:00 Glory Box (no duration).
fn seed(t: *TestApp, user: TestApp.User) !void {
    _ = try femme.scrobbles.submit(&t.app, t.arena.allocator(), user.id, .native, &.{
        .{ .artist = "Björk", .title = "Hyperballad", .album = "Post", .listened_at = new_year + 23 * 3600 + 1800, .duration_ms = 321_000 },
        .{ .artist = "Björk", .title = "Hyperballad", .album = "Post", .listened_at = new_year + day + 600, .duration_ms = 321_000 },
        .{ .artist = "Portishead", .title = "Roads", .album = "Dummy", .listened_at = new_year + day + 12 * 3600, .duration_ms = 305_000 },
        .{ .artist = "Portishead", .title = "Glory Box", .album = "Dummy", .listened_at = new_year + 3 * day + 12 * 3600 },
    });
}

fn get(t: *TestApp, comptime T: type, path: []const u8) !T {
    const response = try t.request(.GET, path, &.{}, null);
    expectEqual(200, response.status) catch |err| {
        std.debug.print("{s}: {s}\n", .{ path, response.body });
        return err;
    };
    return t.parse(T, response);
}

const Summary = struct {
    plays: i64,
    listening_ms: i64,
    unknown_duration_plays: i64,
    artists: i64,
    albums: i64,
    tracks: i64,
    first_at: ?i64,
    last_at: ?i64,
    longest_streak_days: i64,
    current_streak_days: i64,
};
// Countries and years have no id and only albums and tracks an artist.
const Item = struct { id: ?i64 = null, name: []const u8, artist: ?[]const u8 = null, plays: i64, listening_ms: i64, unknown_duration_plays: i64 };
const Top = struct { items: []const Item };
const Bucket = struct { bucket: []const u8, plays: i64, listening_ms: i64, unknown_duration_plays: i64 };
const NumberBucket = struct { bucket: i64, plays: i64 };

test "summary and profile add up the hand-worked history" {
    const t = try TestApp.start(allocator, .{});
    defer t.deinit();
    const user = try t.user("fox");
    try seed(t, user);

    const summary = try get(t, Summary, "/v1/users/fox/stats/summary");
    try expectEqual(4, summary.plays);
    try expectEqual(947_000, summary.listening_ms);
    try expectEqual(1, summary.unknown_duration_plays);
    try expectEqual(2, summary.artists);
    try expectEqual(2, summary.albums);
    try expectEqual(3, summary.tracks);
    try expectEqual(new_year + 23 * 3600 + 1800, summary.first_at.?);
    try expectEqual(new_year + 3 * day + 12 * 3600, summary.last_at.?);
    try expectEqual(2, summary.longest_streak_days);
    try expectEqual(0, summary.current_streak_days);

    const Profile = struct { username: []const u8, plays: i64, listening_ms: i64, unknown_duration_plays: i64, now_playing: ?struct { track: struct { title: []const u8 } }, last_played: ?struct { started_at: i64 } };
    const profile = try get(t, Profile, "/v1/users/fox");
    try expectString("fox", profile.username);
    try expectEqual(4, profile.plays);
    try expectEqual(947_000, profile.listening_ms);
    try expectEqual(1, profile.unknown_duration_plays);
    try expectEqual(null, profile.now_playing);

    try femme.scrobbles.setNowPlaying(&t.app, t.arena.allocator(), user.id, .{ .artist = "A", .title = "Playing", .listened_at = 0 });
    try expectString("Playing", (try get(t, Profile, "/v1/users/fox")).now_playing.?.track.title);
    _ = try t.pool.exec("update now_playing set expires_at = now() - interval '1 second'", .{});
    try expectEqual(null, (try get(t, Profile, "/v1/users/fox")).now_playing);

    try expectEqual(summary.last_at.?, profile.last_played.?.started_at);
    _ = try t.pool.exec("update users set widget_hidden = true", .{});
    try expectEqual(null, (try get(t, Profile, "/v1/users/fox")).last_played);
}

test "the range includes its start and excludes its end" {
    const t = try TestApp.start(allocator, .{});
    defer t.deinit();
    try seed(t, try t.user("gnu"));

    const path = std.fmt.comptimePrint("/v1/users/gnu/stats/summary?from={d}&to={d}", .{ new_year + day + 600, new_year + 3 * day + 12 * 3600 });
    const summary = try get(t, Summary, path);
    try expectEqual(2, summary.plays);
    try expectEqual(626_000, summary.listening_ms);
    try expectEqual(0, summary.unknown_duration_plays);

    const empty = try get(t, Summary, "/v1/users/gnu/stats/summary?to=1000");
    try expectEqual(0, empty.plays);
    try expectEqual(0, empty.listening_ms);
    try expectEqual(null, empty.first_at);
    try expectEqual(0, empty.longest_streak_days);
}

test "the current streak has to reach yesterday" {
    const t = try TestApp.start(allocator, .{});
    defer t.deinit();
    const user = try t.user("hen");
    const now = std.Io.Clock.real.now(std.testing.io).toSeconds();
    // Noon UTC today, so a day is never crossed.
    const noon = now - @mod(now, day) + 12 * 3600;

    _ = try femme.scrobbles.submit(&t.app, t.arena.allocator(), user.id, .native, &.{
        .{ .artist = "A", .title = "T", .listened_at = noon - 3 * day },
        .{ .artist = "A", .title = "T", .listened_at = noon - 2 * day },
    });
    try expectEqual(0, (try get(t, Summary, "/v1/users/hen/stats/summary")).current_streak_days);
    _ = try femme.scrobbles.submit(&t.app, t.arena.allocator(), user.id, .native, &.{.{ .artist = "A", .title = "T", .listened_at = noon - day }});
    try expectEqual(3, (try get(t, Summary, "/v1/users/hen/stats/summary")).current_streak_days);
}

test "top lists order by plays, then name" {
    const t = try TestApp.start(allocator, .{});
    defer t.deinit();
    try seed(t, try t.user("ibis"));

    const artists = (try get(t, Top, "/v1/users/ibis/top/artists")).items;
    try expectEqual(2, artists.len);
    try expectString("Björk", artists[0].name);
    try expectEqual(2, artists[0].plays);
    try expectEqual(642_000, artists[0].listening_ms);
    try expectString("Portishead", artists[1].name);
    try expectEqual(305_000, artists[1].listening_ms);
    try expectEqual(1, artists[1].unknown_duration_plays);

    const albums = (try get(t, Top, "/v1/users/ibis/top/albums")).items;
    try expectString("Dummy", albums[0].name);
    try expectString("Portishead", albums[0].artist.?);
    try expectString("Post", albums[1].name);

    const tracks = (try get(t, Top, "/v1/users/ibis/top/tracks")).items;
    for ([_][]const u8{ "Hyperballad", "Glory Box", "Roads" }, tracks) |want, got| try expectString(want, got.name);

    const second = (try get(t, Top, "/v1/users/ibis/top/tracks?limit=1&offset=1")).items;
    try expectEqual(1, second.len);
    try expectString("Glory Box", second[0].name);

    // Unknown countries and years are left out.
    try expectEqual(0, (try get(t, Top, "/v1/users/ibis/top/countries")).items.len);
    _ = try t.pool.exec("update artists set country = 'IS' where name = 'Björk'", .{});
    _ = try t.pool.exec("update tracks set release_year = 1994 where title = 'Roads'", .{});
    const countries = (try get(t, Top, "/v1/users/ibis/top/countries")).items;
    try expectEqual(1, countries.len);
    try expectString("IS", countries[0].name);
    try expectEqual(2, countries[0].plays);
    const years = (try get(t, Top, "/v1/users/ibis/top/years")).items;
    try expectEqual(1, years.len);
    try expectString("1994", years[0].name);
    try expectEqual(1, years[0].plays);
}

test "activity is bucketed in the requested time zone" {
    const t = try TestApp.start(allocator, .{});
    defer t.deinit();
    try seed(t, try t.user("jay"));

    const utc = try get(t, []const Bucket, "/v1/users/jay/stats/activity?bucket=day");
    try expectEqual(3, utc.len);
    for ([_][]const u8{ "2026-01-01", "2026-01-02", "2026-01-04" }, [_]i64{ 1, 2, 1 }, utc) |date, plays, got| {
        try expectString(date, got.bucket);
        try expectEqual(plays, got.plays);
    }
    try expectEqual(626_000, utc[1].listening_ms);
    try expectEqual(1, utc[2].unknown_duration_plays);

    const pacific = try get(t, []const Bucket, "/v1/users/jay/stats/activity?bucket=day&tz=America/Los_Angeles");
    for ([_]i64{ 2, 1, 1 }, pacific) |plays, got| try expectEqual(plays, got.plays);

    // 2026-01-01 is a Thursday, so all four plays fall in the week of Monday 2025-12-29.
    const weeks = try get(t, []const Bucket, "/v1/users/jay/stats/activity?bucket=week");
    try expectEqual(1, weeks.len);
    try expectString("2025-12-29", weeks[0].bucket);
    try expectString("2026-01", (try get(t, []const Bucket, "/v1/users/jay/stats/activity?bucket=month"))[0].bucket);

    const hours = try get(t, []const NumberBucket, "/v1/users/jay/stats/activity?bucket=hour_of_day");
    for ([_]NumberBucket{ .{ .bucket = 0, .plays = 1 }, .{ .bucket = 12, .plays = 2 }, .{ .bucket = 23, .plays = 1 } }, hours) |want, got| try expectEqual(want, got);
    const weekdays = try get(t, []const NumberBucket, "/v1/users/jay/stats/activity?bucket=weekday");
    for ([_]NumberBucket{ .{ .bucket = 4, .plays = 1 }, .{ .bucket = 5, .plays = 2 }, .{ .bucket = 7, .plays = 1 } }, weekdays) |want, got| try expectEqual(want, got);
}

test "invalid stats parameters are refused and private stats are hidden" {
    const t = try TestApp.start(allocator, .{});
    defer t.deinit();
    try seed(t, try t.user("koi"));

    for ([_][]const u8{
        "/v1/users/koi/stats/summary?tz=Mars/Olympus",
        "/v1/users/koi/stats/summary?from=abc",
        "/v1/users/koi/top/artists?limit=201",
        "/v1/users/koi/top/artists?offset=-1",
        "/v1/users/koi/stats/activity",
        "/v1/users/koi/stats/activity?bucket=year",
    }) |path| try expectEqual(400, (try t.request(.GET, path, &.{}, null)).status);
    try expectEqual(404, (try t.request(.GET, "/v1/users/koi/top/moods", &.{}, null)).status);

    _ = try t.pool.exec("update users set is_private = true", .{});
    for ([_][]const u8{ "/v1/users/koi", "/v1/users/koi/stats/summary", "/v1/users/koi/top/artists", "/v1/users/koi/stats/activity?bucket=day" }) |path| {
        try expectEqual(404, (try t.request(.GET, path, &.{}, null)).status);
    }
}

test "times no database can hold are refused, not crashed on" {
    const t = try TestApp.start(allocator, .{});
    defer t.deinit();
    _ = try t.user("lark");
    for ([_][]const u8{
        "/v1/users/lark/stats/summary?from=-1000000000000",
        "/v1/users/lark/stats/summary?to=1000000000000000",
        "/v1/users/lark/scrobbles?before=-300000000000000000_1",
        "/v1/users/lark/scrobbles?before=9223372036854775807_1",
    }) |path| try expectEqual(400, (try t.request(.GET, path, &.{}, null)).status);
}
