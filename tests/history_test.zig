const std = @import("std");
const femme = @import("femme");
const harness = @import("harness.zig");

const TestApp = harness.TestApp;
const allocator = std.testing.allocator;
const expect = std.testing.expect;
const expectEqual = std.testing.expectEqual;
const expectString = std.testing.expectEqualStrings;

const Named = struct { artist: struct { name: []const u8 }, track: struct { title: []const u8, loved: bool }, album: ?struct { title: []const u8 }, id: i64, listened_at: i64, source: []const u8, cover: ?[]const u8 };

fn history(t: *TestApp, user: TestApp.User) ![]const Named {
    const path = try std.fmt.allocPrint(t.arena.allocator(), "/v1/users/{s}/scrobbles?limit=200", .{user.name});
    return (try t.parse(struct { scrobbles: []const Named }, try t.json(.GET, path, user.token, null))).scrobbles;
}

fn play(t: *TestApp, user: TestApp.User, items: anytype) !void {
    const response = try t.json(.POST, "/v1/scrobbles", user.token, .{ .scrobbles = items });
    try expectEqual(200, response.status);
    try expectEqual(0, (try t.parse(struct { ignored: u32 }, response)).ignored);
}

fn correct(t: *TestApp, user: TestApp.User, kind: []const u8, from: anytype, to: anytype) !void {
    try expectEqual(201, (try t.json(.POST, "/v1/me/corrections", user.token, .{ .kind = kind, .from = from, .to = to })).status);
}

const Import = struct { id: i64, finished_at: ?i64, total: u32, accepted: u32, duplicates: u32, ignored: u32 };

fn upload(t: *TestApp, token: []const u8, file: []const u8) !harness.Response {
    return t.request(.POST, "/v1/me/imports", &.{.{ .name = "authorization", .value = try std.fmt.allocPrint(t.arena.allocator(), "Bearer {s}", .{token}) }}, file);
}

/// Uploads a file, lets the worker store it, and returns the result.
fn import(t: *TestApp, user: TestApp.User, file: []const u8) !Import {
    const queued = try upload(t, user.token, file);
    try expectEqual(202, queued.status);
    const id = (try t.parse(Import, queued)).id;
    while (try femme.imports.storeNext(&t.app)) {}
    const path = try std.fmt.allocPrint(t.arena.allocator(), "/v1/me/imports/{d}", .{id});
    const result = try t.parse(Import, try t.json(.GET, path, user.token, null));
    try expect(result.finished_at != null);
    try expectEqual(result.total, result.accepted + result.duplicates + result.ignored);
    return result;
}

test "one play can be given other names" {
    const t = try TestApp.start(allocator, .{});
    defer t.deinit();
    const user = try t.user("ada");
    const other = try t.user("ben");
    try play(t, user, .{
        .{ .artist = "Radiohed", .title = "Crep", .album = "Pablo Honey", .listened_at = 1_700_000_000 },
        .{ .artist = "Radiohed", .title = "Crep", .album = "Pablo Honey", .listened_at = 1_700_001_000 },
        .{ .artist = "Radiohead", .title = "Creep", .listened_at = 1_700_001_000 },
    });
    try expectEqual(204, (try t.json(.PATCH, "/v1/scrobbles/1", user.token, .{ .artist = "Radiohead", .title = "Creep" })).status);
    const oldest = (try history(t, user))[2];
    try expectString("Radiohead", oldest.artist.name);
    try expectString("Creep", oldest.track.title);
    // The album was by the artist, so it follows.
    try expectString("Pablo Honey", oldest.album.?.title);
    try expectEqual(1, try t.count("select count(*) from scrobbles s join albums al on al.id = s.album_id join artists a on a.id = al.artist_id where a.name = 'Radiohead'"));
    try expectEqual(1, try t.count("select count(*) from scrobbles s join tracks t on t.id = s.track_id where t.title = 'Crep'"));

    try expectEqual(204, (try t.json(.PATCH, "/v1/scrobbles/1", user.token, .{ .album = "" })).status);
    try expectEqual(null, (try history(t, user))[2].album);

    // Play 2 would become play 3.
    try expectEqual(409, (try t.json(.PATCH, "/v1/scrobbles/2", user.token, .{ .artist = "Radiohead", .title = "Creep" })).status);
    try expectEqual(3, (try history(t, user)).len);
    try expectEqual(400, (try t.json(.PATCH, "/v1/scrobbles/1", user.token, .{ .title = " " })).status);
    try expectEqual(400, (try t.json(.PATCH, "/v1/scrobbles/1", user.token, .{ .listened_at = 5 })).status);
    try expectEqual(404, (try t.json(.PATCH, "/v1/scrobbles/1", other.token, .{ .title = "X" })).status);
    try expectEqual(403, (try t.json(.PATCH, "/v1/scrobbles/1", try t.newToken(user.id, .api), .{ .title = "X" })).status);
}

test "plays are deleted by every filter given, and never by a mistyped one" {
    const t = try TestApp.start(allocator, .{});
    defer t.deinit();
    const user = try t.user("cam");
    const other = try t.user("dee");
    const plays = .{
        .{ .artist = "A", .title = "One", .album = "X", .listened_at = 1_700_000_000 },
        .{ .artist = "A", .title = "One", .listened_at = 1_700_001_000 },
        .{ .artist = "A", .title = "Two", .listened_at = 1_700_002_000 },
        .{ .artist = "B", .title = "Three", .listened_at = 1_700_003_000 },
        .{ .artist = "B", .title = "Three", .listened_at = 1_700_004_000 },
    };
    try play(t, user, plays);
    try play(t, other, plays);
    const many = "?from=0" ++ "&from=0&from=0&from=0&from=0&from=0&from=0&from=0&from=0" ++ "&from=0&from=0&from=0&from=0&from=0&from=0&from=0&from=0" ++
        "&from=0&from=0&from=0&from=0&from=0&from=0&from=0&from=0" ++ "&from=0&from=0&from=0&from=0&from=0&from=0&from=0&from=0&artist=99";
    for ([_][]const u8{ "", "?", "?artist=1&form=0", "?artist=x", "?artist=", "?ids=1,x", "?ids=1_0", "?source=spotify", "?to=1&to=1800000000", many }) |query| {
        const path = try std.mem.concat(t.arena.allocator(), u8, &.{ "/v1/scrobbles", query });
        try expectEqual(400, (try t.json(.DELETE, path, user.token, null)).status);
    }
    try expectEqual(5, (try history(t, user)).len);

    const Deleted = struct { deleted: u32 };
    for ([_]struct { []const u8, u32 }{
        // The end of the range is not part of it.
        .{ "track=1&from=1700000000&to=1700001000", 1 },
        .{ "album=1", 0 },
        .{ "source=lastfm", 0 },
        .{ "ids=4,6", 1 }, // 6 is someone else's
        .{ "artist=1&source=native", 2 },
        .{ "from=0", 1 },
    }) |case| {
        const path = try std.mem.concat(t.arena.allocator(), u8, &.{ "/v1/scrobbles?", case[0] });
        try expectEqual(case[1], (try t.parse(Deleted, try t.json(.DELETE, path, user.token, null))).deleted);
    }
    try expectEqual(0, (try history(t, user)).len);
    try expectEqual(5, (try history(t, other)).len);
    try expectEqual(403, (try t.json(.DELETE, "/v1/scrobbles?from=0", try t.newToken(other.id, .api), null)).status);
}

test "a corrected artist is right in the past, in new plays and for this user only" {
    const t = try TestApp.start(allocator, .{});
    defer t.deinit();
    const user = try t.user("eva");
    const other = try t.user("fay");
    const wrong = .{ .artist = "Bjork", .title = "Joga", .album = "Homogenic", .listened_at = 1_700_000_000 };
    try play(t, user, .{ wrong, .{ .artist = "Björk", .title = "Joga", .listened_at = 1_700_000_000 }, .{ .artist = "Bjork", .title = "Hunter", .listened_at = 1_700_001_000 } });
    try play(t, other, .{wrong});
    // Track 1 is Joga by Bjork.
    try expectEqual(204, (try t.json(.PUT, "/v1/me/loves/tracks/1", user.token, null)).status);
    try expectEqual(204, (try t.json(.PUT, "/v1/me/loves/artists/1", user.token, null)).status);
    const png = "\x89PNG\r\n\x1a\n-pixels";
    try expectEqual(204, (try t.request(.PUT, "/v1/me/covers/1", &.{.{ .name = "authorization", .value = try std.fmt.allocPrint(t.arena.allocator(), "Bearer {s}", .{user.token}) }}, png)).status);

    try correct(t, user, "artists", .{ .artist = "bjork" }, .{ .artist = "Björk" });
    // The play that existed under both names counts once.
    var plays = try history(t, user);
    try expectEqual(2, plays.len);
    for (plays) |entry| try expectString("Björk", entry.artist.name);
    try expect(plays[1].track.loved);
    try expect(plays[1].cover != null);
    try expectEqual(1, try t.count("select count(*) from loves l join artists a on a.id = l.item_id where l.kind = 'artists' and a.name = 'Björk'"));
    try expectString("Bjork", (try history(t, other))[0].artist.name);

    // Every protocol, a repeated play, now playing, loves and covers follow.
    try play(t, user, .{.{ .artist = "Bjork", .title = "Hunter", .listened_at = 1_700_001_000 }});
    try expectEqual(2, (try history(t, user)).len);
    const listenbrainz = try t.request(.POST, "/1/submit-listens", &.{.{ .name = "authorization", .value = try std.fmt.allocPrint(t.arena.allocator(), "Token {s}", .{try t.newToken(user.id, .api)}) }},
        \\{"listen_type":"single","payload":[{"listened_at":1700002000,"track_metadata":{"artist_name":"BJORK","track_name":"Bachelorette","release_name":"Homogenic"}}]}
    );
    try expectEqual(200, listenbrainz.status);
    plays = try history(t, user);
    try expectString("Björk", plays[0].artist.name);
    try expectEqual(1, try t.count("select count(*) from scrobbles s join albums al on al.id = s.album_id join artists a on a.id = al.artist_id join tracks t on t.id = s.track_id where t.title = 'Bachelorette' and a.name = 'Björk'"));
    try expectEqual(204, (try t.json(.PUT, "/v1/now-playing", user.token, .{ .artist = "Bjork", .title = "Pluto" })).status);
    try expectEqual(1, try t.count("select count(*) from now_playing n join tracks t on t.id = n.track_id join artists a on a.id = t.artist_id where a.name = 'Björk'"));
    const form = [_]std.http.Header{.{ .name = "content-type", .value = "application/x-www-form-urlencoded" }};
    const love = try std.fmt.allocPrint(t.arena.allocator(), "api_key=any&format=json&sk={s}&method=track.love&artist=Bjork&track=Hunter", .{try t.newToken(user.id, .lastfm)});
    try expectEqual(200, (try t.request(.POST, "/2.0/", &form, love)).status);
    try expect((try history(t, user))[1].track.loved);
}

test "a corrected track or album leaves the rest alone, and corrections never chain" {
    const t = try TestApp.start(allocator, .{});
    defer t.deinit();
    const user = try t.user("gia");
    try play(t, user, .{
        .{ .artist = "A", .title = "Song (Remastered)", .album = "LP (Deluxe)", .listened_at = 1_700_000_000 },
        .{ .artist = "A", .title = "Other", .album = "LP (Deluxe)", .listened_at = 1_700_001_000 },
    });
    try correct(t, user, "tracks", .{ .artist = "A", .title = "Song (Remastered)" }, .{ .artist = "A", .title = "Song" });
    try correct(t, user, "albums", .{ .artist = "A", .title = "LP (Deluxe)" }, .{ .artist = "A", .title = "LP" });
    var plays = try history(t, user);
    try expectString("Other", plays[0].track.title);
    try expectString("Song", plays[1].track.title);
    for (plays) |entry| try expectString("LP", entry.album.?.title);

    // The artist changes later. What the player sends is still matched under its old names.
    try correct(t, user, "artists", .{ .artist = "A" }, .{ .artist = "AA" });
    try play(t, user, .{.{ .artist = "A", .title = "Song (Remastered)", .album = "LP (Deluxe)", .listened_at = 1_700_002_000 }});
    plays = try history(t, user);
    try expectString("AA", plays[0].artist.name);
    try expectString("Song", plays[0].track.title);
    try expectString("LP", plays[0].album.?.title);
    try expectEqual(1, try t.count("select count(distinct track_id) from scrobbles s join tracks t on t.id = s.track_id where t.title = 'Song'"));
    try expectEqual(1, try t.count("select count(distinct album_id) from scrobbles"));

    // Going back replaces the first correction instead of fighting it.
    try correct(t, user, "artists", .{ .artist = "AA" }, .{ .artist = "A" });
    try play(t, user, .{ .{ .artist = "A", .title = "X", .listened_at = 1_700_003_000 }, .{ .artist = "AA", .title = "X", .listened_at = 1_700_004_000 } });
    for (try history(t, user)) |entry| try expectString("A", entry.artist.name);

    const List = struct { corrections: []const struct { id: i64, kind: []const u8, from: struct { artist: []const u8, title: []const u8 }, to: struct { artist: []const u8, title: []const u8 } } };
    const list = (try t.parse(List, try t.json(.GET, "/v1/me/corrections", user.token, null))).corrections;
    try expectEqual(3, list.len);
    try expectString("AA", list[2].from.artist);
    const path = try std.fmt.allocPrint(t.arena.allocator(), "/v1/me/corrections/{d}", .{list[2].id});
    const stranger = try t.user("hal");
    try expectEqual(404, (try t.json(.DELETE, path, stranger.token, null)).status);
    try expectEqual(204, (try t.json(.DELETE, path, user.token, null)).status);
    try play(t, user, .{.{ .artist = "AA", .title = "Y", .listened_at = 1_700_005_000 }});
    try expectString("AA", (try history(t, user))[0].artist.name);

    for ([_]struct { []const u8, []const u8, []const u8, []const u8 }{ .{ "artists", "A", " a ", "" }, .{ "tracks", "A", "B", "" }, .{ "artists", "A", "B", "T" }, .{ "genres", "A", "B", "" } }) |bad| {
        const response = try t.json(.POST, "/v1/me/corrections", user.token, .{ .kind = bad[0], .from = .{ .artist = bad[1], .title = bad[3] }, .to = .{ .artist = bad[2], .title = bad[3] } });
        try expectEqual(400, response.status);
    }
}

/// What two plays under different names end up as.
fn expectAlike(t: *TestApp, user: TestApp.User, sent: anytype, artist: []const u8, title: []const u8) !void {
    try play(t, user, .{sent});
    for (try history(t, user)) |entry| {
        try expectString(artist, entry.artist.name);
        try expectString(title, entry.track.title);
        try expectString("Right LP", entry.album.?.title);
    }
}

test "past and new plays end up under the same names whatever the order of corrections" {
    const t = try TestApp.start(allocator, .{});
    defer t.deinit();
    const Rule = struct { []const u8, []const u8, []const u8, []const u8, []const u8 };
    const artist: Rule = .{ "artists", "A", "", "B", "" };
    const cases = [_][3]Rule{
        // The right artist's own rules count for plays that arrive under the wrong one.
        .{ .{ "tracks", "B", "t", "B", "Right" }, .{ "albums", "B", "lp", "B", "Right LP" }, artist },
        // Rules made for the wrong artist go along.
        .{ .{ "tracks", "A", "t", "A", "Right" }, .{ "albums", "A", "lp", "A", "Right LP" }, artist },
        // A rule may still use the name that was replaced before, on either side.
        .{ artist, .{ "tracks", "A", "t", "A", "Right" }, .{ "albums", "A", "lp", "B", "Right LP" } },
    };
    for (cases, 0..) |rules, i| {
        const user = try t.user(try std.fmt.allocPrint(t.arena.allocator(), "user{d}", .{i}));
        const wrong = .{ .artist = "A", .title = "t", .album = "lp", .listened_at = 1_700_000_000 };
        const right = .{ .artist = "B", .title = "t", .album = "lp", .listened_at = 1_700_001_000 };
        try play(t, user, .{ wrong, right });
        for (rules) |r| try correct(t, user, r[0], .{ .artist = r[1], .title = r[2] }, .{ .artist = r[3], .title = r[4] });
        try expectAlike(t, user, .{ .artist = "A", .title = "t", .album = "lp", .listened_at = 1_700_002_000 }, "B", "Right");
        try expectAlike(t, user, .{ .artist = "B", .title = "t", .album = "lp", .listened_at = 1_700_003_000 }, "B", "Right");
        try expectEqual(4, (try history(t, user)).len);
    }
    // Either order of two corrections in a row leads to the last name.
    for ([_][2][2][]const u8{ .{ .{ "X", "Y" }, .{ "Y", "Z" } }, .{ .{ "Y", "Z" }, .{ "X", "Y" } } }, 0..) |rules, i| {
        const user = try t.user(try std.fmt.allocPrint(t.arena.allocator(), "chain{d}", .{i}));
        try play(t, user, .{ .{ .artist = "X", .title = "t", .listened_at = 1_700_000_000 }, .{ .artist = "Y", .title = "t", .listened_at = 1_700_001_000 } });
        for (rules) |r| try correct(t, user, "artists", .{ .artist = r[0] }, .{ .artist = r[1] });
        try play(t, user, .{ .{ .artist = "X", .title = "t", .listened_at = 1_700_002_000 }, .{ .artist = "Y", .title = "t", .listened_at = 1_700_003_000 } });
        for (try history(t, user)) |entry| try expectString("Z", entry.artist.name);
    }
    // Two rules that meet in a circle once their artists are one cancel out.
    const user = try t.user("circle");
    try correct(t, user, "tracks", .{ .artist = "A", .title = "x" }, .{ .artist = "A", .title = "y" });
    try correct(t, user, "tracks", .{ .artist = "B", .title = "y" }, .{ .artist = "B", .title = "x" });
    try correct(t, user, "artists", .{ .artist = "A" }, .{ .artist = "B" });
    try expectEqual(1, try t.count("select count(*) from corrections c join users u on u.id = c.user_id where username = 'circle'"));
}

test "after any corrections one pass of the rules gives the names that are stored" {
    const t = try TestApp.start(allocator, .{});
    defer t.deinit();
    const arena = t.arena.allocator();
    var random_state: std.Random.DefaultPrng = .init(12);
    const random = random_state.random();
    const artists = [_][]const u8{ "A", "B", "C", "D" };
    const titles = [_][]const u8{ "t", "u", "v" };
    for (0..12) |i| {
        const user = try t.user(try std.fmt.allocPrint(arena, "any{d}", .{i}));
        for (0..14) |step| {
            var items: [12]femme.scrobbles.Submission = undefined;
            for (&items, 0..) |*item, n| item.* = .{ .artist = artists[n / 3], .title = titles[n % 3], .album = titles[(n + step) % 3], .listened_at = 1_700_000_000 + @as(i64, @intCast(step * 1000 + n)) };
            for (try femme.scrobbles.submit(&t.app, arena, user.id, .native, &items)) |outcome| try expectEqual(femme.scrobbles.Outcome.accepted, outcome);
            const kind = random.enumValue(femme.catalog.Kind);
            const from: femme.corrections.Name = .{ .artist = artists[random.uintLessThan(usize, 4)], .title = if (kind == .artists) "" else titles[random.uintLessThan(usize, 3)] };
            const to: femme.corrections.Name = .{ .artist = artists[random.uintLessThan(usize, 4)], .title = if (kind == .artists) "" else titles[random.uintLessThan(usize, 3)] };
            _ = try femme.corrections.add(&t.app, arena, user.id, kind, from, to);

            // No rule leads to a replaced name, and titles go by artists that are not replaced.
            try expectEqual(0, try t.count("select count(*) from corrections r join corrections s on r.user_id = s.user_id and r.kind = s.kind and r.to_artist = s.from_artist and r.to_title = s.from_title"));
            try expectEqual(0, try t.count("select count(*) from corrections r join corrections s on r.user_id = s.user_id and r.kind <> 'artists' and s.kind = 'artists' and s.from_artist in (r.from_artist, r.to_artist)"));
            // Nothing stored has a replaced name.
            try expectEqual(0, try t.count("select count(*) from scrobbles p join tracks x on x.id = p.track_id join artists a on a.id = x.artist_id left join albums al on al.id = p.album_id left join artists aa on aa.id = al.artist_id join corrections c on c.user_id = p.user_id" ++
                " and ((c.kind = 'artists' and c.from_artist in (a.name, aa.name)) or (c.kind = 'tracks' and c.from_artist = a.name and c.from_title = x.title) or (c.kind = 'albums' and c.from_artist = aa.name and c.from_title = al.title))"));
        }
        try expectEqual(14 * 12, (try history(t, user)).len);
    }
}

test "a play sent while a correction is made does not escape it" {
    const t = try TestApp.start(allocator, .{});
    defer t.deinit();
    const user = try t.user("rio");
    // Holding the user's row stops the batch after it looked up its names.
    const io = std.testing.io;
    const holder = try t.pool.acquire();
    defer t.pool.release(holder);
    try holder.begin();
    _ = try holder.exec("select 1 from users where id = $1 for update", .{user.id});
    var arena_state: std.heap.ArenaAllocator = .init(allocator);
    defer arena_state.deinit();
    const items = [_]femme.scrobbles.Submission{.{ .artist = "Old", .title = "T", .listened_at = 1_700_000_000 }};
    var sending = try io.concurrent(femme.scrobbles.submit, .{ &t.app, arena_state.allocator(), user.id, .native, &items });
    while (try t.count("select count(*) from pg_stat_activity where datname = current_database() and wait_event_type = 'Lock'") == 0) try io.sleep(.fromMilliseconds(5), .awake);
    // What `corrections.add` does while it has the row.
    _ = try holder.exec("insert into corrections (user_id, kind, from_artist, from_title, to_artist, to_title) values ($1, 'artists', 'Old', '', 'New', '')", .{user.id});
    _ = try holder.exec("update users set corrections_version = corrections_version + 1 where id = $1", .{user.id});
    try holder.commit();
    try expectEqual(femme.scrobbles.Outcome.accepted, (try sending.await(io))[0]);
    try expectString("New", (try history(t, user))[0].artist.name);
}

test "a play sent while a correction is deleted is named again" {
    const t = try TestApp.start(allocator, .{});
    defer t.deinit();
    const user = try t.user("rio");
    try correct(t, user, "artists", .{ .artist = "Old" }, .{ .artist = "New" });
    const conn = try t.pool.acquire();
    defer t.pool.release(conn);
    const rules = try femme.corrections.load(conn, t.arena.allocator(), user.id);
    try expectEqual(true, try femme.corrections.lock(conn, user.id, rules, &.{}));
    const path = try std.fmt.allocPrint(t.arena.allocator(), "/v1/me/corrections/{d}", .{try t.count("select id from corrections")});
    try expectEqual(404, (try t.json(.DELETE, path, (try t.user("sue")).token, null)).status);
    try expectEqual(true, try femme.corrections.lock(conn, user.id, rules, &.{}));
    try expectEqual(204, (try t.json(.DELETE, path, user.token, null)).status);
    try expectEqual(false, try femme.corrections.lock(conn, user.id, rules, &.{}));
    try expectEqual(404, (try t.json(.DELETE, path, user.token, null)).status);
}

test "loves and covers follow corrections made before them, by name and by an old id" {
    const t = try TestApp.start(allocator, .{});
    defer t.deinit();
    const user = try t.user("sol");
    const arena = t.arena.allocator();
    try play(t, user, .{.{ .artist = "Old", .title = "T", .album = "LP", .listened_at = 1_700_000_000 }});
    try correct(t, user, "artists", .{ .artist = "Old" }, .{ .artist = "New" });
    const names = "select count(*) from loves l left join tracks t on l.kind = 'tracks' and t.id = l.item_id left join albums al on l.kind = 'albums' and al.id = l.item_id" ++
        " join artists a on a.id = coalesce(t.artist_id, al.artist_id, l.item_id) where a.name = 'New'";

    const result = try import(t, user,
        \\{"type":"love","kind":"tracks","artist":"Old","title":"T"}
        \\{"type":"love","kind":"albums","artist":"Old","title":"LP"}
        \\{"type":"love","kind":"artists","artist":"Old"}
    );
    try expectEqual(3, result.accepted);
    try expectEqual(3, try t.count(names));

    _ = try t.pool.exec("delete from loves", .{});

    // Id 1 is the old name of each. A client may have kept it.
    for ([_][]const u8{ "tracks", "albums", "artists" }) |kind| {
        const path = try std.fmt.allocPrint(arena, "/v1/me/loves/{s}/1", .{kind});
        try expectEqual(204, (try t.json(.DELETE, path, user.token, null)).status);
        try expectEqual(0, try t.count("select count(*) from loves"));
        try expectEqual(204, (try t.json(.PUT, path, user.token, null)).status);
        try expectEqual(1, try t.count(names));
        try expectEqual(204, (try t.json(.DELETE, path, user.token, null)).status);
    }
    const bearer = [_]std.http.Header{.{ .name = "authorization", .value = try std.fmt.allocPrint(arena, "Bearer {s}", .{user.token}) }};
    try expectEqual(204, (try t.request(.PUT, "/v1/me/covers/1", &bearer, "\x89PNG\r\n\x1a\n")).status);
    try expect((try history(t, user))[0].cover != null);
    try expectEqual(204, (try t.request(.DELETE, "/v1/me/covers/1", &bearer, null)).status);
    try expect((try history(t, user))[0].cover == null);
}

test "a batch gets its turn while corrections keep coming" {
    const t = try TestApp.start(allocator, .{});
    defer t.deinit();
    const user = try t.user("tao");
    const Correcting = struct {
        done: std.atomic.Value(bool) = .init(false),
        made: std.atomic.Value(u32) = .init(0),

        fn run(self: *@This(), app: *femme.app.App, user_id: i64) !void {
            var arena: std.heap.ArenaAllocator = .init(allocator);
            defer arena.deinit();
            while (!self.done.load(.monotonic) and self.made.load(.monotonic) < 2000) {
                _ = arena.reset(.retain_capacity);
                _ = try femme.corrections.add(app, arena.allocator(), user_id, .artists, .{ .artist = "Old" }, .{ .artist = "New" });
                _ = self.made.fetchAdd(1, .monotonic);
            }
        }
    };
    const items = try t.arena.allocator().alloc(femme.scrobbles.Submission, 500);
    for (items, 0..) |*item, i| item.* = .{ .artist = "Old", .title = "T", .listened_at = 1_700_000_000 + @as(i64, @intCast(i)) };
    var correcting: Correcting = .{};
    var corrector = try std.testing.io.concurrent(Correcting.run, .{ &correcting, &t.app, user.id });
    while (correcting.made.load(.monotonic) == 0) try std.testing.io.sleep(.fromMilliseconds(1), .awake);
    const outcomes = femme.scrobbles.submit(&t.app, t.arena.allocator(), user.id, .native, items);
    const made = correcting.made.load(.monotonic);
    correcting.done.store(true, .monotonic);
    try corrector.await(std.testing.io);
    for (try outcomes) |outcome| try expectEqual(femme.scrobbles.Outcome.accepted, outcome);
    try expect(made < 2000);
    try expectEqual(500, try t.count("select count(*) from scrobbles s join tracks t on t.id = s.track_id join artists a on a.id = t.artist_id where a.name = 'New'"));
}

test "an export brings everything to another account" {
    const t = try TestApp.start(allocator, .{});
    defer t.deinit();
    const user = try t.user("ivy");
    const items = try t.arena.allocator().alloc(struct { artist: []const u8, title: []const u8, album: []const u8, album_artist: []const u8, listened_at: i64, duration_ms: i64 }, 1000);
    // More than one page of the export, with equal times across the page border.
    for (0..5) |batch| {
        for (items, 0..) |*item, i| item.* = .{ .artist = "Ä \"quoted\" \\ artist", .title = if (i % 2 == 0) "Even\u{2028}" else "Odd", .album = "LP", .album_artist = "Various", .listened_at = 1_700_000_000 + @as(i64, @intCast(batch * 1000 + i / 2)), .duration_ms = 200_000 };
        try play(t, user, items);
    }
    _ = try t.pool.exec("update scrobbles set client = 'player' where id = 1", .{});
    for ([_][]const u8{ "artists/1", "albums/1", "tracks/1" }) |item| {
        try expectEqual(204, (try t.json(.PUT, try std.mem.concat(t.arena.allocator(), u8, &.{ "/v1/me/loves/", item }), user.token, null)).status);
    }
    _ = try t.pool.exec("update loves set loved_at = to_timestamp(1600000000)", .{});
    try correct(t, user, "tracks", .{ .artist = "A", .title = "Wrong" }, .{ .artist = "A", .title = "Right" });
    // Long enough for `encode` to break its line.
    const png = "\x89PNG\r\n\x1a\n-pixels-pixels-pixels-pixels-pixels-pixels-pixels-pixels-pixels-pixels-pixels-pixels";
    try expectEqual(204, (try t.request(.PUT, "/v1/me/covers/1", &.{.{ .name = "authorization", .value = try std.fmt.allocPrint(t.arena.allocator(), "Bearer {s}", .{user.token}) }}, png)).status);

    const exported = try t.json(.GET, "/v1/me/export", user.token, null);
    try expectEqual(200, exported.status);
    try expectString("application/x-ndjson", exported.header("content-type").?);
    try expectString("attachment; filename=\"femme-ivy.jsonl\"", exported.header("content-disposition").?);
    try expectEqual(1 + 5000 + 3 + 1 + 1, std.mem.countScalar(u8, exported.body, '\n'));

    const copy = try t.user("jon");
    const result = try import(t, copy, exported.body);
    try expectEqual(5005, result.accepted);
    try expectEqual(0, result.ignored);
    // Every column but the source is the same.
    const difference = "select s.track_id, s.album_id, s.listened_at, s.duration_ms, s.played_ms, s.client from scrobbles s where s.user_id = ";
    try expectEqual(0, try t.count("select count(*) from (" ++ difference ++ "1 except " ++ difference ++ "2) d"));
    try expectEqual(5000, try t.count("select count(*) from scrobbles where user_id = 2 and source = 'import'"));
    try expectEqual(3, try t.count("select count(*) from loves where user_id = 2 and loved_at = to_timestamp(1600000000)"));
    try expectEqual(1, try t.count("select count(*) from covers a join covers b on a.image = b.image and a.track_id = b.track_id where a.user_id = 1 and b.user_id = 2"));
    try play(t, copy, .{.{ .artist = "A", .title = "Wrong", .listened_at = 1_800_000_000 - 100_000_000 }});
    try expectEqual(1, try t.count("select count(*) from scrobbles s join tracks t on t.id = s.track_id where user_id = 2 and t.title = 'Right'"));
    // Only the loves, the correction and the cover count again.
    const again = try import(t, copy, exported.body);
    try expectEqual(5000, again.duplicates);
    try expectEqual(5001, try t.count("select count(*) from scrobbles where user_id = 2"));

    try expectEqual(401, (try t.json(.GET, "/v1/me/export", null, null)).status);
    try expectEqual(403, (try t.json(.GET, "/v1/me/export", try t.newToken(user.id, .api), null)).status);
}

test "ListenBrainz and Spotify files are read, without counting a play twice" {
    const t = try TestApp.start(allocator, .{});
    defer t.deinit();
    const user = try t.user("kay");
    // Stored by a player already, two seconds off what Spotify says.
    try play(t, user, .{.{ .artist = "Phoebe Bridgers", .title = "Motion Sickness", .listened_at = 1_727_935_741 }});
    const spotify = try import(t, user,
        \\[
        \\ {"ts":"2024-10-03T06:12:48Z","platform":"Android OS","ms_played":229813,"master_metadata_track_name":"Motion Sickness","master_metadata_album_artist_name":"Phoebe Bridgers","master_metadata_album_album_name":"Stranger in the Alps","episode_name":null,"shuffle":true,"incognito_mode":false},
        \\ {"ts":"2024-10-03T06:17:48Z","ms_played":180000,"master_metadata_track_name":"Kyoto","master_metadata_album_artist_name":"Phoebe Bridgers","master_metadata_album_album_name":"Punisher","incognito_mode":false},
        \\ {"ts":"2024-10-03T06:18:00Z","ms_played":5120,"master_metadata_track_name":"Skipped","master_metadata_album_artist_name":"Phoebe Bridgers","master_metadata_album_album_name":"Punisher"},
        \\ {"ts":"2024-10-03T07:00:00Z","ms_played":1800000,"master_metadata_track_name":null,"master_metadata_album_artist_name":null,"episode_name":"A podcast"},
        \\ {"ts":"2024-10-03T08:00:00Z","ms_played":200000,"master_metadata_track_name":"Secret","master_metadata_album_artist_name":"Phoebe Bridgers","incognito_mode":true}
        \\]
    );
    try expectEqual(1, spotify.accepted);
    try expectEqual(1, spotify.duplicates);
    try expectEqual(3, spotify.ignored);
    const kyoto = (try history(t, user))[0];
    try expectString("Kyoto", kyoto.track.title);
    try expectString("import", kyoto.source);
    // The start: 06:17:48 less three minutes.
    try expectEqual(1_727_936_088, kyoto.listened_at);

    const listenbrainz = try import(t, user,
        \\{"inserted_at":1727936300,"listened_at":1727936090.0,"recording_msid":"x","track_metadata":{"artist_name":"Phoebe Bridgers","track_name":"Kyoto","release_name":"Punisher","additional_info":{"duration":"odd","submission_client":"web"},"mbid_mapping":null}}
        \\{"inserted_at":1727937000,"listened_at":1727937000.0,"recording_msid":"y","track_metadata":{"artist_name":"Boygenius","track_name":"Not Strong Enough","additional_info":{"duration_ms":234000,"recording_mbid":"0f1bd5d1-8c5f-4c5b-9d5b-6d0e3f3f5a11"}}}
        \\not json
    );
    try expectEqual(1, listenbrainz.accepted);
    try expectEqual(1, listenbrainz.duplicates);
    try expectEqual(1, listenbrainz.ignored);
    try expectEqual(1, try t.count("select count(*) from tracks where mbid = '0f1bd5d1-8c5f-4c5b-9d5b-6d0e3f3f5a11'"));
    try expectEqual(1, try t.count("select count(*) from scrobbles where duration_ms = 234000"));
}

test "files of the export tools for Last.fm are read, and loved tracks never become plays" {
    const t = try TestApp.start(allocator, .{});
    defer t.deinit();
    const user = try t.user("quinn");
    // Stored by a player already, two seconds off.
    try play(t, user, .{.{ .artist = "Björk", .title = "Jóga", .listened_at = 1_213_031_762 }});
    const header = "uts,utc_time,artist,artist_mbid,album,album_mbid,track,track_mbid\r\n";
    const undated =
        "\"1108290000\",\"13 Feb 2005, 10:20\",\"Old\",\"\",\"\",\"\",\"Song\",\"\"\r\n" ++
        "\"1108290001\",\"13 Feb 2005, 10:20\",\"Old\",\"\",\"\",\"\",\"Song\",\"\"\r\n";
    const rows = "\"1213031760\",\"09 Jun 2008, 17:16\",\"Björk\",\"87c5dedd-371d-4a53-9f7f-80522fb7f3cb\",\"Homogenic\",\"\",\"Jóga\",\"\"\r\n" ++
        "\"1213032000\",\"09 Jun 2008, 17:20\",\"Godspeed, You\",\"\",\"The \"\"Best\"\"\nOf\",\"\",\"Say \"\"Hi\"\"\",\"\"\r\n" ++ undated;
    const csv = try import(t, user, header ++ rows ++ "\"soon\",\"\",\"A\",\"\",\"\",\"\",\"B\",\"\"\r\n");
    try expectEqual(3, csv.accepted);
    try expectEqual(1, csv.duplicates);
    try expectEqual(1, csv.ignored);
    const quoted = (try history(t, user))[0];
    try expectString("Godspeed, You", quoted.artist.name);
    try expectString("Say \"Hi\"", quoted.track.title);
    try expectEqual(1_213_032_000, quoted.listened_at);
    try expectString("import", quoted.source);

    // The rest of a split file has no header, and the same history can come as JSON.
    try expectEqual(4, (try import(t, user, rows)).duplicates);
    const track = "{\"artist\":{\"mbid\":\"\",\"#text\":\"Godspeed, You\"},\"streamable\":\"0\",\"image\":[{\"size\":\"small\",\"#text\":\"\"}],\"mbid\":\"\",\"album\":{\"mbid\":\"\",\"#text\":\"\"},\"name\":\"Say \\\"Hi\\\"\",\"url\":\"\",\"date\":{\"uts\":\"1213032000\",\"#text\":\"09 Jun 2008, 17:20\"}}";
    const playing = "{\"artist\":{\"#text\":\"X\"},\"album\":{\"#text\":\"\"},\"name\":\"Y\",\"@attr\":{\"nowplaying\":\"true\"}}";
    for ([_][]const u8{
        "[{\"track\":[" ++ playing ++ "," ++ track ++ "],\"@attr\":{\"user\":\"q\",\"totalPages\":\"1\"}}]",
        "[{\"@attr\":{\"user\":\"q\"},\"track\":" ++ track ++ "}]",
        "[[" ++ playing ++ "," ++ track ++ "],[]]",
        // mainstream.ghan.nl writes a page of one track as the track.
        "[[" ++ playing ++ "]," ++ track ++ "]",
        "[" ++ track ++ "]",
    }) |json| {
        const again = try import(t, user, json);
        try expectEqual(1, again.total);
        try expectEqual(1, again.duplicates);
    }

    // Only the minute is known, so the first is the play at 17:20:00 and the second is new.
    const minutes = try import(t, user, "[Unknown],,Now,\n\"Godspeed, You\",,\"Say \"\"Hi\"\"\",\"09 Jun 2008, 17:20\"\n[Unknown],,Then,\"10 Jun 2008, 08:00\"\n");
    try expectEqual(1, minutes.accepted);
    try expectEqual(1, minutes.duplicates);

    // It drops the second that keeps repeats of an undated track apart. The first two are stored already.
    const repeat = "Old,,Song,\"13 Feb 2005, 10:20\"\n";
    const repeats = repeat ++ repeat ++ repeat;
    const undated_minutes = try import(t, user, repeats);
    try expectEqual(1, undated_minutes.accepted);
    try expectEqual(2, undated_minutes.duplicates);
    try expectEqual(3, (try import(t, user, repeats)).duplicates);
    // Names that look like the start of JSON.
    for ([_][]const u8{ "{proof}", "[] " }) |artist| try expectEqual(1, (try import(t, user, try std.fmt.allocPrint(t.arena.allocator(), "{s},,Song,\"10 Jun 2008, 08:00\"\n", .{artist}))).accepted);

    const plays = try t.count("select count(*) from scrobbles");
    try expectEqual(400, (try upload(t, user.token, header ++ "\"1213031760\",\"09 Jun 2008, 17:16\",\"Björk\",\"\",\"\",\"\",\"Hunter\",\"\"\r\n")).status);
    const loved = try import(t, user, "[{\"track\":[{\"artist\":{\"url\":\"\",\"name\":\"Björk\",\"mbid\":\"\"},\"date\":{\"uts\":\"1213031760\",\"#text\":\"\"},\"mbid\":\"\",\"url\":\"\",\"name\":\"Hunter\"}],\"@attr\":{\"user\":\"q\"}}]");
    try expectEqual(1, loved.accepted);
    try expectEqual(plays, try t.count("select count(*) from scrobbles"));
    try expectEqual(1, try t.count("select count(*) from loves l join tracks x on x.id = l.item_id where l.kind = 'tracks' and x.title = 'Hunter' and l.loved_at = to_timestamp(1213031760)"));
}

test "Apple Music's days become plays in their hours, the same ones from a newer file" {
    const t = try TestApp.start(allocator, .{});
    defer t.deinit();
    const user = try t.user("junior");
    const header = "Country,Track Identifier,Media type,Date Played,Hours,Play Duration Milliseconds,End Reason Type,Source Type,Play Count,Skip Count,Ignore For Recommendations,Track Reference,Track Description\n";
    const azul = "Mexico,1670252659,AUDIO,20230417,\"11, 12, 17\",561678,NATURAL_END_OF_TRACK,IPHONE,3,0,false,1670252659,\"Junior H & Peso Pluma - El Azul\"\n";
    const rest =
        // Also played at 11, but it ended another way.
        "Mexico,1670252659,AUDIO,20230417,11,60000,PLAYBACK_MANUALLY_PAUSED,\"IPHONE, WINDOWS\",1,0,false,1670252659,\"Junior H & Peso Pluma - El Azul\"\n" ++
        // Three plays in one hour. The title has the separator, the artist a comma.
        "Mexico,2,AUDIO,20230418,23,600000,NATURAL_END_OF_TRACK,ANDROID,3,0,false,N/A,\"Tyler, The Creator - EARFQUAKE - Live\"\n" ++
        // Counted twice, but there was time for one play.
        "Mexico,3,AUDIO,20230419,9,45000,NATURAL_END_OF_TRACK,ANDROID,2,1,false,N/A,A - Short\n";
    const left_out =
        "Mexico,4,AUDIO,20230417,11,4000,TRACK_SKIPPED_FORWARDS,IPHONE,0,1,false,4,A - Skipped\n" ++
        "Mexico,5,AUDIO,20230417,11,200000,NATURAL_END_OF_TRACK,IPHONE,1,0,true,5,A - Secret\n" ++
        "Mexico,6,VIDEO,20230417,11,200000,NATURAL_END_OF_TRACK,IPHONE,1,0,false,6,A - Film\n" ++
        "Mexico,7,AUDIO,20230417,11,200000,NATURAL_END_OF_TRACK,IPHONE,1,0,false,7,N/A\n" ++
        "Mexico,8,AUDIO,20231317,11,200000,NATURAL_END_OF_TRACK,IPHONE,1,0,false,8,A - Month 13\n" ++
        "Mexico,9,AUDIO,20230417,\"24, x\",200000,NATURAL_END_OF_TRACK,IPHONE,1,0,false,9,A - No hour\n";
    const first = try import(t, user, header ++ azul);
    try expectEqual(3, first.accepted);
    for (try history(t, user), [_]i64{ 17, 12, 11 }) |stored, hour| {
        try expectString("Junior H & Peso Pluma", stored.artist.name);
        try expectString("El Azul", stored.track.title);
        // 1681689600 is 2023-04-17 at midnight, UTC.
        try expectEqual(1_681_689_600 / 3600 + hour, @divFloor(stored.listened_at, 3600));
    }
    try expectEqual(3, try t.count("select count(*) from scrobbles where played_ms = 187226 and client = 'Apple Music' and source = 'import'"));

    // A newer export, its rows in another order.
    const newer = try import(t, user, header ++ rest ++ left_out ++ azul);
    try expectEqual(5, newer.accepted);
    try expectEqual(3, newer.duplicates);
    try expectEqual(6, newer.ignored);
    try expectEqual(3, try t.count("select count(*) from scrobbles s join tracks t on t.id = s.track_id join artists a on a.id = t.artist_id where a.name = 'Tyler, The Creator' and t.title = 'EARFQUAKE - Live' and s.listened_at >= '2023-04-18 23:00Z' and s.listened_at < '2023-04-19 00:00Z'"));
    // The rest of a split file has no header.
    try expectEqual(8, (try import(t, user, azul ++ rest)).duplicates);
    // An hour holds 120 plays of a track, and a made-up count ends there.
    const many = try import(t, user, "Mexico,3,AUDIO,20230420,9,99999999999999,NATURAL_END_OF_TRACK,ANDROID,99999999999,0,false,N/A,A - Loop\n");
    try expectEqual(120, many.accepted);
    try expectEqual(1, many.ignored);
}

test "a file with too many entries is refused as such, in every format" {
    const t = try TestApp.start(allocator, .{});
    defer t.deinit();
    const user = try t.user("rae");
    const arena = t.arena.allocator();
    for ([_][3][]const u8{
        .{ "", "1700000000,,a,,b,,c,\n", "" },
        .{ "", "a,b,c,\"10 Jun 2008, 08:00\"\n", "" },
        .{ "", "{\"artist\":\"a\",\"title\":\"b\",\"listened_at\":1700000000}\n", "" },
        .{ "[", "{\"artist\":\"a\",\"title\":\"b\",\"listened_at\":1700000000},", "{}]" },
    }) |format| {
        const rows = try arena.alloc(u8, format[1].len * 500_001);
        for (0..500_001) |i| @memcpy(rows[i * format[1].len ..][0..format[1].len], format[1]);
        const refused = try upload(t, user.token, try std.mem.concat(arena, u8, &.{ format[0], rows, format[2] }));
        try expectEqual(413, refused.status);
        try expect(std.mem.find(u8, refused.body, "500,000 entries") != null);
    }
    try expectEqual(0, try t.count("select count(*) from imports"));
}

test "a cover may come before its play" {
    const t = try TestApp.start(allocator, .{});
    defer t.deinit();
    const user = try t.user("pam");
    const cover = try import(t, user, "{\"type\":\"cover\",\"artist\":\"A\",\"title\":\"T\",\"image\":\"iVBORw0KGgo=\"}");
    try expectEqual(1, cover.accepted);
    try play(t, user, .{.{ .artist = "A", .title = "T", .listened_at = 1_700_000_000 }});
    try expect((try history(t, user))[0].cover != null);
}

test "uploads have limits, belong to their user and can be stopped" {
    const t = try TestApp.start(allocator, .{});
    defer t.deinit();
    const user = try t.user("lou");
    const other = try t.user("mia");
    const arena = t.arena.allocator();
    const line = "{\"artist\":\"A\",\"title\":\"T\",\"listened_at\":1700000000}\n";
    for ([_][]const u8{ "", "hello", "[]", "[1]", "{}", "[{\"artist\":\"A\"}]", "[" ++ line }) |bad| try expectEqual(400, (try upload(t, user.token, bad)).status);
    try expectEqual(401, (try t.request(.POST, "/v1/me/imports", &.{}, line)).status);
    try expectEqual(403, (try upload(t, try t.newToken(user.id, .api), line)).status);

    // Larger than any other route takes, and larger than this one does.
    const large = try arena.alloc(u8, femme.imports.max_file + 1);
    @memset(large, ' ');
    @memcpy(large[0..line.len], line);
    const imported = try import(t, user, large[0 .. 3 * 1024 * 1024]);
    try expectEqual(1, imported.accepted);
    try expectEqual(413, (try upload(t, user.token, large)).status);
    const bearer = [_]std.http.Header{.{ .name = "authorization", .value = try std.fmt.allocPrint(arena, "Bearer {s}", .{user.token}) }};
    // Every other route refuses at once, so the client may not get to send all of it.
    if (t.request(.PUT, "/v1/me/covers/1", &bearer, large[0 .. 3 * 1024 * 1024])) |refused| {
        try expectEqual(413, refused.status);
    } else |err| try expectEqual(error.WriteFailed, err);
    try expectEqual(0, try t.count("select count(*) from covers"));

    var last: Import = undefined;
    for (0..t.app.values().imports_waiting) |_| last = try t.parse(Import, try upload(t, user.token, line));
    try expectEqual(null, last.finished_at);
    try expectEqual(429, (try upload(t, user.token, line)).status);
    const path = try std.fmt.allocPrint(arena, "/v1/me/imports/{d}", .{last.id});
    try expectEqual(404, (try t.json(.GET, path, other.token, null)).status);
    try expectEqual(404, (try t.json(.DELETE, path, other.token, null)).status);
    try expectEqual(204, (try t.json(.DELETE, path, user.token, null)).status);
    try expectEqual(202, (try upload(t, user.token, line)).status);
    try expectEqual(5, try t.count("select count(*) from import_parts"));
}

test "a part that cannot be stored is given up and the rest goes on" {
    const t = try TestApp.start(allocator, .{});
    defer t.deinit();
    const user = try t.user("nia");
    _ = try t.pool.exec("alter table scrobbles add check (duration_ms <> 666)", .{});
    var file: std.ArrayList(u8) = .empty;
    const arena = t.arena.allocator();
    for (0..501) |i| try file.appendSlice(arena, try std.fmt.allocPrint(arena, "{{\"artist\":\"A\",\"title\":\"T\",\"listened_at\":{d},\"duration_ms\":{d}}}\n", .{ 1_700_000_000 + i, @as(u32, if (i == 0) 666 else 1000) }));
    try expectEqual(202, (try upload(t, user.token, file.items)).status);
    for (0..10) |_| {
        while (try femme.imports.storeNext(&t.app)) {}
        _ = try t.pool.exec("update import_parts set due_at = now()", .{});
    }
    const result = try t.parse(Import, try t.json(.GET, "/v1/me/imports/1", user.token, null));
    try expect(result.finished_at != null);
    try expectEqual(1, result.accepted);
    try expectEqual(500, result.ignored);
}
