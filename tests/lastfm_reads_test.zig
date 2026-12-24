const std = @import("std");
const harness = @import("harness.zig");

const TestApp = harness.TestApp;
const allocator = std.testing.allocator;
const expect = std.testing.expect;
const expectEqual = std.testing.expectEqual;
const expectString = std.testing.expectEqualStrings;

const Failure = struct { @"error": u8, message: []const u8 };
const Text = struct { mbid: []const u8, @"#text": []const u8 };
const Named = struct { name: []const u8, mbid: []const u8 };
const Image = struct { size: []const u8, @"#text": []const u8 };
const PageAttributes = struct { user: []const u8, page: []const u8, perPage: []const u8, totalPages: []const u8, total: []const u8 };

fn Recent(comptime Artist: type) type {
    return struct {
        recenttracks: struct {
            track: []const struct {
                name: []const u8,
                artist: Artist,
                album: Text,
                mbid: []const u8,
                image: []const Image,
                date: ?struct { uts: []const u8, @"#text": []const u8 } = null,
                @"@attr": ?struct { nowplaying: []const u8 } = null,
            },
            @"@attr": PageAttributes,
        },
    };
}

const Item = struct { name: []const u8, playcount: []const u8, artist: ?Named = null, image: []const Image, @"@attr": struct { rank: []const u8 } };

/// Calls a method as Pano Scrobbler and multi-scrobbler do: GET with JSON.
fn get(t: *TestApp, query: []const u8) !harness.Response {
    return t.request(.GET, try std.fmt.allocPrint(t.arena.allocator(), "/2.0/?api_key=any&format=json&{s}", .{query}), &.{}, null);
}

fn read(t: *TestApp, comptime T: type, query: []const u8) !T {
    const response = try get(t, query);
    expectEqual(200, response.status) catch |err| {
        std.debug.print("{s}: {s}\n", .{ query, response.body });
        return err;
    };
    return t.parse(T, response);
}

fn expectFailure(t: *TestApp, code: u8, query: []const u8) !void {
    const response = try get(t, query);
    try expectEqual(@as(u16, if (code == 9) 403 else 400), response.status);
    try expectEqual(code, (try t.parse(Failure, response)).@"error");
}

const Play = struct { artist: []const u8, title: []const u8, album: ?[]const u8 = null, listened_at: i64 };

fn scrobble(t: *TestApp, user: TestApp.User, plays: []const Play) !void {
    try expectEqual(200, (try t.json(.POST, "/v1/scrobbles", user.token, .{ .scrobbles = plays })).status);
}

const three = [_]Play{
    .{ .artist = "Portishead", .title = "Roads", .album = "Dummy", .listened_at = 1_700_000_000 },
    .{ .artist = "Portishead", .title = "Glory Box", .album = "Dummy", .listened_at = 1_700_000_300 },
    .{ .artist = "AC/DC & <Friends>", .title = "Loose", .listened_at = 1_700_000_600 },
};

test "recent tracks page through the history with the playing track first" {
    const t = try TestApp.start(allocator, .{ .public_url = "https://api.example" });
    defer t.deinit();
    const user = try t.user("Fay");
    try scrobble(t, user, &three);
    try expectEqual(204, (try t.json(.PUT, "/v1/now-playing", user.token, .{ .artist = "Björk", .title = "Jóga" })).status);

    const first = (try read(t, Recent(Text), "method=user.getRecentTracks&user=fay&limit=2")).recenttracks;
    try expectEqual(3, first.track.len);
    try expectString("Jóga", first.track[0].name);
    try expectString("true", first.track[0].@"@attr".?.nowplaying);
    try expectEqual(null, first.track[0].date);
    try expectString("Loose", first.track[1].name);
    try expectString("", first.track[1].album.@"#text");
    try expectEqual(null, first.track[1].@"@attr");
    try expectString("Glory Box", first.track[2].name);
    try expectString("Portishead", first.track[2].artist.@"#text");
    try expectString("Dummy", first.track[2].album.@"#text");
    try expectString("1700000300", first.track[2].date.?.uts);
    try expectString("14 Nov 2023, 22:18", first.track[2].date.?.@"#text");
    try expectString("extralarge", first.track[2].image[3].size);
    try expectString("https://api.example/v1/art/albums/1?size=large", first.track[2].image[3].@"#text");
    const attributes = first.@"@attr";
    try expectString("Fay", attributes.user);
    try expectString("1", attributes.page);
    try expectString("2", attributes.perPage);
    try expectString("2", attributes.totalPages);
    try expectString("3", attributes.total);

    const second = (try read(t, Recent(Text), "method=user.getRecentTracks&user=fay&limit=2&page=2")).recenttracks;
    try expectEqual(1, second.track.len);
    try expectString("Roads", second.track[0].name);

    // `from` is included and `to` is not; a range in the past has nothing playing.
    const range = (try read(t, Recent(Named), "method=user.getRecentTracks&user=fay&from=1700000000&to=1700000600&extended=1")).recenttracks;
    try expectEqual(2, range.track.len);
    try expectString("Portishead", range.track[0].artist.name);
    try expectString("2", range.@"@attr".total);
}

test "a user without plays has an empty list and no pages" {
    const t = try TestApp.start(allocator, .{});
    defer t.deinit();
    _ = try t.user("gil");
    const recent = (try read(t, Recent(Text), "method=user.getRecentTracks&user=gil")).recenttracks;
    try expectEqual(0, recent.track.len);
    try expectString("0", recent.@"@attr".totalPages);
}

test "recent tracks in XML put attributes where pylast reads them" {
    const t = try TestApp.start(allocator, .{});
    defer t.deinit();
    const user = try t.user("hal");
    try scrobble(t, user, three[2..]);
    try expectEqual(204, (try t.json(.PUT, "/v1/now-playing", user.token, .{ .artist = "A", .title = "T", .album = "B" })).status);

    // pylast posts its reads.
    const form = [_]std.http.Header{.{ .name = "content-type", .value = "application/x-www-form-urlencoded" }};
    const response = try t.request(.POST, "/2.0/", &form, "method=user.getRecentTracks&api_key=any&user=hal&limit=1");
    try expectEqual(200, response.status);
    const images =
        \\      <image size="small"></image>
        \\      <image size="medium"></image>
        \\      <image size="large"></image>
        \\      <image size="extralarge"></image>
        \\
    ;
    try expectString(
        \\<?xml version='1.0' encoding='utf-8'?>
        \\<lfm status="ok">
        \\  <recenttracks user="hal" page="1" perPage="1" totalPages="1" total="1">
        \\    <track nowplaying="true">
        \\      <name>T</name>
        \\      <artist mbid="">A</artist>
        \\      <album mbid="">B</album>
        \\      <mbid></mbid>
        \\      <url></url>
        \\
    ++ images ++
        \\    </track>
        \\    <track>
        \\      <name>Loose</name>
        \\      <artist mbid="">AC/DC &amp; &lt;Friends&gt;</artist>
        \\      <album mbid=""></album>
        \\      <mbid></mbid>
        \\      <url></url>
        \\
    ++ images ++
        \\      <date uts="1700000600">14 Nov 2023, 22:23</date>
        \\    </track>
        \\  </recenttracks>
        \\</lfm>
        \\
    , response.body);
}

test "top lists rank by plays within the period" {
    const t = try TestApp.start(allocator, .{});
    defer t.deinit();
    const user = try t.user("ida");
    try scrobble(t, user, &three);
    const yesterday = std.Io.Clock.real.now(std.testing.io).toSeconds() - 86_400;
    try scrobble(t, user, &.{.{ .artist = "Björk", .title = "Jóga", .album = "Homogenic", .listened_at = yesterday }});

    const Artists = struct { topartists: struct { artist: []const Item, @"@attr": PageAttributes } };
    const artists = (try read(t, Artists, "method=user.getTopArtists&user=ida&limit=1")).topartists;
    try expectEqual(1, artists.artist.len);
    try expectString("Portishead", artists.artist[0].name);
    try expectString("2", artists.artist[0].playcount);
    try expectString("3", artists.@"@attr".total);
    const next = (try read(t, Artists, "method=user.getTopArtists&user=ida&limit=1&page=2")).topartists;
    try expectString("AC/DC & <Friends>", next.artist[0].name);
    try expectString("2", next.artist[0].@"@attr".rank);

    const week = (try read(t, Artists, "method=user.getTopArtists&user=ida&period=7day")).topartists;
    try expectEqual(1, week.artist.len);
    try expectString("Björk", week.artist[0].name);

    const Albums = struct { topalbums: struct { album: []const Item, @"@attr": PageAttributes } };
    // A play without an album is in no album list.
    const albums = (try read(t, Albums, "method=user.getTopAlbums&user=ida")).topalbums;
    try expectEqual(2, albums.album.len);
    try expectString("Dummy", albums.album[0].name);
    try expectString("Portishead", albums.album[0].artist.?.name);

    const Tracks = struct { toptracks: struct { track: []const Item, @"@attr": PageAttributes } };
    // pylast sends the text None when no limit is given.
    const tracks = (try read(t, Tracks, "method=user.getTopTracks&user=ida&period=12month&limit=None")).toptracks;
    try expectEqual(1, tracks.track.len);
    try expectString("Jóga", tracks.track[0].name);
    try expectString("50", tracks.@"@attr".perPage);

    try expectFailure(t, 6, "method=user.getTopTracks&user=ida&period=2week");
}

test "a session key names its user, opens a private profile and has no read limit" {
    const t = try TestApp.start(allocator, .{ .anon_rate = 2 });
    defer t.deinit();
    const user = try t.user("jan");
    try scrobble(t, user, &three);
    try expectEqual(200, (try t.json(.PATCH, "/v1/me", user.token, .{ .is_private = true })).status);
    const arena = t.arena.allocator();

    const User = struct { user: struct { name: []const u8, playcount: []const u8, artist_count: []const u8, album_count: []const u8, track_count: []const u8, registered: struct { unixtime: []const u8 } } };
    const query = try std.fmt.allocPrint(arena, "method=user.getInfo&sk={s}", .{try t.newToken(user.id, .lastfm)});
    for (0..4) |_| {
        const info = (try read(t, User, query)).user;
        try expectString("jan", info.name);
        try expectString("3", info.playcount);
        try expectString("2", info.artist_count);
        try expectString("1", info.album_count);
        try expectString("3", info.track_count);
    }

    const other = try t.user("kim");
    try expectFailure(t, 6, try std.fmt.allocPrint(arena, "method=user.getInfo&user=jan&sk={s}", .{try t.newToken(other.id, .lastfm)}));
    try expectFailure(t, 6, "method=user.getRecentTracks&user=jan");
    try expectFailure(t, 9, "method=user.getInfo&sk=00000000000000000000000000000000");

    // Both APIs share one allowance, which the two reads above used up.
    const limited = try get(t, "method=user.getInfo&user=kim");
    try expectEqual(29, (try t.parse(Failure, limited)).@"error");
    try expectString("60", limited.header("retry-after").?);
    try expectEqual(429, (try t.request(.GET, "/v1/users/kim", &.{}, null)).status);
}

test "artists, albums and tracks are found by name or MusicBrainz id" {
    const t = try TestApp.start(allocator, .{ .public_url = "https://api.example" });
    defer t.deinit();
    const user = try t.user("lea");
    try scrobble(t, user, &three);
    try scrobble(t, try t.user("max"), three[0..1]);
    _ = try t.pool.exec("update tracks set duration_ms = 304000, mbid = '7ff4bb2c-8dbb-4c71-9b1b-1b2e2a2bc4dd' where title = 'Roads'", .{});
    _ = try t.pool.exec("insert into genres (name) values ('trip hop')", .{});
    _ = try t.pool.exec("insert into track_genres select t.id, g.id, 3 from tracks t, genres g where t.title = 'Roads'", .{});
    _ = try t.pool.exec("insert into artist_genres select a.id, g.id, 3 from artists a, genres g where a.name = 'Portishead'", .{});

    const Tags = struct { tag: []const struct { name: []const u8 } };
    const Track = struct { track: struct {
        name: []const u8,
        duration: []const u8,
        listeners: []const u8,
        playcount: []const u8,
        userplaycount: ?[]const u8 = null,
        artist: Named,
        album: ?struct { artist: []const u8, title: []const u8 } = null,
        toptags: Tags,
    } };
    for ([_][]const u8{ "artist=portishead&track=ROADS", "mbid=7ff4bb2c-8dbb-4c71-9b1b-1b2e2a2bc4dd" }) |which| {
        const found = (try read(t, Track, try std.fmt.allocPrint(t.arena.allocator(), "method=track.getInfo&username=lea&{s}", .{which}))).track;
        try expectString("Roads", found.name);
        try expectString("304000", found.duration);
        try expectString("2", found.listeners);
        try expectString("2", found.playcount);
        try expectString("1", found.userplaycount.?);
        try expectString("Portishead", found.artist.name);
        try expectString("Dummy", found.album.?.title);
        try expectString("trip hop", found.toptags.tag[0].name);
    }
    const loose = (try read(t, Track, "method=track.getInfo&artist=AC%2FDC%20%26%20%3CFriends%3E&track=Loose")).track;
    try expectEqual(null, loose.album);
    try expectEqual(null, loose.userplaycount);

    const Artist = struct { artist: struct { name: []const u8, url: []const u8, stats: struct { listeners: []const u8, playcount: []const u8 }, tags: Tags } };
    const artist = (try read(t, Artist, "method=artist.getInfo&artist=PORTISHEAD")).artist;
    try expectString("Portishead", artist.name);
    try expectString("https://api.example/v1/artists/1", artist.url);
    try expectString("3", artist.stats.playcount);
    try expectString("trip hop", artist.tags.tag[0].name);

    const Album = struct { album: struct { name: []const u8, artist: []const u8, playcount: []const u8, tags: Tags } };
    const album = (try read(t, Album, "method=album.getInfo&artist=Portishead&album=dummy")).album;
    try expectString("Portishead", album.artist);
    try expectString("3", album.playcount);
    try expectString("trip hop", album.tags.tag[0].name);

    const TopTags = struct { toptags: struct { tag: []const struct { name: []const u8, count: []const u8 } } };
    const tags = (try read(t, TopTags, "method=user.getTopTags&user=lea")).toptags.tag;
    try expectEqual(1, tags.len);
    try expectString("1", tags[0].count);

    for ([_][]const u8{
        "method=track.getInfo&artist=Portishead&track=Nothing",
        "method=track.getInfo&artist=Portishead",
        "method=artist.getInfo",
        "method=artist.getInfo&artist=%00",
        "method=artist.getInfo&artist=Portishead&username=nobody",
        "method=user.getInfo",
        "method=user.getInfo&user=%ff",
        "method=user.getRecentTracks&user=lea&from=soon",
    }) |query| try expectFailure(t, 6, query);
}

test "names XML cannot hold are replaced" {
    const t = try TestApp.start(allocator, .{});
    defer t.deinit();
    const user = try t.user("max");
    try scrobble(t, user, &.{.{ .artist = "Portishead", .title = "Roads", .album = "Dummy\u{ffff}\u{fffe} \u{fff}\u{1f3bf}", .listened_at = 1_700_000_000 }});
    const response = try t.request(.GET, "/2.0/?api_key=any&method=track.getInfo&artist=portishead&track=roads", &.{}, null);
    try expectEqual(200, response.status);
    try expect(std.mem.find(u8, response.body, "<title>Dummy\u{fffd}\u{fffd} \u{fff}\u{1f3bf}</title>") != null);
}

test "a player can clear what is playing" {
    const t = try TestApp.start(allocator, .{});
    defer t.deinit();
    const user = try t.user("nia");
    try expectEqual(204, (try t.json(.PUT, "/v1/now-playing", user.token, .{ .artist = "A", .title = "T" })).status);
    const form = [_]std.http.Header{.{ .name = "content-type", .value = "application/x-www-form-urlencoded" }};
    const body = try std.fmt.allocPrint(t.arena.allocator(), "method=track.removeNowPlaying&api_key=any&format=json&sk={s}", .{user.token});
    const response = try t.request(.POST, "/2.0/", &form, body);
    try expectEqual(200, response.status);
    try expectString("{}", response.body);
    try expectEqual(0, try t.count("select count(*) from now_playing"));
}

test "native history takes a time range" {
    const t = try TestApp.start(allocator, .{});
    defer t.deinit();
    try scrobble(t, try t.user("oda"), &three);
    const History = struct { scrobbles: []const struct { listened_at: i64 }, next: ?[]const u8 };
    const first = try t.parse(History, try t.request(.GET, "/v1/users/oda/scrobbles?from=1700000000&to=1700000600&limit=1", &.{}, null));
    try expectEqual(1_700_000_300, first.scrobbles[0].listened_at);
    const path = try std.fmt.allocPrint(t.arena.allocator(), "/v1/users/oda/scrobbles?from=1700000000&to=1700000600&limit=1&before={s}", .{first.next.?});
    const last = try t.parse(History, try t.request(.GET, path, &.{}, null));
    try expectEqual(1_700_000_000, last.scrobbles[0].listened_at);
    try expectEqual(null, last.next);
}
