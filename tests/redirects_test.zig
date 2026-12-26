const std = @import("std");
const femme = @import("femme");
const harness = @import("harness.zig");
const fake = @import("fake.zig");

const TestApp = harness.TestApp;
const allocator = std.testing.allocator;
const expectEqual = std.testing.expectEqual;
const expectString = std.testing.expectEqualStrings;

const kesha = "fab34286-0000-4000-8000-000000000001";
const other = "fab34286-0000-4000-8000-000000000002";
const aliases = [_][]const u8{ "KESHA", "Ke$ha", "Kesha Rose Sebert" };

fn play(t: *TestApp, user: TestApp.User, artist: []const u8, title: []const u8, album: ?[]const u8, at: i64) !void {
    const outcomes = try femme.scrobbles.submit(&t.app, t.arena.allocator(), user.id, .native, &.{.{ .artist = artist, .title = title, .album = album, .listened_at = at }});
    try expectEqual(.accepted, outcomes[0]);
}

fn exec(t: *TestApp, sql: []const u8, args: anytype) !void {
    _ = try t.pool.exec(sql, args);
}

fn identify(t: *TestApp, name: []const u8, mbid: []const u8) !void {
    try exec(t, "update artists set mbid = $2 where name = $1", .{ name, mbid });
}

fn join(t: *TestApp) !void {
    const conn = try t.pool.acquire();
    defer t.pool.release(conn);
    try femme.redirects.join(conn, t.arena.allocator(), kesha, "Kesha", &aliases);
}

fn id(t: *TestApp, comptime table: []const u8, comptime column: []const u8, name: []const u8) !i64 {
    var row = (try t.pool.row("select id from " ++ table ++ " where " ++ column ++ " = $1 order by id limit 1", .{name})) orelse return error.NoSuchRow;
    const value = try row.get(i64, 0);
    try row.deinit();
    return value;
}

/// The names of the user's plays, oldest first, as `artist - title`.
fn plays(t: *TestApp, user: TestApp.User) ![]const u8 {
    var row = (try t.pool.row(
        \\select coalesce(string_agg(a.name || ' - ' || t.title, ', ' order by s.listened_at, s.id), '')
        \\from scrobbles s join tracks t on t.id = s.track_id join artists a on a.id = t.artist_id where s.user_id = $1
    , .{user.id})).?;
    const text = try t.arena.allocator().dupe(u8, try row.get([]const u8, 0));
    try row.deinit();
    return text;
}

test "two names of an artist become one for everyone, with everything they had" {
    const t = try TestApp.start(allocator, .{});
    defer t.deinit();
    const ann = try t.user("ann");
    const bob = try t.user("bob");
    try play(t, ann, "Ke$ha", "TiK ToK", "Animal", 1_700_000_000);
    try play(t, ann, "Kesha", "Tik Tok", "Animal", 1_700_000_000);
    try play(t, ann, "Kesha", "Praying", null, 1_700_001_000);
    try play(t, bob, "Ke$ha", "TiK ToK", "Animal", 1_700_000_000);
    try play(t, bob, "Ke$ha", "Blow", null, 1_700_002_000);
    try play(t, bob, "Sasha", "Xpander", null, 1_700_003_000);
    const old = try id(t, "artists", "name", "Ke$ha");
    const blow = try id(t, "tracks", "title", "Blow");
    try exec(t, "insert into loves (user_id, kind, item_id) select $1, 'artists', id from artists where name in ('Ke$ha', 'Kesha')", .{ann.id});
    try exec(t, "insert into loves (user_id, kind, item_id) select $1, 'tracks', id from tracks where title_key = 'tik tok'", .{bob.id});
    try femme.scrobbles.setNowPlaying(&t.app, t.arena.allocator(), bob.id, .{ .artist = "Ke$ha", .title = "TiK ToK", .listened_at = 0 });
    try identify(t, "Ke$ha", kesha);
    try identify(t, "Kesha", kesha);
    try exec(t, "insert into recommendations (user_id, kind, item_id, score, genre_ids) select $1, 'artists', id, 1, '{}' from artists", .{bob.id});
    try exec(t, "insert into recommendations (user_id, kind, item_id, score, genre_ids) select $1, 'tracks', id, 1, '{}' from tracks where title_key in ('tik tok', 'xpander')", .{bob.id});
    try exec(t, "update users set taste_dirty = false", .{});
    try join(t);
    // Kesha and Sasha; one Tik Tok and Xpander.
    try expectEqual(2, try t.count("select count(*) from recommendations r join artists a on a.id = r.item_id where r.kind = 'artists'"));
    try expectEqual(2, try t.count("select count(*) from recommendations where kind = 'tracks'"));

    // The play that ann had under both names counts once.
    try expectString("Kesha - Tik Tok, Kesha - Praying", try plays(t, ann));
    try expectString("Kesha - Tik Tok, Kesha - Blow, Sasha - Xpander", try plays(t, bob));
    try expectEqual(1, try t.count("select count(*) from albums where title = 'Animal'"));
    try expectEqual(3, try t.count("select count(distinct s.album_id) + count(*) from scrobbles s where s.album_id is not null"));
    try expectEqual(1, try t.count("select count(*) from loves where kind = 'artists'"));
    try expectEqual(1, try t.count("select count(*) from loves where kind = 'tracks'"));
    try expectEqual(1, try t.count("select count(*) from now_playing p join tracks t on t.id = p.track_id join artists a on a.id = t.artist_id where a.name = 'Kesha'"));
    try expectEqual(2, try t.count("select count(*) from users where taste_dirty"));
    try expectEqual(blow, try id(t, "tracks", "title", "Blow"));

    // New plays and lookups by either name, and the old address.
    try play(t, bob, "ke$HA", "Die Young", null, 1_700_004_000);
    try expectEqual(0, try t.count("select count(*) from tracks t join artists a on a.id = t.artist_id where a.redirect_id is not null"));
    const Artist = struct { id: i64, name: []const u8, plays: i64 };
    const by_id = try std.fmt.allocPrint(t.arena.allocator(), "/v1/artists/{d}", .{old});
    for ([_][]const u8{ by_id, "/v1/artists?name=Ke%24ha", "/v1/artists?name=kesha", "/v1/artists?mbid=" ++ kesha }) |path| {
        const artist = try t.parse(Artist, try t.json(.GET, path, null, null));
        try expectString("Kesha", artist.name);
        try expectEqual(5, artist.plays);
    }
    const found = try t.json(.GET, "/v1/search?q=ke%24ha&kind=artists", null, null);
    if (std.mem.find(u8, found.body, "\"Kesha\"") == null or std.mem.find(u8, found.body, "Ke$ha") != null) return error.WrongSearch;

    // Once joined, there is nothing left to do.
    try join(t);
    try expectString("Kesha - Tik Tok, Kesha - Praying", try plays(t, ann));
    // Loving the artist by its old id loves the one that is left.
    const love = try std.fmt.allocPrint(t.arena.allocator(), "/v1/me/loves/artists/{d}", .{old});
    if ((try t.json(.PUT, love, bob.token, null)).status >= 300) return error.LoveRefused;
    try expectEqual(2, try t.count("select count(*) from loves l join artists a on a.id = l.item_id where l.kind = 'artists' and a.name = 'Kesha'"));
}

test "artists stay apart without both the id and the name" {
    const t = try TestApp.start(allocator, .{});
    defer t.deinit();
    const ann = try t.user("ann");
    for ([_][]const u8{ "Ke$ha", "Kesha", "Kesha \"Rose\" Sebert", "Pitbull" }, 0..) |artist, i| try play(t, ann, artist, "Song", null, 1_700_000_000 + @as(i64, @intCast(i)));
    const before = try plays(t, ann);
    // An alias, but another artist. A shared id, but a name MusicBrainz does not list.
    try identify(t, "Ke$ha", other);
    try identify(t, "Kesha", kesha);
    try identify(t, "Pitbull", kesha);
    try join(t);
    try expectString(before, try plays(t, ann));

    // The right name belongs to somebody else.
    try exec(t, "update artists set mbid = case when name = 'Kesha' then $1::uuid else $2::uuid end where name in ('Kesha', 'Ke$ha', 'Kesha \"Rose\" Sebert')", .{ other, kesha });
    try join(t);
    try expectString(before, try plays(t, ann));

    // Punctuation makes no difference to an alias.
    try identify(t, "Kesha", kesha);
    try identify(t, "Ke$ha", other);
    try join(t);
    try expectString("Ke$ha - Song, Kesha - Song, Kesha - Song, Pitbull - Song", try plays(t, ann));
}

test "the right name is added when only other names are here" {
    const t = try TestApp.start(allocator, .{});
    defer t.deinit();
    const ann = try t.user("ann");
    try play(t, ann, "Ke$ha", "Blow", null, 1_700_000_000);
    try identify(t, "Ke$ha", kesha);
    // One name alone is left as it is.
    try join(t);
    try expectString("Ke$ha - Blow", try plays(t, ann));
    try exec(t, "insert into artists (name, name_key, mbid) values ('K-e-s-h-a', 'k-e-s-h-a', $1)", .{kesha});
    try join(t);
    try expectString("Kesha - Blow", try plays(t, ann));
}

test "a user's corrections go on working when their artist is joined" {
    const t = try TestApp.start(allocator, .{});
    defer t.deinit();
    const arena = t.arena.allocator();
    const add = femme.corrections.add;
    const ann = try t.user("ann");
    const bob = try t.user("bob");
    const eve = try t.user("eve");
    // Ann wants another name altogether, Bob the old one, and Eve another title.
    _ = try add(&t.app, arena, ann.id, .artists, .{ .artist = "Ke$ha" }, .{ .artist = "K." });
    _ = try add(&t.app, arena, bob.id, .artists, .{ .artist = "Kesha" }, .{ .artist = "Ke$ha" });
    _ = try add(&t.app, arena, eve.id, .tracks, .{ .artist = "Ke$ha", .title = "Blow" }, .{ .artist = "Ke$ha", .title = "Blow!" });
    for ([_]TestApp.User{ ann, bob, eve }) |user| {
        try play(t, user, "Ke$ha", "Blow", null, 1_700_000_000);
        try play(t, user, "Kesha", "Blow", null, 1_700_001_000);
    }
    try identify(t, "Ke$ha", kesha);
    try identify(t, "Kesha", kesha);
    try join(t);
    try expectString("K. - Blow, K. - Blow", try plays(t, ann));
    try expectString("Kesha - Blow, Kesha - Blow", try plays(t, bob));
    try expectString("Kesha - Blow!, Kesha - Blow!", try plays(t, eve));
    // The same for whichever name a player sends.
    for ([_]TestApp.User{ ann, bob, eve }) |user| {
        try play(t, user, "Ke$ha", "Blow", null, 1_700_002_000);
        try play(t, user, "Kesha", "Blow", null, 1_700_003_000);
    }
    try expectString("K. - Blow, K. - Blow, K. - Blow, K. - Blow", try plays(t, ann));
    try expectString("Kesha - Blow, Kesha - Blow, Kesha - Blow, Kesha - Blow", try plays(t, bob));
    try expectString("Kesha - Blow!, Kesha - Blow!, Kesha - Blow!, Kesha - Blow!", try plays(t, eve));
    // The two names are the same name now, and either can be corrected.
    try expectEqual(.same_name, std.meta.activeTag(try add(&t.app, arena, bob.id, .artists, .{ .artist = "Ke$ha" }, .{ .artist = "Kesha" })));
    _ = try add(&t.app, arena, bob.id, .artists, .{ .artist = "Ke$ha" }, .{ .artist = "Mine" });
    try expectString("Mine - Blow, Mine - Blow, Mine - Blow, Mine - Blow", try plays(t, bob));
}

test "a play named before its artist was joined is named again" {
    const t = try TestApp.start(allocator, .{});
    defer t.deinit();
    const ann = try t.user("ann");
    try play(t, ann, "Ke$ha", "Song", null, 1_700_000_000);
    try play(t, ann, "Kesha", "Song", null, 1_700_001_000);
    const conn = try t.pool.acquire();
    defer t.pool.release(conn);
    const rules = try femme.corrections.load(conn, t.arena.allocator(), ann.id);
    try expectEqual(true, try femme.corrections.lock(conn, ann.id, rules, &.{}));
    // Bob is about to store his first play of it, and Cat has a rule for the right name.
    const bob = try t.user("bob");
    const cat = try t.user("cat");
    const bobs = try femme.corrections.load(conn, t.arena.allocator(), bob.id);
    const ids = try femme.catalog.resolve(conn, .{ .artist = "Ke$ha", .title = "Song", .listened_at = 0 });
    try expectEqual(true, try femme.corrections.lock(conn, bob.id, bobs, &ids.artists));
    try exec(t, "insert into corrections (user_id, kind, from_artist, from_title, to_artist, to_title) values ($1, 'artists', 'Kesha', '', 'K', '')", .{cat.id});
    const cats = try femme.corrections.load(conn, t.arena.allocator(), cat.id);
    try identify(t, "Ke$ha", kesha);
    try identify(t, "Kesha", kesha);
    try join(t);
    try expectEqual(false, try femme.corrections.lock(conn, ann.id, rules, &.{}));
    try expectEqual(false, try femme.corrections.lock(conn, bob.id, bobs, &ids.artists));
    try expectEqual(false, try femme.corrections.lock(conn, cat.id, cats, &.{}));
}

test "joining artists holds up nobody who has nothing of them" {
    const t = try TestApp.start(allocator, .{});
    defer t.deinit();
    const ann = try t.user("ann");
    const bob = try t.user("bob");
    try play(t, ann, "Ke$ha", "Song", null, 1_700_000_000);
    try play(t, ann, "Kesha", "Song", null, 1_700_001_000);
    try identify(t, "Ke$ha", kesha);
    try identify(t, "Kesha", kesha);
    const io = std.testing.io;
    // Stops the join halfway.
    const holder = try t.pool.acquire();
    defer t.pool.release(holder);
    try holder.begin();
    _ = try holder.exec("select 1 from scrobbles for update", .{});
    var joining = try io.concurrent(join, .{t});
    while (try t.count("select count(*) from pg_stat_activity where datname = current_database() and wait_event_type = 'Lock'") == 0) try io.sleep(.fromMilliseconds(5), .awake);
    const anns = t.pool.exec("select 1 from users where id = $1 for update nowait", .{ann.id});
    const bobs = t.pool.exec("select 1 from users where id = $1 for update nowait", .{bob.id});
    const played = if (bobs) |_| play(t, bob, "Sasha", "Xpander", null, 1_700_002_000) else |err| err;
    try holder.commit();
    try joining.await(io);
    try std.testing.expectError(error.PG, anns);
    try played;
    try expectString("Kesha - Song, Kesha - Song", try plays(t, ann));
}

test "plays sent while artists are joined do not stay behind" {
    const t = try TestApp.start(allocator, .{});
    defer t.deinit();
    const ann = try t.user("ann");
    try play(t, ann, "Ke$ha", "Song 0", null, 1_600_000_000);
    try play(t, ann, "Kesha", "Song 0", null, 1_600_000_001);
    const Sender = struct {
        fn run(app: *TestApp, user: i64, failed: *bool) void {
            var arena: std.heap.ArenaAllocator = .init(allocator);
            defer arena.deinit();
            for (0..60) |i| {
                const items = [_]femme.scrobbles.Submission{
                    .{ .artist = "Ke$ha", .title = "Song 0", .listened_at = 1_700_000_000 + @as(i64, @intCast(i)) },
                    .{ .artist = "Ke$ha", .title = "Song 1", .listened_at = 1_700_100_000 + @as(i64, @intCast(i)) },
                };
                _ = femme.scrobbles.submit(&app.app, arena.allocator(), user, .native, &items) catch {
                    failed.* = true;
                };
            }
        }
    };
    var failed = false;
    const sender: std.Thread = try .spawn(.{}, Sender.run, .{ t, ann.id, &failed });
    try std.testing.io.sleep(.fromMilliseconds(40), .awake);
    try identify(t, "Ke$ha", kesha);
    try identify(t, "Kesha", kesha);
    try join(t);
    sender.join();
    try expectEqual(false, failed);
    try expectEqual(122, try t.count("select count(*) from scrobbles"));
    try expectEqual(122, try t.count("select count(*) from scrobbles s join tracks t on t.id = s.track_id join artists a on a.id = t.artist_id where a.name = 'Kesha'"));
}

test "MusicBrainz's aliases join artists as they are looked up" {
    const upstream = try fake.Fake.start(allocator, &.{
        .{ .match = "/ws/2/genre/all", .body = "{\"genres\":[],\"genre-count\":0}" },
        .{ .match = "/ws/2/artist/" ++ kesha ++ "?inc=aliases+genres&", .body = "{\"id\":\"" ++ kesha ++ "\",\"name\":\"Kesha\",\"country\":\"US\",\"genres\":[{\"name\":\"dance-pop\",\"count\":3}],\"aliases\":[{\"name\":\"Ke$ha\",\"type\":\"Artist name\"}]}" },
        // Merged into the other one on MusicBrainz.
        .{ .match = "/ws/2/artist/" ++ other, .body = "{\"id\":\"" ++ kesha ++ "\",\"name\":\"Kesha\",\"country\":\"US\",\"genres\":[],\"aliases\":[{\"name\":\"Ke$ha\"},{\"name\":\"Kesha Rose Sebert\"}]}" },
    });
    defer upstream.deinit();
    const t = try TestApp.start(allocator, .{ .mb_public_url = upstream.url });
    defer t.deinit();
    const ann = try t.user("ann");
    try play(t, ann, "Ke$ha", "Blow", null, 1_700_000_000);
    try play(t, ann, "Kesha", "Praying", null, 1_700_001_000);
    try play(t, ann, "Kesha Rose Sebert", "Demo", null, 1_700_002_000);
    try exec(t, "update tracks set enrich_state = 'done'", .{});
    try exec(t, "update artists set enrich_state = 'pending', mbid = case when name = 'Kesha Rose Sebert' then $2::uuid else $1::uuid end", .{ kesha, other });
    var arena: std.heap.ArenaAllocator = .init(allocator);
    defer arena.deinit();
    var enricher: femme.enrich.Enricher = .init(&t.app);
    for (0..8) |_| _ = try enricher.tick(arena.allocator());
    try expectString("Kesha - Blow, Kesha - Praying, Kesha - Demo", try plays(t, ann));
    try expectEqual(1, try t.count("select count(*) from artists where redirect_id is null and country = 'US' and enrich_state = 'done'"));
    try expectEqual(0, try t.count("select count(*) from artists where enrich_state <> 'done'"));
}

test "artists joined by mistake can be split for good" {
    const upstream = try fake.Fake.start(allocator, &.{
        .{ .match = "/ws/2/genre/all", .body = "{\"genres\":[],\"genre-count\":0}" },
        .{ .match = "/ws/2/artist/", .body = "{\"id\":\"" ++ kesha ++ "\",\"name\":\"Kesha\",\"genres\":[],\"aliases\":[{\"name\":\"Ke$ha\"}]}" },
    });
    defer upstream.deinit();
    const t = try TestApp.start(allocator, .{ .mb_public_url = upstream.url });
    defer t.deinit();
    const ann = try t.user("ann");
    const bob = try t.user("bob");
    try play(t, ann, "Ke$ha", "Both", "Album", 1_700_000_000);
    try play(t, ann, "Ke$ha", "Old", "Album", 1_700_001_000);
    try play(t, ann, "Kesha", "Both", "Album", 1_700_002_000);
    try play(t, bob, "Kesha", "New", null, 1_700_003_000);
    try play(t, bob, "Ke$ha", "Both", null, 1_700_004_000);
    try exec(t, "insert into loves (user_id, kind, item_id) select $1, 'artists', id from artists where name = 'Ke$ha'", .{ann.id});
    try exec(t, "insert into loves (user_id, kind, item_id) select $1, 'tracks', t.id from tracks t join artists a on a.id = t.artist_id where a.name = 'Ke$ha'", .{ann.id});
    try exec(t, "update tracks set enrich_state = 'done'", .{});
    try exec(t, "update artists set enrich_state = 'pending', mbid = $1", .{kesha});
    const old = try id(t, "artists", "name", "Ke$ha");

    var arena: std.heap.ArenaAllocator = .init(allocator);
    defer arena.deinit();
    var enricher: femme.enrich.Enricher = .init(&t.app);
    for (0..5) |_| _ = try enricher.tick(arena.allocator());
    try expectString("Kesha - Both, Kesha - Old, Kesha - Both", try plays(t, ann));
    try play(t, ann, "Ke$ha", "Old", "Album", 1_700_005_000);
    // Bob moves one of his elsewhere.
    try exec(t, "update scrobbles set track_id = (select id from tracks where title = 'New') where user_id = $1 and listened_at = to_timestamp(1700004000)", .{bob.id});

    const conn = try t.pool.acquire();
    defer t.pool.release(conn);
    try expectEqual(true, try femme.redirects.split(conn, arena.allocator(), old));
    try expectEqual(false, try femme.redirects.split(conn, arena.allocator(), old));
    const apart = "Ke$ha - Both, Ke$ha - Old, Kesha - Both, Kesha - Old";
    try expectString(apart, try plays(t, ann));
    try expectString("Kesha - New, Kesha - New", try plays(t, bob));
    // The last came later and stays.
    try expectEqual(2, try t.count("select count(*) from scrobbles s join albums al on al.id = s.album_id join artists a on a.id = al.artist_id where a.name = 'Ke$ha'"));
    try expectEqual(3, try t.count("select count(*) from loves l left join tracks t on l.kind = 'tracks' and t.id = l.item_id join artists a on a.id = coalesce(t.artist_id, l.item_id) where a.name = 'Ke$ha'"));
    try play(t, bob, "Ke$ha", "Both", null, 1_700_006_000);

    // Neither the worker nor the other artist joins them again.
    try exec(t, "update tracks set enrich_state = 'done'", .{});
    try exec(t, "update artists set enrich_state = 'pending', enrich_after = now()", .{});
    for (0..5) |_| _ = try enricher.tick(arena.allocator());
    try expectEqual(0, try t.count("select count(*) from artists where enrich_state <> 'done' or redirect_id is not null"));
    try expectString(apart, try plays(t, ann));
    try expectString("Kesha - New, Kesha - New, Ke$ha - Both", try plays(t, bob));
}

fn joinAs(t: *TestApp, name: []const u8, others: []const []const u8) !void {
    const conn = try t.pool.acquire();
    defer t.pool.release(conn);
    try femme.redirects.join(conn, t.arena.allocator(), kesha, name, others);
}

fn split(t: *TestApp, old: i64) !void {
    const conn = try t.pool.acquire();
    defer t.pool.release(conn);
    try expectEqual(true, try femme.redirects.split(conn, t.arena.allocator(), old));
}

test "each of several joined names gets its own plays back, in any order" {
    // The second time, one name is joined to the other before both are joined to the third.
    for ([_]bool{ false, true }) |steps| for ([_][2][]const u8{ .{ "Ke$ha", "K3sha" }, .{ "K3sha", "Ke$ha" } }) |order| {
        const t = try TestApp.start(allocator, .{});
        defer t.deinit();
        const ann = try t.user("ann");
        const bob = try t.user("bob");
        const eve = try t.user("eve");
        try play(t, ann, "Ke$ha", "Blow", "Animal", 1_700_000_000);
        try play(t, bob, "K3sha", "Blow", null, 1_700_000_000);
        try play(t, eve, "Kesha", "Blow", "Animal", 1_700_000_000);
        // Its track and its album came under two different names.
        _ = try femme.scrobbles.submit(&t.app, t.arena.allocator(), eve.id, .native, &.{.{ .artist = "Ke$ha", .title = "Blow", .album = "Animal", .album_artist = "K3sha", .listened_at = 1_700_001_000 }});
        const ids = [_]i64{ try id(t, "artists", "name", order[0]), try id(t, "artists", "name", order[1]) };
        try exec(t, "update artists set mbid = $1", .{kesha});
        if (steps) try joinAs(t, "K3sha", &.{"Ke$ha"});
        try joinAs(t, "Kesha", &.{ "Ke$ha", "K3sha" });
        for ([_]TestApp.User{ ann, bob }) |user| try expectString("Kesha - Blow", try plays(t, user));

        for (ids) |old| try split(t, old);
        try expectString("Ke$ha - Blow", try plays(t, ann));
        try expectString("K3sha - Blow", try plays(t, bob));
        try expectString("Kesha - Blow, Ke$ha - Blow", try plays(t, eve));
        const albums = "select count(*) from scrobbles s join albums al on al.id = s.album_id join artists a on a.id = al.artist_id where a.name = ";
        try expectEqual(1, try t.count(albums ++ "'Ke$ha'"));
        try expectEqual(1, try t.count(albums ++ "'K3sha'"));
        try expectEqual(1, try t.count(albums ++ "'Kesha'"));

        // Not even when MusicBrainz makes one of them the right name.
        try joinAs(t, "Ke$ha", &.{ "Kesha", "K3sha" });
        try expectEqual(0, try t.count("select count(*) from artists where redirect_id is not null"));
    };
}

test "a rule for the right name reaches the plays that come from the other one" {
    const t = try TestApp.start(allocator, .{});
    defer t.deinit();
    const arena = t.arena.allocator();
    const ann = try t.user("ann");
    const bob = try t.user("bob");
    _ = try femme.corrections.add(&t.app, arena, ann.id, .artists, .{ .artist = "Kesha" }, .{ .artist = "K." });
    _ = try femme.corrections.add(&t.app, arena, bob.id, .tracks, .{ .artist = "Kesha", .title = "Blow" }, .{ .artist = "Kesha", .title = "Blow!" });
    try play(t, ann, "Ke$ha", "Blow", null, 1_700_000_000);
    try play(t, bob, "Ke$ha", "Blow", null, 1_700_000_000);
    try exec(t, "insert into artists (name, name_key) values ('Kesha', 'kesha') on conflict do nothing", .{});
    try exec(t, "update artists set mbid = $1", .{kesha});
    try join(t);
    try expectString("K. - Blow", try plays(t, ann));
    try expectString("Kesha - Blow!", try plays(t, bob));
    // As if it had been cut short before the rules were applied.
    try exec(t, "update scrobbles set track_id = (select t.id from tracks t join artists a on a.id = t.artist_id where a.name = 'Kesha' and t.title = 'Blow') where user_id = $1", .{ann.id});
    try expectString("Kesha - Blow", try plays(t, ann));
    try join(t);
    try expectString("K. - Blow", try plays(t, ann));
}

test "the old name and id are followed when searching and deleting" {
    const t = try TestApp.start(allocator, .{});
    defer t.deinit();
    const ann = try t.user("ann");
    try play(t, ann, "Ke$ha", "Blow", "Animal", 1_700_000_000);
    try play(t, ann, "Kesha", "Blow", null, 1_700_000_000);
    try play(t, ann, "Ke$ha Tribute", "Cover", null, 1_700_001_000);
    const old = try id(t, "artists", "name", "Ke$ha");
    try identify(t, "Ke$ha", kesha);
    try identify(t, "Kesha", kesha);
    try join(t);
    // The one play kept has the album that only the other had.
    try expectEqual(1, try t.count("select count(*) from scrobbles where album_id is not null"));
    const conn = try t.pool.acquire();
    defer t.pool.release(conn);
    const hits = try femme.search.search(conn, t.arena.allocator(), .artists, "Ke$ha", null, 1, 0);
    try expectString("Kesha", hits[0].name);
    // A play that was named while the artists were joined can leave this behind.
    try exec(t, "insert into tracks (artist_id, title, title_key) values ($1, 'Blow', 'blow')", .{old});
    try expectEqual(1, (try femme.search.search(conn, t.arena.allocator(), .tracks, "blow", null, 10, 0)).len);
    try expectEqual(1, try femme.scrobbles.delete(&t.app, ann.id, .{ .artist = old }));
    try expectString("Ke$ha Tribute - Cover", try plays(t, ann));
}

test "a split gives back the plays that a user's own rules renamed" {
    const Name = femme.corrections.Name;
    const Rule = struct { kind: femme.catalog.Kind, from: Name, to: Name };
    for ([_]Rule{
        .{ .kind = .artists, .from = .{ .artist = "Kesha" }, .to = .{ .artist = "K." } },
        .{ .kind = .tracks, .from = .{ .artist = "Kesha", .title = "Blow" }, .to = .{ .artist = "Kesha", .title = "Blow (clean)" } },
        .{ .kind = .albums, .from = .{ .artist = "Kesha", .title = "Animal" }, .to = .{ .artist = "Kesha", .title = "Animal (Deluxe)" } },
    }) |rule| {
        const t = try TestApp.start(allocator, .{});
        defer t.deinit();
        const ann = try t.user("ann");
        _ = try femme.corrections.add(&t.app, t.arena.allocator(), ann.id, rule.kind, rule.from, rule.to);
        try play(t, ann, "Ke$ha", "Blow", "Animal", 1_700_000_000);
        const old = try id(t, "artists", "name", "Ke$ha");
        try exec(t, "insert into artists (name, name_key) values ('Kesha', 'kesha') on conflict do nothing", .{});
        try exec(t, "update artists set mbid = $1", .{kesha});
        try join(t);
        try split(t, old);
        try expectString("Ke$ha - Blow", try plays(t, ann));
        try expectEqual(1, try t.count("select count(*) from scrobbles s join albums al on al.id = s.album_id join artists a on a.id = al.artist_id where a.name = 'Ke$ha' and al.title = 'Animal'"));
    }
}
