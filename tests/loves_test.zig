const std = @import("std");
const femme = @import("femme");
const harness = @import("harness.zig");

const TestApp = harness.TestApp;
const allocator = std.testing.allocator;
const expect = std.testing.expect;
const expectEqual = std.testing.expectEqual;
const expectString = std.testing.expectEqualStrings;

const Loves = struct { items: []const struct { id: i64, name: []const u8, artist: ?[]const u8, loved_at: i64 }, next: ?[]const u8 };

/// Portishead with Dummy and Roads, each with id 1, and Glory Box with id 2.
fn catalogue(t: *TestApp) !void {
    const conn = try t.pool.acquire();
    defer t.pool.release(conn);
    _ = try femme.catalog.resolve(conn, .{ .artist = "Portishead", .title = "Roads", .album = "Dummy", .listened_at = 0 });
    _ = try femme.catalog.resolve(conn, .{ .artist = "Portishead", .title = "Glory Box", .listened_at = 0 });
}

fn list(t: *TestApp, path: []const u8) !Loves {
    const response = try t.request(.GET, path, &.{}, null);
    try expectEqual(200, response.status);
    return t.parse(Loves, response);
}

/// A signed-in `/2.0` write, as Pano Scrobbler sends it.
fn lastfm(t: *TestApp, key: []const u8, parameters: []const u8) !harness.Response {
    const form = [_]std.http.Header{.{ .name = "content-type", .value = "application/x-www-form-urlencoded" }};
    const body = try std.fmt.allocPrint(t.arena.allocator(), "api_key=any&format=json&sk={s}&{s}", .{ key, parameters });
    return t.request(.POST, "/2.0/", &form, body);
}

test "artists, albums and tracks can be loved, listed and unloved" {
    const t = try TestApp.start(allocator, .{});
    defer t.deinit();
    const user = try t.user("ana");
    try catalogue(t);
    for ([_][]const u8{ "artists/1", "albums/1", "tracks/1", "tracks/2", "tracks/1" }) |item| {
        try expectEqual(204, (try t.json(.PUT, try std.fmt.allocPrint(t.arena.allocator(), "/v1/me/loves/{s}", .{item}), user.token, null)).status);
    }
    // Loving Roads again kept its first date, so Glory Box is still the latest.
    const first = try list(t, "/v1/users/ana/loves?kind=tracks&limit=1");
    try expectString("Glory Box", first.items[0].name);
    try expectString("Portishead", first.items[0].artist.?);
    const second = try list(t, try std.fmt.allocPrint(t.arena.allocator(), "/v1/users/ana/loves?kind=tracks&limit=1&before={s}", .{first.next.?}));
    try expectString("Roads", second.items[0].name);
    try expectEqual(null, second.next);
    try expectString("Dummy", (try list(t, "/v1/users/ana/loves?kind=albums")).items[0].name);
    const artists = try list(t, "/v1/users/ana/loves?kind=artists");
    try expectString("Portishead", artists.items[0].name);
    try expectEqual(null, artists.items[0].artist);

    for (0..2) |_| try expectEqual(204, (try t.json(.DELETE, "/v1/me/loves/tracks/2", user.token, null)).status);
    try expectString("Roads", (try list(t, "/v1/users/ana/loves?kind=tracks")).items[0].name);

    for ([_][]const u8{ "tracks/99", "genres/1", "tracks/x" }) |item| {
        try expectEqual(404, (try t.json(.PUT, try std.fmt.allocPrint(t.arena.allocator(), "/v1/me/loves/{s}", .{item}), user.token, null)).status);
    }
    try expectEqual(401, (try t.json(.PUT, "/v1/me/loves/tracks/1", null, null)).status);
    for ([_][]const u8{ "", "?kind=genres", "?kind=tracks&limit=0", "?kind=tracks&before=x" }) |query| {
        try expectEqual(400, (try t.request(.GET, try std.fmt.allocPrint(t.arena.allocator(), "/v1/users/ana/loves{s}", .{query}), &.{}, null)).status);
    }
}

test "loves of a private user are hidden from everyone else" {
    const t = try TestApp.start(allocator, .{});
    defer t.deinit();
    const user = try t.user("bea");
    const other = try t.user("cleo");
    try catalogue(t);
    try expectEqual(204, (try t.json(.PUT, "/v1/me/loves/tracks/1", user.token, null)).status);
    _ = try t.pool.exec("update users set is_private = true where username = 'bea'", .{});
    try expectEqual(404, (try t.json(.GET, "/v1/users/bea/loves?kind=tracks", other.token, null)).status);
    try expectEqual(200, (try t.json(.GET, "/v1/users/bea/loves?kind=tracks", user.token, null)).status);
    const hidden = try t.request(.GET, "/2.0/?api_key=any&format=json&method=user.getLovedTracks&user=bea", &.{}, null);
    try expectEqual(400, hidden.status);
}

test "Last.fm apps love tracks and see them marked" {
    const t = try TestApp.start(allocator, .{});
    defer t.deinit();
    const user = try t.user("Dana");
    const key = try t.newToken(user.id, .lastfm);
    // Nobody has played this one yet.
    const loved = try lastfm(t, key, "method=track.love&artist=Bj%C3%B6rk&track=J%C3%B3ga");
    try expectEqual(200, loved.status);
    try expectString("{}", loved.body);
    try expectEqual(200, (try lastfm(t, key, "method=track.scrobble&artist=Bj%C3%B6rk&track=J%C3%B3ga&timestamp=1700000000")).status);
    try expectEqual(200, (try lastfm(t, key, "method=track.scrobble&artist=Bj%C3%B6rk&track=Hunter&timestamp=1700000300")).status);

    const Named = struct { name: []const u8 };
    const Listed = struct { lovedtracks: struct { track: []const struct { name: []const u8, artist: Named, date: struct { uts: []const u8 } }, @"@attr": struct { total: []const u8 } } };
    const listed = (try t.parse(Listed, try t.request(.GET, "/2.0/?api_key=any&format=json&method=user.getLovedTracks&user=dana", &.{}, null))).lovedtracks;
    try expectEqual(1, listed.track.len);
    try expectString("Jóga", listed.track[0].name);
    try expectString("Björk", listed.track[0].artist.name);
    try expectString("1", listed.@"@attr".total);

    const Recent = struct { recenttracks: struct { track: []const struct { name: []const u8, loved: ?[]const u8 = null } } };
    const extended = (try t.parse(Recent, try t.request(.GET, "/2.0/?api_key=any&format=json&method=user.getRecentTracks&user=dana&extended=1", &.{}, null))).recenttracks.track;
    try expectString("Hunter", extended[0].name);
    try expectString("0", extended[0].loved.?);
    try expectString("1", extended[1].loved.?);

    const Info = struct { track: struct { userloved: ?[]const u8 = null } };
    const info = "/2.0/?api_key=any&format=json&method=track.getInfo&artist=bj%C3%B6rk&track=j%C3%B3ga";
    try expectString("1", (try t.parse(Info, try t.request(.GET, info ++ "&username=dana", &.{}, null))).track.userloved.?);
    try expectEqual(null, (try t.parse(Info, try t.request(.GET, info, &.{}, null))).track.userloved);
    const History = struct { scrobbles: []const struct { track: struct { title: []const u8, loved: bool } } };
    const history = (try t.parse(History, try t.request(.GET, "/v1/users/dana/scrobbles", &.{}, null))).scrobbles;
    try expect(!history[0].track.loved);
    try expect(history[1].track.loved);

    try expectEqual(200, (try lastfm(t, key, "method=track.unlove&artist=Bj%C3%B6rk&track=J%C3%B3ga")).status);
    // Unloving something unknown is no error and stores nothing.
    try expectEqual(200, (try lastfm(t, key, "method=track.unlove&artist=Nobody&track=Nothing")).status);
    try expectEqual(0, try t.count("select count(*) from loves"));
    try expectEqual(0, try t.count("select count(*) from artists where name = 'Nobody'"));
    try expectEqual(400, (try lastfm(t, key, "method=track.love&artist=Bj%C3%B6rk")).status);
    try expectEqual(403, (try lastfm(t, "00000000000000000000000000000000", "method=track.love&artist=A&track=B")).status);
}

test "loves shape recommendations and are never recommended themselves" {
    const t = try TestApp.start(allocator, .{});
    defer t.deinit();
    const user = try t.user("elif");
    // Artists 1 to 4, each with one track of the same id.
    const conn = try t.pool.acquire();
    for ([_][2][]const u8{ .{ "Loved Rock", "rock" }, .{ "New Rock", "rock" }, .{ "New Jazz", "jazz" }, .{ "Loved Jazz", "jazz" } }) |entry| {
        const ids = try femme.catalog.resolve(conn, .{ .artist = entry[0], .title = "Song", .listened_at = 0 });
        _ = try conn.exec("insert into genres (name) values ($1) on conflict do nothing", .{entry[1]});
        _ = try conn.exec("insert into track_genres select $1, id, 3 from genres where name = $2", .{ ids.track_id, entry[1] });
        _ = try conn.exec("insert into artist_genres select t.artist_id, g.id, 3 from tracks t, genres g where t.id = $1 and g.name = $2", .{ ids.track_id, entry[1] });
    }
    t.pool.release(conn);
    const Recommendations = struct { status: []const u8, items: []const struct { item: struct { name: []const u8, artist: ?[]const u8 = null } } };
    const arena = t.arena.allocator();

    try expectEqual(204, (try t.json(.PUT, "/v1/me/loves/artists/1", user.token, null)).status);
    try expect(try femme.taste.refreshDue(&t.app, arena));
    const artists = try t.parse(Recommendations, try t.json(.GET, "/v1/me/recommendations?kind=artists", user.token, null));
    try expectString("ready", artists.status);
    try expectEqual(1, artists.items.len);
    try expectString("New Rock", artists.items[0].item.name);

    // Loved since the last refresh, by one of its tracks or itself: gone at once.
    try expectEqual(204, (try t.json(.PUT, "/v1/me/loves/tracks/2", user.token, null)).status);
    try expectEqual(0, (try t.parse(Recommendations, try t.json(.GET, "/v1/me/recommendations?kind=artists", user.token, null))).items.len);
    try expectEqual(204, (try t.json(.DELETE, "/v1/me/loves/tracks/2", user.token, null)).status);
    try expectEqual(204, (try t.json(.PUT, "/v1/me/loves/artists/2", user.token, null)).status);
    try expectEqual(0, (try t.parse(Recommendations, try t.json(.GET, "/v1/me/recommendations?kind=artists", user.token, null))).items.len);

    try expectEqual(204, (try t.json(.PUT, "/v1/me/loves/tracks/4", user.token, null)).status);
    try femme.taste.refresh(&t.app, arena, user.id);
    const tracks = (try t.parse(Recommendations, try t.json(.GET, "/v1/me/recommendations?kind=tracks", user.token, null))).items;
    try expectEqual(3, tracks.len);
    for (tracks) |entry| try expect(!std.mem.eql(u8, "Loved Jazz", entry.item.artist.?));
}

test "a love counts as ten plays of shared taste" {
    const t = try TestApp.start(allocator, .{});
    defer t.deinit();
    const played = try t.user("fred");
    const loving = try t.user("gina");
    const now = std.Io.Clock.real.now(std.testing.io).toSeconds() - 100_000;
    const arena = t.arena.allocator();
    for ([_]TestApp.User{ played, loving }) |user| {
        var items: std.ArrayList(femme.scrobbles.Submission) = .empty;
        for (0..20) |i| try items.append(arena, .{ .artist = "X", .title = "T", .listened_at = now + @as(i64, @intCast(i)) });
        // Fred plays Y ten times. Gina loves a track of it instead.
        if (user.id == played.id) for (0..10) |i| try items.append(arena, .{ .artist = "Y", .title = "T", .listened_at = now + @as(i64, @intCast(i)) });
        _ = try femme.scrobbles.submit(&t.app, arena, user.id, .native, items.items);
    }
    const Similarity = struct { shared_taste: ?f64 };
    const path = "/v1/users/gina/similarity";
    try expect((try t.parse(Similarity, try t.json(.GET, path, played.token, null))).shared_taste.? < 100);
    const key = try t.newToken(loving.id, .lastfm);
    try expectEqual(200, (try lastfm(t, key, "method=track.love&artist=Y&track=T")).status);
    try expectEqual(100, (try t.parse(Similarity, try t.json(.GET, path, played.token, null))).shared_taste.?);
}
