const std = @import("std");
const femme = @import("femme");
const harness = @import("harness.zig");

const TestApp = harness.TestApp;
const allocator = std.testing.allocator;
const expect = std.testing.expect;
const expectEqual = std.testing.expectEqual;
const expectString = std.testing.expectEqualStrings;

const Named = struct { id: i64, name: []const u8 };
const Titled = struct { id: i64, title: []const u8 };
const Person = struct { username: []const u8 };
const People = struct { items: []const Person, next: ?i64 };
const Entry = struct { id: i64, title: []const u8, artist: Named, added_by: ?Person };
const Playlist = struct {
    title: []const u8,
    description: ?[]const u8,
    is_private: bool,
    owner: Person,
    members: []const Person,
    your_role: ?[]const u8,
    invite: ?[]const u8,
    tracks: []const Entry,
};
const Listed = struct { items: []const struct { id: i64, title: []const u8, tracks: i64, artists: []const i64, has: ?bool } };

fn path(t: *TestApp, comptime format: []const u8, args: anytype) ![]const u8 {
    return std.fmt.allocPrint(t.arena.allocator(), format, args);
}

fn call(t: *TestApp, method: std.http.Method, at: []const u8, token: ?[]const u8, body: anytype) !u16 {
    return (try t.json(method, at, token, body)).status;
}

fn follow(t: *TestApp, who: TestApp.User, whom: []const u8) !u16 {
    return call(t, .PUT, try path(t, "/v1/me/following/{s}", .{whom}), who.token, null);
}

fn people(t: *TestApp, name: []const u8, side: []const u8, token: ?[]const u8, query: []const u8) !People {
    return t.parse(People, try t.json(.GET, try path(t, "/v1/users/{s}/{s}{s}", .{ name, side, query }), token, null));
}

fn setPrivate(t: *TestApp, user: TestApp.User, is_private: bool) !void {
    try expectEqual(200, try call(t, .PATCH, "/v1/me", user.token, .{ .is_private = is_private }));
}

fn newTrack(t: *TestApp, artist: []const u8, title: []const u8) !i64 {
    const conn = try t.pool.acquire();
    defer t.pool.release(conn);
    return femme.catalog.resolveItem(conn, .tracks, artist, title);
}

fn newPlaylist(t: *TestApp, user: TestApp.User, title: []const u8, is_private: bool) !i64 {
    const made = try t.json(.POST, "/v1/me/playlists", user.token, .{ .title = title, .is_private = is_private });
    try expectEqual(201, made.status);
    return (try t.parse(struct { id: i64 }, made)).id;
}

fn show(t: *TestApp, id: i64, token: ?[]const u8) !Playlist {
    return t.parse(Playlist, try t.json(.GET, try path(t, "/v1/playlists/{d}", .{id}), token, null));
}

fn onTrack(t: *TestApp, method: std.http.Method, id: i64, track: i64, token: ?[]const u8, body: anytype) !u16 {
    return call(t, method, try path(t, "/v1/playlists/{d}/tracks/{d}", .{ id, track }), token, body);
}

fn newInvite(t: *TestApp, id: i64, owner: TestApp.User) ![]const u8 {
    return (try t.parse(struct { invite: []const u8 }, try t.json(.POST, try path(t, "/v1/playlists/{d}/invite", .{id}), owner.token, null))).invite;
}

fn join(t: *TestApp, id: i64, token: []const u8, key: []const u8) !u16 {
    return call(t, .POST, try path(t, "/v1/playlists/{d}/members", .{id}), token, .{ .invite = key });
}

fn titles(t: *TestApp, id: i64, token: ?[]const u8) ![]const u8 {
    var out: std.ArrayList(u8) = .empty;
    for ((try show(t, id, token)).tracks) |track| try out.appendSlice(t.arena.allocator(), track.title);
    return out.items;
}

test "following is one-way, once each, and shows in lists and on the profile" {
    const t = try TestApp.start(allocator, .{});
    defer t.deinit();
    const ada = try t.user("ada");
    const bob = try t.user("bob");
    const eve = try t.user("eve");
    try expectEqual(204, try follow(t, ada, "BOB"));
    try expectEqual(204, try follow(t, ada, "bob"));
    try expectEqual(204, try follow(t, eve, "bob"));
    try expectEqual(400, try follow(t, ada, "ada"));
    try expectEqual(404, try follow(t, ada, "nobody"));
    try expectEqual(403, try call(t, .PUT, "/v1/me/following/bob", try t.newToken(eve.id, .api), null));

    const page = try people(t, "bob", "followers", null, "?limit=1");
    try expectEqual(1, page.items.len);
    try expectString("eve", page.items[0].username);
    const rest = try people(t, "bob", "followers", null, try path(t, "?limit=1&before={d}", .{page.next.?}));
    try expectString("ada", rest.items[0].username);
    try expectEqual(null, rest.next);
    try expectString("bob", (try people(t, "ada", "following", null, "")).items[0].username);
    try expectEqual(0, (try people(t, "bob", "following", null, "")).items.len);

    const Profile = struct { followers: i64, following: i64, you: ?struct { follows: bool, followed_by: bool } };
    const seen = try t.parse(Profile, try t.json(.GET, "/v1/users/bob", ada.token, null));
    try expectEqual(2, seen.followers);
    try expect(seen.you.?.follows and !seen.you.?.followed_by);
    const back = try t.parse(Profile, try t.json(.GET, "/v1/users/ada", bob.token, null));
    try expectEqual(1, back.following);
    try expect(!back.you.?.follows and back.you.?.followed_by);
    for ([_]?[]const u8{ null, bob.token }) |token| try expectEqual(null, (try t.parse(Profile, try t.json(.GET, "/v1/users/bob", token, null))).you);

    try expectEqual(204, try call(t, .DELETE, "/v1/me/following/bob", ada.token, null));
    try expectEqual(1, (try people(t, "bob", "followers", null, "")).items.len);
}

test "a private user is in nobody's lists, counts or activity" {
    const t = try TestApp.start(allocator, .{});
    defer t.deinit();
    const ada = try t.user("ada");
    const pia = try t.user("pia");
    try expectEqual(204, try follow(t, ada, "pia"));
    try expectEqual(204, try follow(t, pia, "ada"));
    _ = try femme.scrobbles.submit(&t.app, t.arena.allocator(), pia.id, .native, &.{.{ .artist = "Secret", .title = "Song", .listened_at = 1_700_000_000 }});
    try setPrivate(t, pia, true);

    for ([_]?[]const u8{ null, ada.token }) |token| for ([_][]const u8{ "followers", "following" }) |side| try expectEqual(0, (try people(t, "ada", side, token, "")).items.len);
    try expectEqual(1, (try people(t, "ada", "followers", pia.token, "")).items.len);
    const profile = (try t.json(.GET, "/v1/users/ada", ada.token, null)).body;
    try expect(std.mem.find(u8, profile, "\"followers\":0,\"following\":0") != null);
    for ([_][]const u8{ "/v1/me/following/activity", "/v1/me/export" }) |at| try expect(std.mem.find(u8, (try t.json(.GET, at, ada.token, null)).body, "pia") == null);
    try expectEqual(404, try follow(t, ada, "pia"));
    try expectEqual(404, try call(t, .GET, "/v1/users/pia/followers", ada.token, null));
    // The same answer with and without such a user.
    for ([_][]const u8{ "nobody", "pia" }) |name| try expectEqual(204, try call(t, .DELETE, try path(t, "/v1/me/following/{s}", .{name}), ada.token, null));
    try setPrivate(t, pia, false);
    try expectEqual(0, (try people(t, "ada", "following", null, "")).items.len);
}

test "activity has who plays now first, then the latest play" {
    const t = try TestApp.start(allocator, .{});
    defer t.deinit();
    const ada = try t.user("ada");
    inline for (.{ "quiet", "early", "late", "live", "stranger" }) |name| {
        const user = try t.user(name);
        if (!std.mem.eql(u8, name, "stranger")) try expectEqual(204, try follow(t, ada, name));
        const at: i64 = if (std.mem.eql(u8, name, "early")) 1_700_000_000 else 1_700_500_000;
        if (!std.mem.eql(u8, name, "quiet")) _ = try femme.scrobbles.submit(&t.app, t.arena.allocator(), user.id, .native, &.{.{ .artist = "A", .title = name, .album = "Al", .listened_at = if (std.mem.eql(u8, name, "live")) 1_600_000_000 else at }});
        if (std.mem.eql(u8, name, "live")) try femme.scrobbles.setNowPlaying(&t.app, t.arena.allocator(), user.id, .{ .artist = "B", .title = "Now", .listened_at = 0 });
    }
    const Activity = struct { items: []const struct { username: []const u8, now_playing: ?struct { track: Titled }, last_play: ?struct { track: Titled, album: ?Titled, listened_at: i64 } } };
    const items = (try t.parse(Activity, try t.json(.GET, "/v1/me/following/activity", ada.token, null))).items;
    try expectEqual(4, items.len);
    for (items, [_][]const u8{ "live", "late", "early", "quiet" }) |item, name| try expectString(name, item.username);
    try expectString("Now", items[0].now_playing.?.track.title);
    try expectEqual(null, items[1].now_playing);
    try expectString("Al", items[1].last_play.?.album.?.title);
    try expectEqual(1_700_000_000, items[2].last_play.?.listened_at);
    try expectEqual(null, items[3].last_play);
    try expectEqual(401, try call(t, .GET, "/v1/me/following/activity", null, null));
}

test "a playlist is made, filled, put in order, changed and deleted" {
    const t = try TestApp.start(allocator, .{});
    defer t.deinit();
    const ada = try t.user("ada");
    const eve = try t.user("eve");
    const id = try newPlaylist(t, ada, "  Night drive ", false);
    var tracks: [4]i64 = undefined;
    for (&tracks, [_][]const u8{ "a", "b", "c", "d" }) |*track, title| {
        track.* = try newTrack(t, "Artist", title);
        try expectEqual(204, try onTrack(t, .PUT, id, track.*, ada.token, null));
    }
    try expectEqual(204, try onTrack(t, .PUT, id, tracks[0], ada.token, null));
    try expectString("abcd", try titles(t, id, null));
    for ([_]struct { usize, i64, []const u8 }{ .{ 3, 1, "dabc" }, .{ 3, 3, "abdc" }, .{ 0, 99, "bdca" }, .{ 2, 3, "bdca" } }) |move| {
        try expectEqual(204, try onTrack(t, .PATCH, id, tracks[move[0]], ada.token, .{ .position = move[1] }));
        try expectString(move[2], try titles(t, id, null));
    }
    try expectEqual(204, try onTrack(t, .DELETE, id, tracks[3], ada.token, null));
    try expectEqual(404, try onTrack(t, .DELETE, id, tracks[3], ada.token, null));
    try expectEqual(404, try onTrack(t, .PATCH, id, tracks[3], ada.token, .{ .position = 1 }));
    try expectEqual(400, try onTrack(t, .PATCH, id, tracks[0], ada.token, .{ .position = 0 }));
    try expectEqual(404, try onTrack(t, .PUT, id, 999_999, ada.token, null));
    try expectEqual(204, try onTrack(t, .PATCH, id, tracks[0], ada.token, .{ .position = 2 }));
    try expectString("bac", try titles(t, id, null));

    // Nobody else changes it.
    const at = try path(t, "/v1/playlists/{d}", .{id});
    try expectEqual(401, try onTrack(t, .PUT, id, tracks[3], null, null));
    for ([_]std.http.Method{ .PUT, .DELETE }) |method| try expectEqual(403, try onTrack(t, method, id, tracks[0], eve.token, null));
    try expectEqual(403, try call(t, .PATCH, at, eve.token, .{ .title = "Mine" }));
    try expectEqual(403, try call(t, .DELETE, at, eve.token, null));
    try expectEqual(403, try call(t, .POST, try path(t, "/v1/playlists/{d}/invite", .{id}), eve.token, null));

    try expectEqual(204, try call(t, .PATCH, at, ada.token, .{ .description = "For the road\r\nhome" }));
    const kept = try show(t, id, null);
    try expectString("Night drive", kept.title);
    try expectString("For the road\nhome", kept.description.?);
    try expectString("ada", kept.tracks[0].added_by.?.username);
    try expectEqual(204, try call(t, .PATCH, at, ada.token, .{ .title = "Day", .description = "" }));
    try expectEqual(null, (try show(t, id, null)).description);
    const long: [101]u8 = @splat('x');
    for ([_][]const u8{ "", " ", "a\nb", "a\u{202e}b", &long }) |bad| {
        try expectEqual(400, try call(t, .PATCH, at, ada.token, .{ .title = bad }));
        try expectEqual(400, try call(t, .POST, "/v1/me/playlists", ada.token, .{ .title = bad }));
    }
    try expectEqual(400, try call(t, .PATCH, at, ada.token, .{ .unknown = 1 }));

    const listed = (try t.parse(Listed, try t.json(.GET, try path(t, "/v1/me/playlists?track={d}", .{tracks[3]}), ada.token, null))).items;
    try expectEqual(false, listed[0].has.?);
    try expectEqual(3, listed[0].tracks);
    try expectEqual(1, listed[0].artists.len);
    try expectEqual(null, (try t.parse(Listed, try t.json(.GET, "/v1/users/ada/playlists", null, null))).items[0].has);

    try expectEqual(204, try call(t, .DELETE, at, ada.token, null));
    try expectEqual(404, try call(t, .GET, at, ada.token, null));
    try expectEqual(0, try t.count("select count(*) from playlist_tracks"));
}

test "a playlist is changed by whoever joined with the invitation, until they leave" {
    const t = try TestApp.start(allocator, .{});
    defer t.deinit();
    const ada = try t.user("ada");
    const bob = try t.user("bob");
    const eve = try t.user("eve");
    const id = try newPlaylist(t, ada, "Ours", true);
    const at = try path(t, "/v1/playlists/{d}", .{id});
    const track = try newTrack(t, "Artist", "Song");
    for ([_]?[]const u8{ null, bob.token }) |token| try expectEqual(404, try call(t, .GET, at, token, null));
    try expectEqual(404, try onTrack(t, .PUT, id, track, bob.token, null));

    const first = try newInvite(t, id, ada);
    const key = try newInvite(t, id, ada);
    try expectEqual(404, try join(t, id, bob.token, first));
    try expectEqual(404, try join(t, id, bob.token, "nonsense\x00"));
    try expectEqual(200, try call(t, .GET, try path(t, "{s}?invite={s}", .{ at, key }), null, null));
    try expectEqual(404, try call(t, .GET, try path(t, "{s}?invite={s}", .{ at, first }), null, null));
    try expectEqual(204, try join(t, id, bob.token, key));
    try expectEqual(204, try join(t, id, bob.token, key));
    try expectEqual(204, try join(t, id, ada.token, key));

    try expectEqual(204, try onTrack(t, .PUT, id, track, bob.token, null));
    const seen = try show(t, id, bob.token);
    try expectString("member", seen.your_role.?);
    try expectEqual(null, seen.invite);
    try expectEqual(1, seen.members.len);
    try expectString("bob", seen.tracks[0].added_by.?.username);
    try expectString(key, (try show(t, id, ada.token)).invite.?);
    for ([_]std.http.Method{ .PATCH, .DELETE }) |method| try expectEqual(403, try call(t, method, at, bob.token, .{ .title = "Bob's" }));
    try expectEqual(1, (try t.parse(Listed, try t.json(.GET, "/v1/me/playlists", bob.token, null))).items.len);
    // Its name is not told to those who may not see it.
    try expectEqual(0, (try t.parse(Listed, try t.json(.GET, "/v1/users/bob/playlists", eve.token, null))).items.len);

    // A public playlist can be seen without the invitation, but not joined.
    try expectEqual(204, try call(t, .DELETE, try path(t, "{s}/invite", .{at}), ada.token, null));
    try expectEqual(204, try call(t, .PATCH, at, ada.token, .{ .is_private = false }));
    for ([_][]const u8{ key, "", "00000000000000000000000000000000" }) |old| try expectEqual(404, try join(t, id, eve.token, old));

    try expectEqual(403, try call(t, .DELETE, try path(t, "{s}/members/bob", .{at}), eve.token, null));
    try expectEqual(204, try call(t, .DELETE, try path(t, "{s}/members/BOB", .{at}), bob.token, null));
    try expectEqual(403, try onTrack(t, .DELETE, id, track, bob.token, null));
    try expectEqual(404, try call(t, .DELETE, try path(t, "{s}/members/bob", .{at}), ada.token, null));
    try expectString("bob", (try show(t, id, null)).tracks[0].added_by.?.username);
    _ = try t.pool.exec("delete from users where username = 'bob'", .{});
    try expectEqual(null, (try show(t, id, null)).tracks[0].added_by);
}

test "a playlist tells nobody about a private user" {
    const t = try TestApp.start(allocator, .{});
    defer t.deinit();
    const ada = try t.user("ada");
    const pia = try t.user("pia");
    const track = try newTrack(t, "Artist", "Song");
    const other = try newTrack(t, "Artist", "Other");
    const shared = try newPlaylist(t, ada, "Shared", false);
    const key = try newInvite(t, shared, ada);
    try expectEqual(204, try join(t, shared, pia.token, key));
    try expectEqual(204, try onTrack(t, .PUT, shared, track, pia.token, null));
    const hers = try newPlaylist(t, pia, "Hers", false);
    const hers_key = try newInvite(t, hers, pia);
    try expectEqual(204, try join(t, hers, ada.token, hers_key));
    try setPrivate(t, pia, true);

    const at = try path(t, "/v1/playlists/{d}", .{shared});
    for ([_]?[]const u8{ null, ada.token }) |token| {
        try expect(std.mem.find(u8, (try t.json(.GET, at, token, null)).body, "pia") == null);
        try expectEqual(404, try call(t, .GET, try path(t, "/v1/playlists/{d}?invite={s}", .{ hers, hers_key }), token, null));
    }
    try expectEqual(1, (try show(t, shared, pia.token)).members.len);
    try expectEqual(403, try onTrack(t, .PUT, shared, other, pia.token, null));
    try expectEqual(404, try onTrack(t, .PUT, hers, other, ada.token, null));
    try expectEqual(204, try onTrack(t, .PUT, hers, other, pia.token, null));
    try expectEqual(1, (try t.parse(Listed, try t.json(.GET, "/v1/me/playlists", pia.token, null))).items.len);
    try expectEqual(1, (try t.parse(Listed, try t.json(.GET, "/v1/me/playlists", ada.token, null))).items.len);
    try expectEqual(404, try call(t, .DELETE, try path(t, "{s}/members/pia", .{at}), ada.token, null));
    try expectEqual(204, try call(t, .DELETE, try path(t, "{s}/members/pia", .{at}), pia.token, null));
    try expectEqual(403, try join(t, shared, pia.token, key));
}

test "joined artists take their tracks along in playlists, each once" {
    const t = try TestApp.start(allocator, .{});
    defer t.deinit();
    const ada = try t.user("ada");
    const mbid = "fab34286-0000-4000-8000-000000000001";
    const old = try newTrack(t, "Ke$ha", "TiK ToK");
    const between = try newTrack(t, "Sasha", "Xpander");
    const right = try newTrack(t, "Kesha", "Tik Tok");
    const blow = try newTrack(t, "Ke$ha", "Blow");
    const both = try newPlaylist(t, ada, "Both", false);
    const one = try newPlaylist(t, ada, "One", false);
    for ([_]i64{ old, between, right, blow }) |track| try expectEqual(204, try onTrack(t, .PUT, both, track, ada.token, null));
    try expectEqual(204, try onTrack(t, .PUT, one, old, ada.token, null));
    _ = try t.pool.exec("update artists set mbid = $1 where name in ('Ke$ha', 'Kesha')", .{mbid});
    {
        const conn = try t.pool.acquire();
        defer t.pool.release(conn);
        try femme.redirects.join(conn, t.arena.allocator(), mbid, "Kesha", &.{"Ke$ha"});
    }
    try expectString("Tik TokXpanderBlow", try titles(t, both, null));
    try expectString("Tik Tok", try titles(t, one, null));
    for ((try show(t, both, null)).tracks, [_][]const u8{ "Kesha", "Sasha", "Kesha" }) |track, name| try expectString(name, track.artist.name);
    // A user's own correction is not for everyone who has the playlist.
    try expectEqual(201, try call(t, .POST, "/v1/me/corrections", ada.token, .{ .kind = "artists", .from = .{ .artist = "Sasha" }, .to = .{ .artist = "DJ Sasha" } }));
    try expectString("Sasha", (try show(t, both, ada.token)).tracks[1].artist.name);
}

test "an export has follows and playlists, and importing it skips them" {
    const t = try TestApp.start(allocator, .{});
    defer t.deinit();
    const ada = try t.user("ada");
    _ = try t.user("bob");
    try expectEqual(204, try follow(t, ada, "bob"));
    const id = try newPlaylist(t, ada, "Mix", true);
    try expectEqual(204, try onTrack(t, .PUT, id, try newTrack(t, "Artist", "Song"), ada.token, null));
    _ = try newPlaylist(t, ada, "Empty", false);
    const exported = (try t.json(.GET, "/v1/me/export", ada.token, null)).body;
    try expectEqual(1 + 1 + 2, std.mem.countScalar(u8, exported, '\n'));
    try expect(std.mem.find(u8, exported, "\"Song\"") != null);
    const file = try std.mem.concat(t.arena.allocator(), u8, &.{ exported, "{\"artist\":\"A\",\"title\":\"T\",\"listened_at\":1700000000}\n" });
    const bearer = try path(t, "Bearer {s}", .{ada.token});
    const result = try t.parse(struct { total: i32, ignored: i32 }, try t.request(.POST, "/v1/me/imports", &.{.{ .name = "authorization", .value = bearer }}, file));
    try expectEqual(1, result.total);
    try expectEqual(0, result.ignored);
}

test "limits hold for follows, playlists, tracks and members" {
    const t = try TestApp.start(allocator, .{});
    defer t.deinit();
    const ada = try t.user("ada");
    const bob = try t.user("bob");
    const id = try newPlaylist(t, ada, "Full", false);
    const key = try newInvite(t, id, ada);
    const track = try newTrack(t, "Artist", "One more");
    _ = try t.pool.exec("insert into users (username, username_key, password_hash) select 'u' || n, 'u' || n, 'unused' from generate_series(1, 2000) n", .{});
    _ = try t.pool.exec("insert into follows (follower_id, followed_id) select $1, id from users where username ~ '^u\\d'", .{ada.id});
    _ = try t.pool.exec("insert into playlists (owner_id, title) select $1, 'p' from generate_series(1, 199)", .{ada.id});
    _ = try t.pool.exec("insert into playlist_members (playlist_id, user_id) select $1, id from users where username ~ '^u\\d' order by id limit 50", .{id});
    _ = try t.pool.exec("insert into tracks (artist_id, title, title_key) select min(id), 't' || n, 't' || n from artists, generate_series(1, 1000) n group by n", .{});
    _ = try t.pool.exec("insert into playlist_tracks (playlist_id, track_id, position) select $1, id, id from tracks where title ~ '^t\\d'", .{id});
    try expectEqual(409, try follow(t, ada, "bob"));
    try expectEqual(204, try follow(t, ada, "u7"));
    try expectEqual(409, try call(t, .POST, "/v1/me/playlists", ada.token, .{ .title = "One more" }));
    try expectEqual(409, try onTrack(t, .PUT, id, track, ada.token, null));
    try expectEqual(409, try join(t, id, bob.token, key));
    _ = try t.pool.exec("update rate_limits set count = 200 where bucket = 'follow:' || $1::bigint", .{ada.id});
    try expectEqual(429, try follow(t, ada, "u7"));
}
