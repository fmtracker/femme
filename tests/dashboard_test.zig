const std = @import("std");
const femme = @import("femme");
const Fake = @import("fake.zig").Fake;
const harness = @import("harness.zig");

const TestApp = harness.TestApp;
const User = TestApp.User;
const allocator = std.testing.allocator;
const expect = std.testing.expect;
const expectEqual = std.testing.expectEqual;
const expectString = std.testing.expectEqualStrings;

const Id = struct { id: i64 };
const Method = std.http.Method;

fn path(t: *TestApp, comptime format: []const u8, args: anytype) ![]const u8 {
    return std.fmt.allocPrint(t.arena.allocator(), format, args);
}

fn role(t: *TestApp, user: User, name: []const u8) !void {
    _ = try t.pool.exec("update users set role = $2 where id = $1", .{ user.id, name });
}

fn play(t: *TestApp, user: User, artist: []const u8, title: []const u8, album: []const u8, at: i64) !void {
    try expectEqual(200, (try t.json(.POST, "/v1/scrobbles", user.token, .{ .scrobbles = .{.{ .artist = artist, .title = title, .album = album, .listened_at = at }} })).status);
}

fn idOf(t: *TestApp, comptime sql: []const u8, name: []const u8) !i64 {
    var row = (try t.pool.row(sql, .{name})) orelse return error.NoSuchRow;
    const value = try row.get(i64, 0);
    try row.deinit();
    return value;
}

const track_id = "select id from tracks where title = $1";
const album_id = "select id from albums where title = $1";
const artist_id = "select id from artists where name = $1";

test "moderators handle content and suspensions, and nothing that is for owners" {
    const t = try TestApp.start(allocator, .{});
    defer t.deinit();
    const owner = try t.user("owner");
    const mod = try t.user("mod");
    const other = try t.user("other");
    _ = try t.user("ada");
    try role(t, owner, "owner");
    try role(t, mod, "moderator");

    const for_owners = [_]struct { Method, []const u8 }{
        .{ .GET, "/v1/admin/admins" },           .{ .PUT, "/v1/admin/admins/mod" },          .{ .DELETE, "/v1/admin/admins/owner" },
        .{ .GET, "/v1/admin/settings" },         .{ .PATCH, "/v1/admin/settings" },          .{ .GET, "/v1/admin/log" },
        .{ .PATCH, "/v1/admin/users/ada" },      .{ .DELETE, "/v1/admin/users/ada" },        .{ .POST, "/v1/admin/users/ada/sign-out" },
        .{ .POST, "/v1/admin/users/ada/reset" }, .{ .GET, "/v1/admin/artists/1" },           .{ .GET, "/v1/admin/albums/1" },
        .{ .GET, "/v1/admin/tracks/1" },         .{ .PATCH, "/v1/admin/artists/1" },         .{ .PATCH, "/v1/admin/albums/1" },
        .{ .PATCH, "/v1/admin/tracks/1" },       .{ .POST, "/v1/admin/artists/1/merge" },    .{ .POST, "/v1/admin/albums/1/merge" },
        .{ .POST, "/v1/admin/tracks/1/merge" },  .{ .POST, "/v1/admin/artists/1/split" },    .{ .POST, "/v1/admin/artists/1/lookup" },
        .{ .POST, "/v1/admin/tracks/1/lookup" }, .{ .PUT, "/v1/admin/artists/1/picture" },   .{ .DELETE, "/v1/admin/artists/1/picture" },
        .{ .PUT, "/v1/admin/albums/1/picture" }, .{ .DELETE, "/v1/admin/albums/1/picture" },
    };
    for (for_owners) |route| {
        try expectEqual(403, (try t.json(route[0], route[1], mod.token, null)).status);
        try expectEqual(403, (try t.json(route[0], route[1], other.token, null)).status);
        try expectEqual(401, (try t.json(route[0], route[1], null, null)).status);
    }
    const for_both = [_]struct { Method, []const u8 }{
        .{ .GET, "/v1/admin/overview" }, .{ .GET, "/v1/admin/users" },     .{ .GET, "/v1/admin/users/ada" },
        .{ .GET, "/v1/admin/shouts" },   .{ .GET, "/v1/admin/playlists" }, .{ .GET, "/v1/admin/apps" },
    };
    for (for_both) |route| {
        for ([_]User{ owner, mod }) |admin| try expectEqual(200, (try t.json(route[0], route[1], admin.token, null)).status);
        try expectEqual(403, (try t.json(route[0], route[1], other.token, null)).status);
        try expectEqual(401, (try t.json(route[0], route[1], null, null)).status);
    }
    for ([_]struct { Method, []const u8 }{ .{ .DELETE, "/v1/admin/shouts/1" }, .{ .PATCH, "/v1/admin/playlists/1" }, .{ .DELETE, "/v1/admin/playlists/1" }, .{ .DELETE, "/v1/admin/apps/1" }, .{ .PUT, "/v1/admin/users/ada/suspension" }, .{ .DELETE, "/v1/admin/users/ada/avatar" } }) |route|
        try expectEqual(403, (try t.json(route[0], route[1], other.token, null)).status);

    // Not against those above or beside them, or themselves.
    try expectEqual(403, (try t.json(.PUT, "/v1/admin/users/owner/suspension", mod.token, .{ .reason = "" })).status);
    try expectEqual(403, (try t.json(.DELETE, "/v1/admin/users/owner/avatar", mod.token, null)).status);
    try expectEqual(409, (try t.json(.PUT, "/v1/admin/users/mod/suspension", mod.token, .{ .reason = "" })).status);
    try expectEqual(0, try t.count("select count(*) from users where suspended_at is not null"));
}

test "a suspended account is gone for everyone, and comes back as it was" {
    const t = try TestApp.start(allocator, .{});
    defer t.deinit();
    const mod = try t.user("mod");
    const ada = try t.user("ada");
    const bob = try t.user("bob");
    try role(t, mod, "moderator");
    const player = try t.newToken(ada.id, .api);
    try expectEqual(200, (try t.json(.PATCH, "/v1/me", bob.token, .{ .is_private = true })).status);

    for ([_][]const u8{ "ada", "bob" }) |name| try expectEqual(204, (try t.json(.PUT, try path(t, "/v1/admin/users/{s}/suspension", .{name}), mod.token, .{ .reason = "spam" })).status);
    // Again changes only the reason, and not what the account was before.
    try expectEqual(204, (try t.json(.PUT, "/v1/admin/users/ada/suspension", mod.token, .{ .reason = "more spam" })).status);
    for ([_][]const u8{ ada.token, player }) |token| try expectEqual(401, (try t.json(.GET, "/v1/me", token, null)).status);
    try expectEqual(401, (try t.json(.POST, "/v1/scrobbles", player, .{ .scrobbles = .{.{ .artist = "A", .title = "T", .listened_at = 1_700_000_000 }} })).status);
    try expectEqual(404, (try t.json(.GET, "/v1/users/ada", mod.token, null)).status);
    const Row = struct { suspended_reason: ?[]const u8, is_private: bool };
    const row = try t.parse(Row, try t.json(.GET, "/v1/admin/users/ada", mod.token, null));
    try expectString("more spam", row.suspended_reason.?);
    try expectEqual(false, row.is_private);

    for ([_][]const u8{ "ada", "bob" }) |name| try expectEqual(204, (try t.json(.DELETE, try path(t, "/v1/admin/users/{s}/suspension", .{name}), mod.token, null)).status);
    for ([_][]const u8{ ada.token, player, bob.token }) |token| try expectEqual(200, (try t.json(.GET, "/v1/me", token, null)).status);
    try expectEqual(200, (try t.json(.GET, "/v1/users/ada", null, null)).status);
    try expectEqual(404, (try t.json(.GET, "/v1/users/bob", null, null)).status);
}

test "someone suspended learns why with the right password only, and gets no session" {
    const t = try TestApp.start(allocator, .{});
    defer t.deinit();
    const password = "correct horse";
    try expectEqual(201, (try t.json(.POST, "/v1/auth/register", null, .{ .username = "ada", .password = password })).status);
    const mod = try t.user("mod");
    try role(t, mod, "moderator");
    try expectEqual(204, (try t.json(.PUT, "/v1/admin/users/ada/suspension", mod.token, .{ .reason = "spam" })).status);
    const right = try t.json(.POST, "/v1/auth/login", null, .{ .username = "ada", .password = password });
    try expectEqual(403, right.status);
    try expect(std.mem.find(u8, right.body, "this account is suspended: spam") != null);
    const wrong = try t.json(.POST, "/v1/auth/login", null, .{ .username = "ada", .password = "wrong horse" });
    try expectEqual(401, wrong.status);
    try expect(std.mem.find(u8, wrong.body, "suspended") == null);
}

test "a reset link sets a password once, for a day, and ends all access" {
    const t = try TestApp.start(allocator, .{});
    defer t.deinit();
    const owner = try t.user("owner");
    try role(t, owner, "owner");
    try expectEqual(201, (try t.json(.POST, "/v1/auth/register", null, .{ .username = "ada", .password = "old password" })).status);
    const ada = try idOf(t, "select id from users where username = $1", "ada");
    const player = try t.newToken(ada, .api);
    const Link = struct { token: []const u8 };
    const first = try t.parse(Link, try t.json(.POST, "/v1/admin/users/ada/reset", owner.token, null));
    const made = try t.json(.POST, "/v1/admin/users/ada/reset", owner.token, null);
    try expectEqual(201, made.status);
    const link = try t.parse(Link, made);

    const reset = "/v1/auth/reset";
    try expectEqual(404, (try t.json(.POST, reset, null, .{ .token = first.token, .new_password = "new password" })).status);
    try expectEqual(400, (try t.json(.POST, reset, null, .{ .token = link.token, .new_password = "short" })).status);
    _ = try t.pool.exec("update password_resets set expires_at = now() - interval '1 second'", .{});
    try expectEqual(404, (try t.json(.POST, reset, null, .{ .token = link.token, .new_password = "new password" })).status);
    _ = try t.pool.exec("update password_resets set expires_at = now() + interval '1 minute'", .{});
    try expectEqual(204, (try t.json(.POST, reset, null, .{ .token = link.token, .new_password = "new password" })).status);
    try expectEqual(404, (try t.json(.POST, reset, null, .{ .token = link.token, .new_password = "third password" })).status);
    try expectEqual(401, (try t.json(.GET, "/v1/me", player, null)).status);
    try expectEqual(401, (try t.json(.POST, "/v1/auth/login", null, .{ .username = "ada", .password = "old password" })).status);
    try expectEqual(200, (try t.json(.POST, "/v1/auth/login", null, .{ .username = "ada", .password = "new password" })).status);
}

test "admins see how much a private user has, and nothing of what it is" {
    const t = try TestApp.start(allocator, .{});
    defer t.deinit();
    const owner = try t.user("owner");
    const ada = try t.user("ada");
    try role(t, owner, "owner");
    try play(t, ada, "Secret Artist", "Secret Track", "Secret Album", 1_700_000_000);
    try expectEqual(201, (try t.json(.POST, "/v1/users/owner/shouts", ada.token, .{ .body = "secret shout" })).status);
    try expectEqual(201, (try t.json(.POST, "/v1/me/playlists", ada.token, .{ .title = "secret playlist" })).status);
    const lists = [_][]const u8{ "/v1/admin/shouts", "/v1/admin/playlists", "/v1/admin/users/ada" };
    try expect(std.mem.find(u8, (try t.json(.GET, lists[0], owner.token, null)).body, "secret shout") != null);
    const shout = try t.count("select id from shouts");

    try expectEqual(200, (try t.json(.PATCH, "/v1/me", ada.token, .{ .is_private = true })).status);
    for (lists) |one| try expect(std.ascii.findIgnoreCase((try t.json(.GET, one, owner.token, null)).body, "secret") == null);
    try expectEqual(404, (try t.json(.DELETE, try path(t, "/v1/admin/shouts/{d}", .{shout}), owner.token, null)).status);
    const Counts = struct { is_private: bool, plays: i64, shouts: i64, playlists: i64 };
    try expectEqual(Counts{ .is_private = true, .plays = 1, .shouts = 1, .playlists = 1 }, try t.parse(Counts, try t.json(.GET, "/v1/admin/users/ada", owner.token, null)));
    try expectEqual(404, (try t.json(.GET, "/v1/users/ada", owner.token, null)).status);
    // Nor through the numbers of what was played.
    const Plays = struct { plays: i64 };
    for ([_][]const u8{
        try path(t, "/v1/admin/artists/{d}", .{try idOf(t, artist_id, "Secret Artist")}),
        try path(t, "/v1/admin/albums/{d}", .{try idOf(t, album_id, "Secret Album")}),
        try path(t, "/v1/admin/tracks/{d}", .{try idOf(t, track_id, "Secret Track")}),
    }) |item| try expectEqual(0, (try t.parse(Plays, try t.json(.GET, item, owner.token, null))).plays);
}

test "settings hold at once, within their bounds, all or none" {
    const t = try TestApp.start(allocator, .{});
    defer t.deinit();
    const owner = try t.user("owner");
    try role(t, owner, "owner");
    const settings = "/v1/admin/settings";
    try expectEqual(204, (try t.json(.PATCH, settings, owner.token, .{ .changes = .{ .shout_length = 5, .sign_ups = false, .site_name = " My site ", .banner_text = "Down on Sunday", .banner_link = "/charts" } })).status);
    try expectEqual(400, (try t.json(.POST, "/v1/users/owner/shouts", owner.token, .{ .body = "123456" })).status);
    try expectEqual(201, (try t.json(.POST, "/v1/users/owner/shouts", owner.token, .{ .body = "12345" })).status);
    try expectEqual(403, (try t.json(.POST, "/v1/auth/register", null, .{ .username = "ada", .password = "a password" })).status);
    const Site = struct { name: []const u8, banner: ?struct { text: []const u8, link: ?[]const u8 }, features: struct { sign_ups: bool, shouts: bool }, limits: struct { shout_length: i64 } };
    const site = try t.parse(Site, try t.json(.GET, "/v1/site", null, null));
    try expectString("My site", site.name);
    try expectString("/charts", site.banner.?.link.?);
    try expectEqual(false, site.features.sign_ups);
    try expectEqual(true, site.features.shouts);
    try expectEqual(5, site.limits.shout_length);

    try expectEqual(400, (try t.json(.PATCH, settings, owner.token, .{ .changes = .{ .shout_length = 50, .following = -1 } })).status);
    try expectEqual(400, (try t.json(.PATCH, settings, owner.token, .{ .changes = .{ .shout_length = 0 } })).status);
    try expectEqual(400, (try t.json(.PATCH, settings, owner.token, .{ .changes = .{ .shout_length = "50" } })).status);
    try expectEqual(400, (try t.json(.PATCH, settings, owner.token, .{ .changes = .{ .site_name = "" } })).status);
    try expectEqual(400, (try t.json(.PATCH, settings, owner.token, .{ .changes = .{ .banner_link = "javascript:alert(1)" } })).status);
    try expectEqual(400, (try t.json(.PATCH, settings, owner.token, .{ .changes = .{ .database_url = "x" } })).status);
    try expectEqual(400, (try t.json(.PATCH, settings, owner.token, .{ .changes = .{ .nothing = null } })).status);
    try expectEqual(5, t.app.values().shout_length);

    try expectEqual(204, (try t.json(.PATCH, settings, owner.token, .{ .changes = .{ .shout_length = null, .sign_ups = null, .site_name = null, .banner_text = "" } })).status);
    const back = try t.parse(Site, try t.json(.GET, "/v1/site", null, null));
    try expectString("fmtracker", back.name);
    try expect(back.banner == null);
    try expectEqual(1000, back.limits.shout_length);
    try expectEqual(201, (try t.json(.POST, "/v1/auth/register", null, .{ .username = "ada", .password = "a password" })).status);
}

test "what is turned off takes nothing new, and what is there stays" {
    const t = try TestApp.start(allocator, .{});
    defer t.deinit();
    const owner = try t.user("owner");
    try role(t, owner, "owner");
    const made = try t.parse(Id, try t.json(.POST, "/v1/me/playlists", owner.token, .{ .title = "Mine" }));
    try expectEqual(204, (try t.json(.PATCH, "/v1/admin/settings", owner.token, .{ .changes = .{ .shouts = false, .playlists = false, .imports = false, .pictures = false, .apps = false } })).status);
    try expectEqual(403, (try t.json(.POST, "/v1/users/owner/shouts", owner.token, .{ .body = "hi" })).status);
    try expectEqual(403, (try t.json(.POST, "/v1/me/playlists", owner.token, .{ .title = "More" })).status);
    try expectEqual(403, (try t.json(.POST, "/v1/me/imports", owner.token, .{ .x = 1 })).status);
    try expectEqual(403, (try t.json(.PUT, "/v1/me/avatar", owner.token, .{ .x = 1 })).status);
    try expectEqual(403, (try t.json(.POST, "/v1/me/apps", owner.token, .{ .name = "App", .redirect_uris = .{} })).status);
    try expectEqual(200, (try t.json(.GET, try path(t, "/v1/playlists/{d}", .{made.id}), null, null)).status);
}

test "a renamed or merged track keeps its plays, and its old name leads to it" {
    const t = try TestApp.start(allocator, .{});
    defer t.deinit();
    const owner = try t.user("owner");
    const ada = try t.user("ada");
    try role(t, owner, "owner");
    try play(t, ada, "Burial", "Arcangel", "Untrue", 1_700_000_000);
    try play(t, ada, "Burial", "Near Dark", "Untruee", 1_700_001_000);
    try play(t, ada, "Portishead", "Roads", "Dummy", 1_700_002_000);
    const track = try idOf(t, track_id, "Arcangel");
    const url = try path(t, "/v1/admin/tracks/{d}", .{track});
    try expectEqual(409, (try t.json(.PATCH, url, owner.token, .{ .title = "Near Dark" })).status);
    try expectEqual(400, (try t.json(.PATCH, url, owner.token, .{ .release_year = 99 })).status);
    try expectEqual(track, (try t.parse(Id, try t.json(.PATCH, url, owner.token, .{ .title = "Archangel", .release_year = 2007, .genres = .{ "Dubstep", "ambient" } }))).id);
    try play(t, ada, "Burial", "ARCANGEL", "Untrue", 1_700_003_000);
    const Track = struct { title: []const u8, release_year: ?i32, genres: []const []const u8, fixed: bool, plays: i64, other_names: []const struct { name: []const u8 } };
    const shown = try t.parse(Track, try t.json(.GET, url, owner.token, null));
    try expectString("Archangel", shown.title);
    try expectEqual(2007, shown.release_year);
    try expectString("dubstep", shown.genres[0]);
    try expectEqual(true, shown.fixed);
    try expectEqual(2, shown.plays);
    try expectString("Arcangel", shown.other_names[0].name);

    // An album, into another one. Then a play under the wrong name finds the right one.
    const wrong = try idOf(t, album_id, "Untruee");
    const right = try idOf(t, album_id, "Untrue");
    try expectEqual(409, (try t.json(.POST, try path(t, "/v1/admin/albums/{d}/merge", .{wrong}), owner.token, .{ .into = try idOf(t, album_id, "Dummy") })).status);
    try expectEqual(409, (try t.json(.POST, try path(t, "/v1/admin/albums/{d}/merge", .{wrong}), owner.token, .{ .into = wrong })).status);
    try expectEqual(404, (try t.json(.POST, try path(t, "/v1/admin/albums/{d}/merge", .{wrong}), owner.token, .{ .into = 999_999 })).status);
    try expectEqual(200, (try t.json(.POST, try path(t, "/v1/admin/albums/{d}/merge", .{wrong}), owner.token, .{ .into = right })).status);
    try play(t, ada, "Burial", "Etched Headplate", "Untruee", 1_700_004_000);
    try expectEqual(2, try t.count("select count(*) from albums"));
    try expectEqual(4, (try t.parse(Track, .{ .status = 200, .head = "", .body = try path(t, "{{\"title\":\"\",\"release_year\":null,\"genres\":[],\"fixed\":false,\"other_names\":[],\"plays\":{d}}}", .{try t.count("select count(*) from scrobbles s join albums a on a.id = s.album_id where a.title = 'Untrue'")}) })).plays);

    // And a track that is loved, with a play at the same second as the one it goes into.
    try play(t, ada, "Burial", "Near Darkk", "Untrue", 1_700_001_000);
    const twice = try idOf(t, track_id, "Near Darkk");
    const near = try idOf(t, track_id, "Near Dark");
    try expectEqual(204, (try t.json(.PUT, try path(t, "/v1/me/loves/tracks/{d}", .{twice}), ada.token, null)).status);
    try expectEqual(near, (try t.parse(Id, try t.json(.POST, try path(t, "/v1/admin/tracks/{d}/merge", .{twice}), owner.token, .{ .into = near }))).id);
    try expectEqual(1, try t.count("select count(*) from scrobbles s join tracks x on x.id = s.track_id where x.title = 'Near Dark'"));
    try expectEqual(1, try t.count("select count(*) from loves l join tracks x on x.id = l.item_id where l.kind = 'tracks' and x.title = 'Near Dark'"));
    try expectEqual(0, try t.count("select count(*) from tracks where title = 'Near Darkk'"));
}

test "a renamed artist takes everything along, and other names split off again" {
    const t = try TestApp.start(allocator, .{});
    defer t.deinit();
    const owner = try t.user("owner");
    const ada = try t.user("ada");
    try role(t, owner, "owner");
    try play(t, ada, "Bjork", "Joga", "Homogenic", 1_700_000_000);
    try play(t, ada, "Burial", "Archangel", "Untrue", 1_700_001_000);
    const old = try idOf(t, artist_id, "Bjork");
    try expectEqual(409, (try t.json(.PATCH, try path(t, "/v1/admin/artists/{d}", .{old}), owner.token, .{ .name = "burial" })).status);
    const edited = try t.json(.PATCH, try path(t, "/v1/admin/artists/{d}", .{old}), owner.token, .{ .name = "Björk", .country = "IS", .genres = .{"art pop"} });
    try expectEqual(200, edited.status);
    const new = (try t.parse(Id, edited)).id;
    try play(t, ada, "Bjork", "Hunter", "Homogenic", 1_700_002_000);
    const Artist = struct { id: i64, name: []const u8, country: ?[]const u8, genres: []const []const u8, plays: i64, other_names: []const struct { id: i64, name: []const u8 } };
    const shown = try t.parse(Artist, try t.json(.GET, try path(t, "/v1/admin/artists/{d}", .{old}), owner.token, null));
    try expectEqual(new, shown.id);
    try expectString("Björk", shown.name);
    try expectString("IS", shown.country.?);
    try expectString("art pop", shown.genres[0]);
    try expectEqual(2, shown.plays);
    try expectEqual(old, shown.other_names[0].id);
    // The track had no genres of its own.
    try expectEqual(1, try t.count("select count(*) from track_genres tg join tracks t on t.id = tg.track_id where t.title = 'Joga'"));

    const burial = try idOf(t, artist_id, "Burial");
    try expectEqual(new, (try t.parse(Id, try t.json(.POST, try path(t, "/v1/admin/artists/{d}/merge", .{burial}), owner.token, .{ .into = new }))).id);
    try expectEqual(3, (try t.parse(Artist, try t.json(.GET, try path(t, "/v1/admin/artists/{d}", .{new}), owner.token, null))).plays);
    try expectEqual(204, (try t.json(.POST, try path(t, "/v1/admin/artists/{d}/split", .{burial}), owner.token, null)).status);
    try expectEqual(404, (try t.json(.POST, try path(t, "/v1/admin/artists/{d}/split", .{burial}), owner.token, null)).status);
    try expectEqual(1, (try t.parse(Artist, try t.json(.GET, try path(t, "/v1/admin/artists/{d}", .{burial}), owner.token, null))).plays);
}

test "a correction to an old title leads to what an owner made of it" {
    const t = try TestApp.start(allocator, .{});
    defer t.deinit();
    const owner = try t.user("owner");
    const ada = try t.user("ada");
    try role(t, owner, "owner");
    try play(t, ada, "Burial", "Arcangel", "Untrue", 1_700_000_000);
    try play(t, ada, "Burial", "Arcangl", "Untrue", 1_700_001_000);
    try expectEqual(200, (try t.json(.PATCH, try path(t, "/v1/admin/tracks/{d}", .{try idOf(t, track_id, "Arcangel")}), owner.token, .{ .title = "Archangel" })).status);
    for ([_][]const u8{ "Arcangl", "Archangel" }) |from|
        try expectEqual(201, (try t.json(.POST, "/v1/me/corrections", ada.token, .{ .kind = "tracks", .from = .{ .artist = "Burial", .title = from }, .to = .{ .artist = "Burial", .title = "Arcangel" } })).status);
    try play(t, ada, "Burial", "Arcangel", "Untrue", 1_700_002_000);
    try expectEqual(0, try t.count("select count(*) from tracks where title = 'Arcangel'"));
    try expectEqual(3, try t.count("select count(*) from scrobbles s join tracks x on x.id = s.track_id where x.title = 'Archangel'"));
}

test "an artist goes back to an old name, and a split finds titles that changed since" {
    const t = try TestApp.start(allocator, .{});
    defer t.deinit();
    const owner = try t.user("owner");
    const ada = try t.user("ada");
    try role(t, owner, "owner");
    try play(t, ada, "Burial", "Archangel", "Untrue", 1_700_000_000);
    const first = try idOf(t, artist_id, "Burial");
    const second = (try t.parse(Id, try t.json(.PATCH, try path(t, "/v1/admin/artists/{d}", .{first}), owner.token, .{ .name = "Buriall", .country = "GB" }))).id;
    try play(t, ada, "Buriall", "Near Dark", "Untrue", 1_700_001_000);
    const back = (try t.parse(Id, try t.json(.PATCH, try path(t, "/v1/admin/artists/{d}", .{second}), owner.token, .{ .name = "Burial" }))).id;
    try expectEqual(first, back);
    const Artist = struct { name: []const u8, country: ?[]const u8, plays: i64 };
    const shown = try t.parse(Artist, try t.json(.GET, try path(t, "/v1/admin/artists/{d}", .{second}), owner.token, null));
    try expectString("Burial", shown.name);
    try expectString("GB", shown.country.?);
    try expectEqual(2, shown.plays);

    try play(t, ada, "Bjork", "Joga", "Homogenic", 1_700_002_000);
    try play(t, ada, "Björk", "Hunter", "Homogenic", 1_700_003_000);
    const bjork = try idOf(t, artist_id, "Bjork");
    try expectEqual(200, (try t.json(.POST, try path(t, "/v1/admin/artists/{d}/merge", .{bjork}), owner.token, .{ .into = try idOf(t, artist_id, "Björk") })).status);
    try expectEqual(200, (try t.json(.PATCH, try path(t, "/v1/admin/tracks/{d}", .{try idOf(t, track_id, "Joga")}), owner.token, .{ .title = "Jóga" })).status);
    try expectEqual(204, (try t.json(.POST, try path(t, "/v1/admin/artists/{d}/split", .{bjork}), owner.token, null)).status);
    try expectEqual(1, (try t.parse(Artist, try t.json(.GET, try path(t, "/v1/admin/artists/{d}", .{bjork}), owner.token, null))).plays);
    // Without an id of MusicBrainz it waits for a track to give it one.
    try expectEqual(0, try t.count("select count(*) from artists where enrich_state = 'pending' and mbid is null"));
}

test "a lookup of another name leaves an artist alone that an owner has set" {
    const mbid = "b10bbbfc-cf9e-42e0-be17-e2c3e1d2600d";
    const upstream = try Fake.start(allocator, &.{.{ .match = "/ws/2/artist/", .body = "{\"id\":\"" ++ mbid ++ "\",\"name\":\"The Beatles\",\"country\":\"GB\",\"aliases\":[{\"name\":\"Beatles\"},{\"name\":\"Beatles, The\"}],\"genres\":[{\"name\":\"rock\",\"count\":9}]}" }});
    defer upstream.deinit();
    const t = try TestApp.start(allocator, .{ .mb_public_url = upstream.url });
    defer t.deinit();
    const owner = try t.user("owner");
    try role(t, owner, "owner");
    for ([_][]const u8{ "The Beatles", "Beatles", "Beatles, The" }, 0..) |name, i| try play(t, owner, name, "Help", "Help", 1_700_000_000 + @as(i64, @intCast(i)) * 1000);
    const names = [_]struct { []const u8, []const u8 }{ .{ "The Beatles", "beat" }, .{ "Beatles, The", "mersey" } };
    for (names) |one| try expectEqual(200, (try t.json(.PATCH, try path(t, "/v1/admin/artists/{d}", .{try idOf(t, artist_id, one[0])}), owner.token, .{ .mbid = mbid, .country = "SE", .genres = .{one[1]} })).status);
    _ = try t.pool.exec("update tracks set enrich_state = 'done'", .{});
    _ = try t.pool.exec("update artists set mbid = $1, enrich_state = 'pending', enrich_after = now() where name = 'Beatles'", .{mbid});
    var enricher: femme.enrich.Enricher = .init(&t.app);
    var arena: std.heap.ArenaAllocator = .init(allocator);
    defer arena.deinit();
    for (0..10) |_| _ = try enricher.tick(arena.allocator());
    // The one nobody set became another name of the right one. The two that were set are as they were.
    try expectEqual(1, try t.count("select count(*) from artists where redirect_id is not null"));
    try expectEqual(2, try t.count("select count(*) from artists where redirect_id is null and country = 'SE' and enrich_state = 'fixed'"));
    try expectEqual(0, try t.count("select count(*) from artist_genres ag join genres g on g.id = ag.genre_id where g.name = 'rock'"));
}

test "a site is never without an owner who can act" {
    const t = try TestApp.start(allocator, .{});
    defer t.deinit();
    const password = "correct horse";
    const Session = struct { token: []const u8 };
    var tokens: [2][]const u8 = undefined;
    for ([_][]const u8{ "ada", "bob" }, &tokens) |name, *token| token.* = (try t.parse(Session, try t.json(.POST, "/v1/auth/register", null, .{ .username = name, .password = password }))).token;
    _ = try t.pool.exec("update users set role = 'owner'", .{});
    try expectEqual(204, (try t.json(.PUT, "/v1/admin/users/bob/suspension", tokens[0], .{ .reason = "" })).status);
    try expectEqual(409, (try t.json(.DELETE, "/v1/admin/admins/ada", tokens[0], null)).status);
    try expectEqual(409, (try t.json(.DELETE, "/v1/me", tokens[0], .{ .password = password })).status);
    // One who is suspended can lose the role all the same.
    try expectEqual(204, (try t.json(.DELETE, "/v1/admin/admins/bob", tokens[0], null)).status);
    try expectEqual(204, (try t.json(.DELETE, "/v1/admin/users/bob/suspension", tokens[0], null)).status);
    try expectEqual(204, (try t.json(.DELETE, "/v1/me", tokens[1], .{ .password = password })).status);
    try expectEqual(1, try t.count("select count(*) from users"));
}

test "a picture an owner sets shows in place of the found one" {
    const t = try TestApp.start(allocator, .{});
    defer t.deinit();
    const owner = try t.user("owner");
    try role(t, owner, "owner");
    try play(t, owner, "Burial", "Archangel", "Untrue", 1_700_000_000);
    const album = try idOf(t, album_id, "Untrue");
    const picture = try path(t, "/v1/admin/albums/{d}/picture", .{album});
    const shown = try path(t, "/v1/art/albums/{d}", .{album});
    const headers = [_]std.http.Header{.{ .name = "authorization", .value = try path(t, "Bearer {s}", .{owner.token}) }};
    const png = "\x89PNG\r\n\x1a\n-pixels";
    try expectEqual(400, (try t.request(.PUT, picture, &headers, "no image")).status);
    try expectEqual(204, (try t.request(.PUT, picture, &headers, png)).status);
    try expectString(png, (try t.request(.GET, shown, &.{}, null)).body);
    try expectEqual(204, (try t.request(.DELETE, picture, &headers, null)).status);
    try expectString("placeholder", (try t.request(.GET, shown, &.{}, null)).header("x-art-source").?);
}

test "accounts and content are changed and removed, and the log tells who did it" {
    const t = try TestApp.start(allocator, .{});
    defer t.deinit();
    const owner = try t.user("owner");
    const mod = try t.user("mod");
    const ada = try t.user("ada");
    try role(t, owner, "owner");
    try role(t, mod, "moderator");
    const shout = try t.parse(Id, try t.json(.POST, "/v1/users/owner/shouts", ada.token, .{ .body = "buy this" }));
    const playlist = try t.parse(Id, try t.json(.POST, "/v1/me/playlists", ada.token, .{ .title = "Buy this" }));
    const app = try t.parse(Id, try t.json(.POST, "/v1/me/apps", ada.token, .{ .name = "Buyer", .redirect_uris = .{} }));

    try expectEqual(204, (try t.json(.DELETE, try path(t, "/v1/admin/shouts/{d}", .{shout.id}), mod.token, null)).status);
    try expectEqual(204, (try t.json(.PATCH, try path(t, "/v1/admin/playlists/{d}", .{playlist.id}), mod.token, .{ .title = "Playlist" })).status);
    try expectEqual(204, (try t.json(.DELETE, try path(t, "/v1/admin/playlists/{d}", .{playlist.id}), mod.token, null)).status);
    try expectEqual(204, (try t.json(.DELETE, try path(t, "/v1/admin/apps/{d}", .{app.id}), mod.token, null)).status);
    try expectEqual(0, try t.count("select (select count(*) from shouts) + (select count(*) from playlists) + (select count(*) from apps)"));

    try expectEqual(400, (try t.json(.PATCH, "/v1/admin/users/ada", owner.token, .{ .country = "ZZ" })).status);
    try expectEqual(409, (try t.json(.PATCH, "/v1/admin/users/ada", owner.token, .{ .username = "MOD" })).status);
    try expectEqual(204, (try t.json(.PATCH, "/v1/admin/users/ada", owner.token, .{ .username = "ada2", .display_name = "Ada", .about = "", .accent = "#ff8040" })).status);
    const Me = struct { username: []const u8, display_name: ?[]const u8, accent: ?[]const u8 };
    const me = try t.parse(Me, try t.json(.GET, "/v1/me", ada.token, null));
    try expectString("ada2", me.username);
    try expectString("Ada", me.display_name.?);
    try expectString("#ff8040", me.accent.?);
    try expectEqual(204, (try t.json(.POST, "/v1/admin/users/ada2/sign-out", owner.token, null)).status);
    try expectEqual(401, (try t.json(.GET, "/v1/me", ada.token, null)).status);

    for ([_][]const u8{ "owner", "mod" }) |name| try expectEqual(409, (try t.json(.DELETE, try path(t, "/v1/admin/users/{s}", .{name}), owner.token, null)).status);
    try expectEqual(204, (try t.json(.DELETE, "/v1/admin/users/ada2", owner.token, null)).status);
    try expectEqual(404, (try t.json(.GET, "/v1/admin/users/ada2", owner.token, null)).status);

    const Log = struct { items: []const struct { id: i64, admin: []const u8, action: []const u8, target: ?[]const u8 }, next: ?i64 };
    const log = try t.parse(Log, try t.json(.GET, "/v1/admin/log?limit=3", owner.token, null));
    try expectEqual(3, log.items.len);
    for (log.items, [_][]const u8{ "user.delete", "user.sign_out", "user.edit" }) |item, action| {
        try expectString(action, item.action);
        try expectString("owner", item.admin);
        try expectString("ada2", item.target.?);
    }
    const rest = try t.parse(Log, try t.json(.GET, try path(t, "/v1/admin/log?before={d}", .{log.next.?}), owner.token, null));
    try expectEqual(4, rest.items.len);
    try expectEqual(null, rest.next);
    try expectString("app.delete", rest.items[0].action);
    try expectString("mod", rest.items[0].admin);
    try expectString("ada", rest.items[3].target.?);
}
