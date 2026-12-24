const std = @import("std");
const femme = @import("femme");
const harness = @import("harness.zig");

const TestApp = harness.TestApp;
const allocator = std.testing.allocator;
const expect = std.testing.expect;
const expectEqual = std.testing.expectEqual;
const expectString = std.testing.expectEqualStrings;

const Item = struct { id: i64, name: []const u8, artist: ?struct { id: i64, name: []const u8 } = null };
const Results = struct { artists: ?[]const Item = null, albums: ?[]const Item = null, tracks: ?[]const Item = null };

const Play = struct { artist: []const u8, title: []const u8, album: ?[]const u8 = null, listened_at: i64 };

fn scrobble(t: *TestApp, user: TestApp.User, plays: []const Play) !void {
    try expectEqual(200, (try t.json(.POST, "/v1/scrobbles", user.token, .{ .scrobbles = plays })).status);
}

fn read(t: *TestApp, comptime T: type, path: []const u8, token: ?[]const u8) !T {
    const response = try t.json(.GET, path, token, null);
    expectEqual(200, response.status) catch |err| {
        std.debug.print("{s}: {s}\n", .{ path, response.body });
        return err;
    };
    return t.parse(T, response);
}

fn expectNames(expected: []const []const u8, found: []const Item) !void {
    try expectEqual(expected.len, found.len);
    for (expected, found) |name, item| try expectString(name, item.name);
}

test "search puts the exact name first, then beginnings, then the most played" {
    const t = try TestApp.start(allocator, .{});
    defer t.deinit();
    const user = try t.user("ida");
    try scrobble(t, user, &.{
        .{ .artist = "Portishead", .title = "Roads", .album = "Dummy", .listened_at = 1_700_000_000 },
        .{ .artist = "Portishead", .title = "Roads", .album = "Dummy", .listened_at = 1_700_000_300 },
        .{ .artist = "Cover Band", .title = "Roads", .listened_at = 1_700_000_600 },
        .{ .artist = "Portishead", .title = "Roads (Live)", .listened_at = 1_700_000_900 },
        .{ .artist = "Kate Bush", .title = "Crossroads", .listened_at = 1_700_001_200 },
        .{ .artist = "Kate Bush", .title = "All Roads", .listened_at = 1_700_001_500 },
        .{ .artist = "Kate Bush", .title = "All Roads", .listened_at = 1_700_001_800 },
        .{ .artist = "Björk", .title = "Jóga", .listened_at = 1_700_002_100 },
        .{ .artist = "100% Real_ly", .title = "きらきら星", .listened_at = 1_700_002_400 },
    });

    const roads = try read(t, Results, "/v1/search?q=ROADS&kind=tracks", null);
    try expectNames(&.{ "Roads", "Roads", "Roads (Live)", "All Roads", "Crossroads" }, roads.tracks.?);
    try expectString("Portishead", roads.tracks.?[0].artist.?.name);
    try expectString("Cover Band", roads.tracks.?[1].artist.?.name);
    try expectEqual(null, roads.artists);
    try expectNames(&.{"Roads"}, (try read(t, Results, "/v1/search?q=roads&kind=tracks&artist=cover", null)).tracks.?);
    try expectNames(&.{"Roads"}, (try read(t, Results, "/v1/search?q=roads&kind=tracks&limit=1", null)).tracks.?);

    const all = try read(t, Results, "/v1/search?q=dum", null);
    try expectNames(&.{"Dummy"}, all.albums.?);
    try expectEqual(0, all.artists.?.len);
    try expectEqual(0, all.tracks.?.len);
    try expectNames(&.{"Björk"}, (try read(t, Results, "/v1/search?q=bj%C3%B6", null)).artists.?);
    try expectNames(&.{"きらきら星"}, (try read(t, Results, "/v1/search?q=%E3%81%8D%E3%82%89&kind=tracks", null)).tracks.?);
    // Pattern characters stand for themselves.
    try expectNames(&.{"100% Real_ly"}, (try read(t, Results, "/v1/search?q=%25", null)).artists.?);
    try expectNames(&.{"100% Real_ly"}, (try read(t, Results, "/v1/search?q=l_l", null)).artists.?);
    try expectEqual(0, (try read(t, Results, "/v1/search?q=%5C", null)).artists.?.len);

    // A Japanese space alone is nothing to look for.
    try expectEqual(0, (try read(t, Results, "/v1/search?q=%E3%80%80", null)).tracks.?.len);

    for ([_][]const u8{ "", "?q=", "?q=a&kind=genres", "?q=a&limit=51", "?q=a&artist=", "?q=%00" }) |query| {
        try expectEqual(400, (try t.request(.GET, try std.fmt.allocPrint(t.arena.allocator(), "/v1/search{s}", .{query}), &.{}, null)).status);
    }
}

test "items are found by name or MusicBrainz id and show the caller's own history" {
    const t = try TestApp.start(allocator, .{});
    defer t.deinit();
    const user = try t.user("jon");
    const other = try t.user("kai");
    const mbid = "8f3471b5-7e6a-48da-86a9-c1c07a0f47ae";
    try scrobble(t, user, &.{
        .{ .artist = "Portishead", .title = "Roads", .album = "Dummy", .listened_at = 1_700_000_000 },
        .{ .artist = "Portishead", .title = "Glory Box", .album = "Dummy", .listened_at = 1_700_000_300 },
    });
    try scrobble(t, other, &.{.{ .artist = "Portishead", .title = "Roads", .album = "Dummy", .listened_at = 1_600_000_000 }});
    _ = try t.pool.exec("update artists set mbid = $1", .{mbid});
    try expectEqual(204, (try t.json(.PUT, "/v1/me/loves/artists/1", user.token, null)).status);

    const You = struct { plays: i64, first_at: ?i64, last_at: ?i64, loved: bool };
    const Info = struct { id: i64, plays: i64, you: ?You };
    for ([_][]const u8{ "/v1/artists/1", "/v1/artists?name=portishead", "/v1/artists?mbid=" ++ mbid, "/v1/albums?artist=Portishead&title=dummy" }) |path| {
        const info = try read(t, Info, path, user.token);
        try expectEqual(1, info.id);
        try expectEqual(3, info.plays);
        try expectEqual(2, info.you.?.plays);
        try expectEqual(1_700_000_000, info.you.?.first_at.?);
        try expectEqual(1_700_000_300, info.you.?.last_at.?);
        try expectEqual(std.mem.startsWith(u8, path, "/v1/artists"), info.you.?.loved);
    }
    const unheard = (try read(t, Info, "/v1/tracks?artist=Portishead&title=Glory%20Box", other.token)).you.?;
    try expectEqual(0, unheard.plays);
    try expectEqual(null, unheard.first_at);
    try expectEqual(null, (try read(t, Info, "/v1/artists/1", null)).you);

    // An app the user did not let read their listening sees what everyone sees.
    const conn = try t.pool.acquire();
    _ = try conn.exec("insert into apps (owner_id, name, client_id, redirect_uris) values ($1, 'app', 'client', '')", .{user.id});
    const limited = try femme.auth.createAppToken(&t.app, conn, user.id, 1, "scrobble");
    const allowed = try femme.auth.createAppToken(&t.app, conn, user.id, 1, "read:private");
    t.pool.release(conn);
    try expectEqual(null, (try read(t, Info, "/v1/artists/1", &limited)).you);
    try expectEqual(2, (try read(t, Info, "/v1/artists/1", &allowed)).you.?.plays);

    for ([_][]const u8{ "/v1/artists?name=nobody", "/v1/tracks?artist=Portishead&title=Dummy", "/v1/artists?mbid=00000000-0000-0000-0000-000000000000", "/v1/artists/x" }) |path| {
        try expectEqual(404, (try t.request(.GET, path, &.{}, null)).status);
    }
    for ([_][]const u8{ "/v1/artists", "/v1/artists?mbid=x", "/v1/tracks?title=Roads", "/v1/albums?artist=Portishead" }) |path| {
        try expectEqual(400, (try t.request(.GET, path, &.{}, null)).status);
    }
}

test "Last.fm apps search artists, albums and tracks" {
    const t = try TestApp.start(allocator, .{});
    defer t.deinit();
    try scrobble(t, try t.user("lou"), &.{
        .{ .artist = "Portishead", .title = "Roads", .album = "Dummy", .listened_at = 1_700_000_000 },
        .{ .artist = "Cover Band", .title = "Roads", .listened_at = 1_700_000_300 },
    });
    const Match = struct { name: []const u8, artist: ?[]const u8 = null };
    const Found = struct { results: struct {
        @"opensearch:totalResults": []const u8,
        artistmatches: ?struct { artist: []const Match } = null,
        albummatches: ?struct { album: []const Match } = null,
        trackmatches: ?struct { track: []const Match } = null,
    } };
    const base = "/2.0/?api_key=any&format=json&method=";
    const tracks = (try read(t, Found, base ++ "track.search&track=road&artist=&limit=1&page=2", null)).results;
    try expectString("2", tracks.@"opensearch:totalResults");
    try expectEqual(1, tracks.trackmatches.?.track.len);
    try expectString("Cover Band", tracks.trackmatches.?.track[0].artist.?);
    const past = (try read(t, Found, base ++ "track.search&track=road&page=9", null)).results;
    try expectString("2", past.@"opensearch:totalResults");
    try expectEqual(0, past.trackmatches.?.track.len);
    try expectString("Portishead", (try read(t, Found, base ++ "artist.search&artist=porti", null)).results.artistmatches.?.artist[0].name);
    try expectString("Dummy", (try read(t, Found, base ++ "album.search&album=dummy", null)).results.albummatches.?.album[0].name);
    try expectEqual(400, (try t.request(.GET, base ++ "artist.search", &.{}, null)).status);

    const xml = (try t.request(.GET, "/2.0/?api_key=any&method=track.search&track=roads&artist=porti", &.{}, null)).body;
    try expect(std.mem.find(u8, xml, "<results xmlns:opensearch=\"http://a9.com/-/spec/opensearch/1.1/\">") != null);
    try expect(std.mem.find(u8, xml, "<opensearch:Query role=\"request\" searchTerms=\"roads\" startPage=\"1\"></opensearch:Query>") != null);
    try expect(std.mem.find(u8, xml, "<opensearch:totalResults>1</opensearch:totalResults>") != null);
}
