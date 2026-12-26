const std = @import("std");
const femme = @import("femme");
const harness = @import("harness.zig");
const fake = @import("fake.zig");

const TestApp = harness.TestApp;
const Submission = femme.scrobbles.Submission;
const allocator = std.testing.allocator;
const expect = std.testing.expect;
const expectEqual = std.testing.expectEqual;
const expectString = std.testing.expectEqualStrings;

fn now() i64 {
    return std.Io.Clock.real.now(std.testing.io).toSeconds();
}

/// `times` recent plays of one track per artist name; the track is named after the artist.
fn listen(t: *TestApp, user: TestApp.User, artists: []const []const u8, times: u32) !void {
    const arena = t.arena.allocator();
    var items: std.ArrayList(Submission) = .empty;
    const start = now() - 100_000;
    for (artists) |artist| for (0..times) |i| {
        try items.append(arena, .{ .artist = artist, .title = try std.fmt.allocPrint(arena, "{s} song", .{artist}), .listened_at = start + @as(i64, @intCast(i)) });
    };
    _ = try femme.scrobbles.submit(&t.app, arena, user.id, .native, items.items);
}

/// Creates the artist and its "<name> song", and gives both the genre.
fn catalogue(t: *TestApp, artist: []const u8, genre: []const u8) !void {
    const conn = try t.pool.acquire();
    defer t.pool.release(conn);
    const title = try std.fmt.allocPrint(t.arena.allocator(), "{s} song", .{artist});
    const resolved = try femme.catalog.resolve(conn, .{ .artist = artist, .title = title, .listened_at = 0 });
    _ = try conn.exec("insert into genres (name) values ($1) on conflict do nothing", .{genre});
    _ = try conn.exec("insert into track_genres select $1, id, 3 from genres where name = $2", .{ resolved.track_id, genre });
    _ = try conn.exec("insert into artist_genres select t.artist_id, g.id, 3 from tracks t, genres g where t.id = $1 and g.name = $2", .{ resolved.track_id, genre });
}

fn refresh(t: *TestApp, user: TestApp.User) !void {
    try femme.taste.refresh(&t.app, t.arena.allocator(), user.id);
}

fn get(t: *TestApp, comptime T: type, path: []const u8, token: []const u8) !T {
    const response = try t.json(.GET, path, token, null);
    expectEqual(200, response.status) catch |err| {
        std.debug.print("{s}: {s}\n", .{ path, response.body });
        return err;
    };
    return t.parse(T, response);
}

const Neighbour = struct { username: []const u8, shared_taste: f64, shared_artists: []const []const u8, shared_genres: []const []const u8 };
const Similarity = struct { username: []const u8, shared_taste: ?f64 };
const Recommendations = struct {
    status: []const u8,
    items: []const struct { item: struct { id: i64, name: []const u8 }, score: f64, because_genres: []const []const u8 },
};

fn similarity(t: *TestApp, from: TestApp.User, to: []const u8) !?f64 {
    const path = try std.fmt.allocPrint(t.arena.allocator(), "/v1/users/{s}/similarity", .{to});
    return (try get(t, Similarity, path, from.token)).shared_taste;
}

/// X and Y are rock, Z is jazz.
fn xyz(t: *TestApp) !void {
    try catalogue(t, "X", "rock");
    try catalogue(t, "Y", "rock");
    try catalogue(t, "Z", "jazz");
}

test "shared taste matches the hand-worked percentages in both directions" {
    const t = try TestApp.start(allocator, .{});
    defer t.deinit();
    try xyz(t);
    const a = try t.user("aaa");
    const b = try t.user("bbb");
    const twin = try t.user("twin");
    const stranger = try t.user("stranger");
    try listen(t, a, &.{ "X", "Y" }, 10);
    try listen(t, b, &.{ "X", "Z" }, 10);
    try listen(t, twin, &.{ "X", "Y" }, 10);
    try catalogue(t, "W", "polka");
    try listen(t, stranger, &.{"W"}, 20);

    // Artists: one of two shared, cosine 0.5. Genres: (rock) against (rock, jazz), cosine 0.7071.
    // 100 * (0.6 * 0.5 + 0.4 * 0.7071) = 58.3
    try expectEqual(58.3, (try similarity(t, a, "bbb")).?);
    try expectEqual(58.3, (try similarity(t, b, "aaa")).?);
    try expectEqual(100, (try similarity(t, a, "twin")).?);
    try expectEqual(0, (try similarity(t, a, "stranger")).?);

    for ([_]TestApp.User{ a, b, twin, stranger }) |user| try refresh(t, user);
    try refresh(t, a);
    const neighbours = try get(t, []const Neighbour, "/v1/me/neighbours", a.token);
    try expectEqual(2, neighbours.len);
    try expectString("twin", neighbours[0].username);
    try expectString("bbb", neighbours[1].username);
    try expectEqual(58.3, neighbours[1].shared_taste);
    try expectEqual(1, neighbours[1].shared_artists.len);
    try expectString("X", neighbours[1].shared_artists[0]);
    try expectEqual(1, neighbours[1].shared_genres.len);
    try expectString("rock", neighbours[1].shared_genres[0]);
}

test "without genres the artists decide, and under 20 plays there is no percentage" {
    const t = try TestApp.start(allocator, .{});
    defer t.deinit();
    const a = try t.user("cara");
    const b = try t.user("cody");
    const newcomer = try t.user("new");
    try listen(t, a, &.{ "X", "Y" }, 10);
    try listen(t, b, &.{ "X", "Z" }, 10);
    try listen(t, newcomer, &.{"X"}, 19);

    try expectEqual(50, (try similarity(t, a, "cody")).?);
    try expectEqual(null, try similarity(t, a, "new"));
    try expectEqual(null, try similarity(t, newcomer, "cody"));
}

test "private users are never compared" {
    const t = try TestApp.start(allocator, .{});
    defer t.deinit();
    const a = try t.user("dora");
    const b = try t.user("dick");
    try listen(t, a, &.{"X"}, 20);
    try listen(t, b, &.{"X"}, 20);
    try refresh(t, b);
    try refresh(t, a);
    try expectEqual(1, (try get(t, []const Neighbour, "/v1/me/neighbours", a.token)).len);

    _ = try t.pool.exec("update users set is_private = true where username = 'dick'", .{});
    // Takes effect before any refresh.
    try expectEqual(0, (try get(t, []const Neighbour, "/v1/me/neighbours", a.token)).len);
    try expectEqual(404, (try t.json(.GET, "/v1/users/dick/similarity", a.token, null)).status);
    try expectEqual(404, (try t.json(.GET, "/v1/users/dora/similarity", b.token, null)).status);
    try refresh(t, a);
    try expectEqual(0, try t.count("select count(*) from user_neighbours where user_id = (select id from users where username = 'dora')"));
}

test "a dirty user is refreshed at most once an hour" {
    const t = try TestApp.start(allocator, .{});
    defer t.deinit();
    const user = try t.user("emil");
    try listen(t, user, &.{"X"}, 20);
    const arena = t.arena.allocator();

    try expect(try femme.taste.refreshDue(&t.app, arena));
    try expectEqual(1, try t.count("select count(*) from user_artist_taste"));
    try expect(!try femme.taste.refreshDue(&t.app, arena));
    try listen(t, user, &.{"Y"}, 1);
    try expect(!try femme.taste.refreshDue(&t.app, arena));
    _ = try t.pool.exec("update users set taste_refreshed_at = now() - interval '61 minutes'", .{});
    try expect(try femme.taste.refreshDue(&t.app, arena));
    try expectEqual(2, try t.count("select count(*) from user_artist_taste"));
}

test "a rock listener is offered the unheard rock artist, never a played one" {
    const t = try TestApp.start(allocator, .{});
    defer t.deinit();
    try catalogue(t, "Played", "rock");
    try catalogue(t, "Unheard Jazz", "jazz");
    try catalogue(t, "Unheard Rock", "rock");
    const user = try t.user("finn");

    const empty = try get(t, Recommendations, "/v1/me/recommendations?kind=artists", user.token);
    try expectString("not_enough_data", empty.status);
    try expectEqual(0, empty.items.len);

    try listen(t, user, &.{"Played"}, 20);
    try refresh(t, user);
    const artists = try get(t, Recommendations, "/v1/me/recommendations?kind=artists", user.token);
    try expectString("ready", artists.status);
    try expectEqual(1, artists.items.len);
    try expectString("Unheard Rock", artists.items[0].item.name);
    try expectString("rock", artists.items[0].because_genres[0]);
    try expectEqual(1, artists.items[0].score);
    const tracks = try get(t, Recommendations, "/v1/me/recommendations?kind=tracks", user.token);
    try expectEqual(1, tracks.items.len);
    try expectString("Unheard Rock song", tracks.items[0].item.name);

    // Heard since the last refresh: gone at once.
    try listen(t, user, &.{"Unheard Rock"}, 1);
    try expectEqual(0, (try get(t, Recommendations, "/v1/me/recommendations?kind=artists", user.token)).items.len);
    for ([_][]const u8{ "", "?kind=albums", "?kind=artists&limit=101" }) |query| {
        const path = try std.fmt.allocPrint(t.arena.allocator(), "/v1/me/recommendations{s}", .{query});
        try expectEqual(400, (try t.json(.GET, path, user.token, null)).status);
    }
}

test "neighbours add what they play, unless they are private" {
    const t = try TestApp.start(allocator, .{});
    defer t.deinit();
    try catalogue(t, "Shared", "rock");
    try catalogue(t, "Theirs", "jazz");
    const user = try t.user("gwen");
    const other = try t.user("hugo");
    try listen(t, user, &.{"Shared"}, 20);
    try listen(t, other, &.{ "Shared", "Theirs" }, 20);
    try refresh(t, other);
    try refresh(t, user);

    const with = try get(t, Recommendations, "/v1/me/recommendations?kind=artists", user.token);
    try expectEqual(1, with.items.len);
    try expectString("Theirs", with.items[0].item.name);
    // No genre in common, and the only neighbour's favourite: the mean of 0 and 1.
    try expectEqual(0.5, with.items[0].score);

    _ = try t.pool.exec("update users set is_private = true where username = 'hugo'", .{});
    try refresh(t, user);
    try expectEqual(0, (try get(t, Recommendations, "/v1/me/recommendations?kind=artists", user.token)).items.len);
}

const Genres = struct { genres: []const struct { id: i64, name: []const u8 } };
const GenrePage = struct {
    name: []const u8,
    top_artists: []const struct { name: []const u8, plays: i64 },
    related: []const struct { name: []const u8, score: f64 },
};

test "genre pages list top artists and genres that share at least three artists" {
    const t = try TestApp.start(allocator, .{});
    defer t.deinit();
    for ([_][]const u8{ "A", "B", "C" }) |artist| {
        try catalogue(t, artist, "rock");
        try catalogue(t, artist, "indie");
    }
    for ([_][]const u8{ "A", "B" }) |artist| try catalogue(t, artist, "pop");
    try listen(t, try t.user("iris"), &.{"C"}, 2);

    const found = (try t.parse(Genres, try t.json(.GET, "/v1/genres?q=RO", null, null))).genres;
    try expectEqual(1, found.len);
    try expectString("rock", found[0].name);
    const path = try std.fmt.allocPrint(t.arena.allocator(), "/v1/genres/{d}", .{found[0].id});
    const page = try t.parse(GenrePage, try t.json(.GET, path, null, null));
    try expectString("rock", page.name);
    try expectString("C", page.top_artists[0].name);
    try expectEqual(2, page.top_artists[0].plays);
    try expectEqual(3, page.top_artists.len);
    // pop shares only two artists with rock.
    try expectEqual(1, page.related.len);
    try expectString("indie", page.related[0].name);
    try expectEqual(1, page.related[0].score);
    try expectEqual(404, (try t.json(.GET, "/v1/genres/999999", null, null)).status);
}

test "the worker seeds a played genre with artists and leaves known ones alone" {
    const upstream = try fake.Fake.start(allocator, &.{
        .{ .match = "/ws/2/genre/all", .body = "{\"genres\":[],\"genre-count\":0}" },
        .{ .match = "/ws/2/artist?", .body = @embedFile("fixtures/musicbrainz/search-tag-trip-hop.json") },
    });
    defer upstream.deinit();
    const t = try TestApp.start(allocator, .{ .mb_public_url = upstream.url });
    defer t.deinit();
    try catalogue(t, "Portishead", "trip hop");
    try listen(t, try t.user("jill"), &.{"Portishead"}, 1);
    _ = try t.pool.exec("update tracks set enrich_state = 'done'", .{});

    var enricher: femme.enrich.Enricher = .init(&t.app);
    try expect(try enricher.tick(t.arena.allocator()));
    try expect(!try enricher.tick(t.arena.allocator()));

    try expectEqual(1, try upstream.count("/ws/2/artist?query=tag%3A%22trip%20hop%22&limit=100"));
    try expectEqual(1, try t.count("select count(*) from artists where name = 'Moby' and country = 'US' and enrich_state = 'done' and mbid = '8970d868-0723-483b-a75b-51088913d3d4'"));
    try expectEqual(1, try t.count("select count(*) from artist_genres ag join artists a on a.id = ag.artist_id join genres g on g.id = ag.genre_id where a.name = 'Moby' and g.name = 'trip hop'"));
    try expectEqual(1, try t.count("select count(*) from artists where name = 'Portishead' and country is null and mbid is null"));
    try expectEqual(1, try t.count("select count(*) from genres where seeded_at is not null"));
}

test "the worker looks for a genre to seed at most once a minute" {
    const upstream = try fake.Fake.start(allocator, &.{
        .{ .match = "/ws/2/genre/all", .body = "{\"genres\":[],\"genre-count\":0}" },
        .{ .match = "/ws/2/artist?", .body = "{\"artists\":[]}" },
    });
    defer upstream.deinit();
    const t = try TestApp.start(allocator, .{ .mb_public_url = upstream.url });
    defer t.deinit();
    try catalogue(t, "One", "rock");
    try catalogue(t, "Two", "jazz");
    try listen(t, try t.user("jon"), &.{ "One", "Two" }, 1);
    _ = try t.pool.exec("update tracks set enrich_state = 'done'", .{});

    var enricher: femme.enrich.Enricher = .init(&t.app);
    for (0..3) |_| _ = try enricher.tick(t.arena.allocator());
    try expectEqual(1, try upstream.count("/ws/2/artist?"));
    enricher.seed_after = .now(t.app.io, .awake);
    _ = try enricher.tick(t.arena.allocator());
    try expectEqual(2, try upstream.count("/ws/2/artist?"));
}

test "turning private withdraws one's plays from other people's recommendations at once" {
    const t = try TestApp.start(allocator, .{});
    defer t.deinit();
    try catalogue(t, "Shared", "rock");
    try catalogue(t, "Theirs", "jazz");
    const user = try t.user("kurt");
    const other = try t.user("lena");
    try listen(t, user, &.{"Shared"}, 20);
    try listen(t, other, &.{ "Shared", "Theirs" }, 20);
    try refresh(t, other);
    try refresh(t, user);
    try expectEqual(1, (try get(t, Recommendations, "/v1/me/recommendations?kind=artists", user.token)).items.len);

    try expectEqual(200, (try t.json(.PATCH, "/v1/me", other.token, .{ .is_private = true })).status);
    try expectEqual(0, (try get(t, Recommendations, "/v1/me/recommendations?kind=artists", user.token)).items.len);
    // And the other user is due for a recomputation without waiting an hour.
    try expect(try femme.taste.refreshDue(&t.app, t.arena.allocator()));
}

test "a user whose refresh fails does not hold up the others" {
    const t = try TestApp.start(allocator, .{});
    defer t.deinit();
    const broken = try t.user("mina");
    try listen(t, broken, &.{"X"}, 20);
    _ = try t.pool.exec("create function boom() returns trigger language plpgsql as $$ begin raise exception 'boom'; end $$", .{});
    _ = try t.pool.exec("create trigger boom before insert on user_artist_taste for each row execute function boom()", .{});

    try std.testing.expectError(error.PG, femme.taste.refreshDue(&t.app, t.arena.allocator()));
    try expect(!try femme.taste.refreshDue(&t.app, t.arena.allocator()));
}

/// `PATCH /v1/me {is_private: true}` with its own client, so it can run beside other work.
fn goPrivate(port: u16, token: []const u8) !u16 {
    var client: std.http.Client = .{ .io = std.testing.io, .allocator = std.testing.allocator };
    defer client.deinit();
    var url_buffer: [48]u8 = undefined;
    var auth_buffer: [48]u8 = undefined;
    const result = try client.fetch(.{
        .location = .{ .url = try std.fmt.bufPrint(&url_buffer, "http://127.0.0.1:{d}/v1/me", .{port}) },
        .method = .PATCH,
        .payload = "{\"is_private\":true}",
        .keep_alive = false,
        .extra_headers = &.{.{ .name = "authorization", .value = try std.fmt.bufPrint(&auth_buffer, "Bearer {s}", .{token}) }},
    });
    return @backingInt(result.status);
}

/// Waits up to two seconds for `count` sessions of this database to be queued on advisory locks.
fn awaitBlocked(t: *TestApp, count: i64) !void {
    for (0..100) |_| {
        if (try t.count(
            \\select count(*) from pg_locks where locktype = 'advisory' and not granted
            \\and database = (select oid from pg_database where datname = current_database())
        ) >= count) return;
        try std.testing.io.sleep(.fromMilliseconds(20), .awake);
    }
}

/// Makes every row written by `event` wait until the test releases advisory lock 1.
fn gate(t: *TestApp, comptime event: []const u8) !void {
    _ = try t.pool.exec("create function gate() returns trigger language plpgsql as $$ begin perform pg_advisory_xact_lock_shared(1); return new; end $$", .{});
    _ = try t.pool.exec("create trigger gate " ++ event ++ " for each row execute function gate()", .{});
}

test "turning private while a neighbour is being recomputed still withdraws the plays" {
    const t = try TestApp.start(allocator, .{});
    defer t.deinit();
    try catalogue(t, "Shared", "rock");
    try catalogue(t, "Theirs", "jazz");
    const user = try t.user("nora");
    const other = try t.user("omar");
    try listen(t, user, &.{"Shared"}, 20);
    try listen(t, other, &.{ "Shared", "Theirs" }, 20);
    try refresh(t, other);
    try gate(t, "before insert on recommendations");

    const holder = try t.pool.acquire();
    defer t.pool.release(holder);
    _ = try holder.exec("select pg_advisory_lock(1)", .{});
    // Stops after choosing its neighbours, before it commits them.
    var recompute = try std.testing.io.concurrent(refresh, .{ t, user });
    try awaitBlocked(t, 1);
    var patch = try std.testing.io.concurrent(goPrivate, .{ t.port, other.token });
    try awaitBlocked(t, 2);
    _ = try holder.exec("select pg_advisory_unlock(1)", .{});

    const recomputed = recompute.await(std.testing.io);
    const patched = patch.await(std.testing.io);
    try recomputed;
    try expectEqual(200, try patched);
    try expectEqual(0, (try get(t, Recommendations, "/v1/me/recommendations?kind=artists", user.token)).items.len);
}

test "two neighbours turning private at once both succeed" {
    const t = try TestApp.start(allocator, .{});
    defer t.deinit();
    const a = try t.user("pia");
    const b = try t.user("quin");
    try listen(t, a, &.{"X"}, 20);
    try listen(t, b, &.{"X"}, 20);
    for ([_]TestApp.User{ a, b, a }) |user| try refresh(t, user);
    try expectEqual(2, try t.count("select count(*) from user_neighbours"));
    try gate(t, "after update of is_private on users");

    const holder = try t.pool.acquire();
    defer t.pool.release(holder);
    _ = try holder.exec("select pg_advisory_lock(1)", .{});
    var first = try std.testing.io.concurrent(goPrivate, .{ t.port, a.token });
    var second = try std.testing.io.concurrent(goPrivate, .{ t.port, b.token });
    try awaitBlocked(t, 2);
    _ = try holder.exec("select pg_advisory_unlock(1)", .{});

    const one = first.await(std.testing.io);
    const two = second.await(std.testing.io);
    try expectEqual(200, try one);
    try expectEqual(200, try two);
}

test "stopping a worker during a refresh is not taken for a failed refresh" {
    const t = try TestApp.start(allocator, .{});
    defer t.deinit();
    const user = try t.user("hana");
    try listen(t, user, &.{"X"}, 1);
    // Setting a user aside after a failure breaks this rule; a refresh does not.
    _ = try t.pool.exec("alter table users add check (not taste_dirty or taste_refreshed_at is null)", .{});
    // Holding the user's row stops the refresh midway.
    const io = std.testing.io;
    const holder = try t.pool.acquire();
    defer t.pool.release(holder);
    try holder.begin();
    _ = try holder.exec("select 1 from users where id = $1 for update", .{user.id});
    var refreshing = try io.concurrent(femme.taste.refreshDue, .{ &t.app, t.arena.allocator() });
    while (try t.count("select count(*) from pg_stat_activity where datname = current_database() and wait_event_type = 'Lock'") == 0) try io.sleep(.fromMilliseconds(5), .awake);

    const release = struct {
        fn release(conn: *femme.pg.Conn) !void {
            try std.testing.io.sleep(.fromMilliseconds(200), .awake);
            try conn.commit();
        }
    }.release;
    var releasing = try io.concurrent(release, .{holder});
    try std.testing.expectError(error.Canceled, refreshing.cancel(io));
    try releasing.await(io);
}
