const std = @import("std");
const harness = @import("harness.zig");

const TestApp = harness.TestApp;
const allocator = std.testing.allocator;
const expect = std.testing.expect;
const expectEqual = std.testing.expectEqual;
const expectString = std.testing.expectEqualStrings;

const Param = struct { []const u8, []const u8 };

fn encode(t: *TestApp, params: []const Param) ![]const u8 {
    var out: std.Io.Writer.Allocating = .init(t.arena.allocator());
    for (params, 0..) |param, i| {
        if (i > 0) try out.writer.writeByte('&');
        inline for (0..2) |part| {
            if (part == 1) try out.writer.writeByte('=');
            for (param[part]) |c| {
                if (std.ascii.isAlphanumeric(c)) try out.writer.writeByte(c) else try out.writer.print("%{X:0>2}", .{c});
            }
        }
    }
    return out.written();
}

fn post(t: *TestApp, params: []const Param) !harness.Response {
    return t.request(.POST, "/2.0/", &.{.{ .name = "content-type", .value = "application/x-www-form-urlencoded" }}, try encode(t, params));
}

/// The text between `<tag>` and `</tag>`.
fn element(body: []const u8, tag: []const u8) ![]const u8 {
    var open: [32]u8 = undefined;
    var close: [32]u8 = undefined;
    const start_tag = try std.fmt.bufPrint(&open, "<{s}>", .{tag});
    const start = (std.mem.find(u8, body, start_tag) orelse return error.MissingElement) + start_tag.len;
    const end = std.mem.findPos(u8, body, start, try std.fmt.bufPrint(&close, "</{s}>", .{tag})) orelse return error.MissingElement;
    return body[start..end];
}

fn sessionKey(t: *TestApp, user: TestApp.User) ![]const u8 {
    return t.newToken(user.id, .lastfm);
}

fn approve(t: *TestApp, user: TestApp.User, token: []const u8) !u16 {
    return (try t.json(.POST, "/v1/me/lastfm/approve", user.token, .{ .token = token })).status;
}

test "the desktop flow: get a token, approve it on the web, exchange it once" {
    const t = try TestApp.start(allocator, .{ .web_url = "https://web.example" });
    defer t.deinit();
    const user = try t.user("walt");

    const issued = try t.request(.GET, "/2.0/?method=auth.getToken&api_key=any", &.{}, null);
    try expectEqual(200, issued.status);
    const token = try element(issued.body, "token");

    const redirect = try t.request(.GET, try std.fmt.allocPrint(t.arena.allocator(), "/api/auth/?api_key=any&token={s}", .{token}), &.{}, null);
    try expectEqual(302, redirect.status);
    try expectString(try std.fmt.allocPrint(t.arena.allocator(), "https://web.example/connect/lastfm?token={s}", .{token}), redirect.header("location").?);

    const early = try post(t, &.{ .{ "method", "auth.getSession" }, .{ "api_key", "any" }, .{ "token", token } });
    try expectEqual(403, early.status);
    try expect(std.mem.find(u8, early.body, "<error code=\"14\">") != null);

    try expectEqual(204, try approve(t, user, token));
    try expectEqual(404, try approve(t, user, token));

    const granted = try post(t, &.{ .{ "method", "auth.getSession" }, .{ "api_key", "any" }, .{ "token", token }, .{ "api_sig", "unchecked" } });
    try expectEqual(200, granted.status);
    try expectString("walt", try element(granted.body, "name"));
    const key = try element(granted.body, "key");
    try expectEqual(32, key.len);

    const again = try post(t, &.{ .{ "method", "auth.getSession" }, .{ "api_key", "any" }, .{ "token", token } });
    try expect(std.mem.find(u8, again.body, "<error code=\"4\">") != null);

    const scrobbled = try post(t, &.{ .{ "method", "track.scrobble" }, .{ "api_key", "any" }, .{ "sk", key }, .{ "artist", "A" }, .{ "track", "T" }, .{ "timestamp", "1700000000" } });
    try expectEqual(200, scrobbled.status);
    try expectEqual(1, try t.count("select count(*) from scrobbles where source = 'lastfm'"));
}

test "the web flow: a callback address gets a token that is exchanged once" {
    const t = try TestApp.start(allocator, .{ .web_url = "https://web.example" });
    defer t.deinit();
    const user = try t.user("vera");
    const arena = t.arena.allocator();
    // What multi-scrobbler opens and expects back, `state` included.
    const callback = "http://192.168.1.10:9078/librefm/callback?state=a%2Bb";

    const redirect = try t.request(.GET, "/api/auth?api_key=any&cb=http%3A%2F%2F192.168.1.10%3A9078%2Flibrefm%2Fcallback%3Fstate%3Da%252Bb", &.{}, null);
    try expectEqual(302, redirect.status);
    try expectString("https://web.example/connect/lastfm?cb=http%3A%2F%2F192.168.1.10%3A9078%2Flibrefm%2Fcallback%3Fstate%3Da%252Bb&api_key=any", redirect.header("location").?);

    try expectEqual(401, (try t.json(.POST, "/v1/me/lastfm/authorize", null, .{ .callback = callback, .api_key = "any" })).status);
    // An app's own session key cannot approve more apps.
    try expectEqual(403, (try t.json(.POST, "/v1/me/lastfm/authorize", try sessionKey(t, user), .{ .callback = callback, .api_key = "any" })).status);

    const Approved = struct { redirect_to: []const u8 };
    const approved = try t.json(.POST, "/v1/me/lastfm/authorize", user.token, .{ .callback = callback, .api_key = "any" });
    try expectEqual(200, approved.status);
    const back = (try t.parse(Approved, approved)).redirect_to;
    try expect(std.mem.startsWith(u8, back, callback ++ "&token="));
    const token = back[callback.len + "&token=".len ..];

    const granted = try post(t, &.{ .{ "method", "auth.getSession" }, .{ "api_key", "any" }, .{ "token", token } });
    try expectEqual(200, granted.status);
    try expectString("vera", try element(granted.body, "name"));
    const again = try post(t, &.{ .{ "method", "auth.getSession" }, .{ "api_key", "any" }, .{ "token", token } });
    try expect(std.mem.find(u8, again.body, "<error code=\"4\">") != null);

    const plain = try t.json(.POST, "/v1/me/lastfm/authorize", user.token, .{ .callback = "https://app.example/done", .api_key = "any" });
    const late = (try t.parse(Approved, plain)).redirect_to;
    const start = "https://app.example/done?token=";
    try expect(std.mem.startsWith(u8, late, start));
    _ = try t.pool.exec("update lastfm_requests set expires_at = now() - interval '1 second'", .{});
    const expired = try post(t, &.{ .{ "method", "auth.getSession" }, .{ "api_key", "any" }, .{ "token", late[start.len..] } });
    try expect(std.mem.find(u8, expired.body, "<error code=\"15\">") != null);

    try expectEqual(400, (try t.request(.GET, "/api/auth?api_key=any", &.{}, null)).status);
    try expectEqual(400, (try t.request(.GET, "/api/auth?cb=https%3A%2F%2Fapp.example", &.{}, null)).status);
    try expectEqual(400, (try t.json(.POST, "/v1/me/lastfm/authorize", user.token, .{ .callback = callback, .api_key = "" })).status);
    try expectString(try std.fmt.allocPrint(arena, "https://web.example/connect/lastfm?token={s}", .{token}), (try t.request(.GET, try std.fmt.allocPrint(arena, "/api/auth?token={s}&cb=https%3A%2F%2Fapp.example", .{token}), &.{}, null)).header("location").?);
}

test "a token seen in a callback address is useless without the app's key" {
    const t = try TestApp.start(allocator, .{});
    defer t.deinit();
    const user = try t.user("tess");
    const start = "http://nas:9078/callback?token=";
    const approved = try t.json(.POST, "/v1/me/lastfm/authorize", user.token, .{ .callback = "http://nas:9078/callback", .api_key = "a long random key" });
    const token = (try t.parse(struct { redirect_to: []const u8 }, approved)).redirect_to[start.len..];
    try expectEqual(1, try t.count("select count(*) from lastfm_requests where expires_at <= now() + interval '2 minutes'"));

    const stolen = try post(t, &.{ .{ "method", "auth.getSession" }, .{ "api_key", "guess" }, .{ "token", token } });
    try expectEqual(403, stolen.status);
    try expect(std.mem.find(u8, stolen.body, "<error code=\"4\">") != null);
    // One guess is all there is.
    const second = try post(t, &.{ .{ "method", "auth.getSession" }, .{ "api_key", "a long random key" }, .{ "token", token } });
    try expectEqual(403, second.status);
    try expectEqual(0, try t.count("select count(*) from tokens where kind = 'lastfm'"));
}

test "a callback cannot pass for another host" {
    const t = try TestApp.start(allocator, .{ .web_url = "https://web.example" });
    defer t.deinit();
    const user = try t.user("uma");
    for ([_][]const u8{
        "",                                     "app.example",
        "javascript:alert(1)",                  "ftp://app.example",
        "https://",                             "https:///path",
        "https://:443/",                        "https://bank.example@evil.example/",
        "https://evil.example\\@bank",          "https://evil.example#bank.example",
        "https://app.example/\r\nX: y",
        "https://bänk.example/",
        "https://bank.example%2eevil.example/",
    }) |callback| {
        try expectEqual(400, (try t.json(.POST, "/v1/me/lastfm/authorize", user.token, .{ .callback = callback, .api_key = "any" })).status);
        const url = try std.fmt.allocPrint(t.arena.allocator(), "/api/auth?{s}", .{try encode(t, &.{ .{ "api_key", "any" }, .{ "cb", callback } })});
        try expectEqual(400, (try t.request(.GET, url, &.{}, null)).status);
    }
    try expectEqual(0, try t.count("select count(*) from lastfm_requests"));
    // An @ or % after the host names nobody.
    try expectEqual(200, (try t.json(.POST, "/v1/me/lastfm/authorize", user.token, .{ .callback = "https://app.example/@me%20", .api_key = "any" })).status);
    // Requests nobody finished are cleared by the next one.
    _ = try t.pool.exec("update lastfm_requests set expires_at = now() - interval '2 days'", .{});
    try expectEqual(200, (try t.json(.POST, "/v1/me/lastfm/authorize", user.token, .{ .callback = "https://app.example/", .api_key = "any" })).status);
    try expectEqual(1, try t.count("select count(*) from lastfm_requests"));
}

test "an expired request token cannot be approved or exchanged" {
    const t = try TestApp.start(allocator, .{});
    defer t.deinit();
    const user = try t.user("xena");

    const issued = try t.request(.GET, "/2.0?method=auth.gettoken&api_key=any&format=json", &.{}, null);
    const token = (try t.parse(struct { token: []const u8 }, issued)).token;
    try expectEqual(1, try t.count("select round(extract(epoch from expires_at - now()) / 3600)::bigint from lastfm_requests"));
    _ = try t.pool.exec("update lastfm_requests set expires_at = now() - interval '1 second'", .{});

    try expectEqual(404, try approve(t, user, token));
    const exchange = try post(t, &.{ .{ "method", "auth.getSession" }, .{ "api_key", "any" }, .{ "token", token }, .{ "format", "json" } });
    try expectEqual(403, exchange.status);
    try expectEqual(15, (try t.parse(struct { @"error": u8, message: []const u8 }, exchange)).@"error");
    // Without a website there is nowhere to approve.
    try expectEqual(404, (try t.request(.GET, "/api/auth/?api_key=any&token=00000000000000000000000000000000", &.{}, null)).status);
}

test "the mobile flow signs in with a password" {
    const t = try TestApp.start(allocator, .{});
    defer t.deinit();
    try expectEqual(201, (try t.json(.POST, "/v1/auth/register", null, .{ .username = "yara", .password = "correct horse" })).status);

    const granted = try post(t, &.{ .{ "method", "auth.getMobileSession" }, .{ "api_key", "any" }, .{ "username", "yara" }, .{ "password", "correct horse" } });
    try expectEqual(200, granted.status);
    try expectString("yara", try element(granted.body, "name"));
    try expectEqual(32, (try element(granted.body, "key")).len);

    const refused = try post(t, &.{ .{ "method", "auth.getMobileSession" }, .{ "api_key", "any" }, .{ "username", "yara" }, .{ "password", "wrong password" } });
    try expectEqual(403, refused.status);
    try expect(std.mem.find(u8, refused.body, "<lfm status=\"failed\">") != null);
    try expect(std.mem.find(u8, refused.body, "<error code=\"4\">") != null);
    // Credentials must not travel in a URL.
    try expectEqual(400, (try t.request(.GET, "/2.0/?method=auth.getMobileSession&api_key=any&username=yara&password=x", &.{}, null)).status);
}

test "a single scrobble answers like the documented sample" {
    const t = try TestApp.start(allocator, .{});
    defer t.deinit();
    const key = try sessionKey(t, try t.user("zed"));

    const response = try post(t, &.{ .{ "method", "track.scrobble" }, .{ "api_key", "any" }, .{ "sk", key }, .{ "artist", "Test Artist" }, .{ "track", "Test Track" }, .{ "timestamp", "1287140447" } });
    try expectEqual(200, response.status);
    try expectString(
        \\<?xml version='1.0' encoding='utf-8'?>
        \\<lfm status="ok">
        \\  <scrobbles accepted="1" ignored="0">
        \\    <scrobble>
        \\      <track corrected="0">Test Track</track>
        \\      <artist corrected="0">Test Artist</artist>
        \\      <album corrected="0"></album>
        \\      <albumArtist corrected="0"></albumArtist>
        \\      <timestamp>1287140447</timestamp>
        \\      <ignoredMessage code="0"></ignoredMessage>
        \\    </scrobble>
        \\  </scrobbles>
        \\</lfm>
        \\
    , response.body);
}

test "a batch with one bad item stores the rest and escapes names" {
    const t = try TestApp.start(allocator, .{});
    defer t.deinit();
    const key = try sessionKey(t, try t.user("abe"));

    const response = try post(t, &.{
        .{ "method", "track.scrobble" },       .{ "api_key", "any" },                 .{ "sk", key },
        .{ "artist[0]", "AC/DC & <Friends>" }, .{ "track[0]", "\"Quote\" 'n' roll" }, .{ "timestamp[0]", "1700000000" },
        .{ "album[0]", "Back" },               .{ "duration[0]", "200" },             .{ "artist[1]", "A" },
        .{ "track[1]", "Old" },                .{ "timestamp[1]", "5" },              .{ "artist[2]", "A" },
        .{ "track[2]", "T" },                  .{ "timestamp[2]", "1700000300" },
    });
    try expectEqual(200, response.status);
    try expect(std.mem.find(u8, response.body, "<scrobbles accepted=\"2\" ignored=\"1\">") != null);
    try expect(std.mem.find(u8, response.body, "<artist corrected=\"0\">AC/DC &amp; &lt;Friends&gt;</artist>") != null);
    try expect(std.mem.find(u8, response.body, "<track corrected=\"0\">&quot;Quote&quot; &apos;n&apos; roll</track>") != null);
    try expect(std.mem.find(u8, response.body, "<ignoredMessage code=\"3\">") != null);
    try expectEqual(2, try t.count("select count(*) from scrobbles"));
    try expectEqual(1, try t.count("select count(*) from scrobbles where duration_ms = 200000"));
}

test "JSON responses carry text nodes, counts twice and arrays only for several" {
    const t = try TestApp.start(allocator, .{});
    defer t.deinit();
    const key = try sessionKey(t, try t.user("bea"));

    const Text = struct { corrected: []const u8, @"#text": []const u8 };
    const Entry = struct { artist: Text, timestamp: []const u8, ignoredMessage: struct { code: []const u8 } };
    const Counts = struct { accepted: u32, ignored: u32 };
    const single = try post(t, &.{ .{ "method", "Track.Scrobble" }, .{ "api_key", "any" }, .{ "sk", key }, .{ "format", "json" }, .{ "artist", "A" }, .{ "track", "T" }, .{ "timestamp", "1700000000" } });
    const one = (try t.parse(struct { scrobbles: struct { scrobble: Entry, accepted: u32, ignored: u32, @"@attr": Counts } }, single)).scrobbles;
    try expectEqual(1, one.accepted);
    try expectEqual(1, one.@"@attr".accepted);
    try expectString("0", one.scrobble.artist.corrected);
    try expectString("A", one.scrobble.artist.@"#text");
    try expectString("1700000000", one.scrobble.timestamp);

    // The same play again counts as accepted.
    const several = try post(t, &.{ .{ "method", "track.scrobble" }, .{ "api_key", "any" }, .{ "sk", key }, .{ "format", "json" }, .{ "artist[0]", "A" }, .{ "track[0]", "T" }, .{ "timestamp[0]", "1700000000" }, .{ "artist[1]", " " }, .{ "track[1]", "T" }, .{ "timestamp[1]", "1700000000" } });
    const many = (try t.parse(struct { scrobbles: struct { scrobble: []const Entry, accepted: u32, ignored: u32 } }, several)).scrobbles;
    try expectEqual(1, many.accepted);
    try expectEqual(1, many.ignored);
    try expectString("1", many.scrobble[1].ignoredMessage.code);
}

test "now playing through Last.fm" {
    const t = try TestApp.start(allocator, .{});
    defer t.deinit();
    const key = try sessionKey(t, try t.user("cal"));

    const response = try post(t, &.{ .{ "method", "track.updateNowPlaying" }, .{ "api_key", "any" }, .{ "sk", key }, .{ "artist", "Test Artist" }, .{ "track", "Test Track" }, .{ "duration", "100" } });
    try expectEqual(200, response.status);
    try expectString(
        \\<?xml version='1.0' encoding='utf-8'?>
        \\<lfm status="ok">
        \\  <nowplaying>
        \\    <track corrected="0">Test Track</track>
        \\    <artist corrected="0">Test Artist</artist>
        \\    <album corrected="0"></album>
        \\    <albumArtist corrected="0"></albumArtist>
        \\    <ignoredMessage code="0"></ignoredMessage>
        \\  </nowplaying>
        \\</lfm>
        \\
    , response.body);
    try expectEqual(100, try t.count("select round(extract(epoch from expires_at - started_at))::bigint from now_playing"));
}

test "protocol errors have the documented codes and statuses" {
    const t = try TestApp.start(allocator, .{});
    defer t.deinit();
    const key = try sessionKey(t, try t.user("dee"));

    var too_many: std.ArrayList(Param) = .empty;
    const arena = t.arena.allocator();
    try too_many.appendSlice(arena, &.{ .{ "method", "track.scrobble" }, .{ "api_key", "any" }, .{ "sk", key } });
    for (0..51) |i| {
        try too_many.append(arena, .{ try std.fmt.allocPrint(arena, "artist[{d}]", .{i}), "A" });
        try too_many.append(arena, .{ try std.fmt.allocPrint(arena, "track[{d}]", .{i}), "T" });
        try too_many.append(arena, .{ try std.fmt.allocPrint(arena, "timestamp[{d}]", .{i}), "1700000000" });
    }

    const cases = [_]struct { params: []const Param, code: u8, status: u16 }{
        .{ .params = &.{ .{ "method", "album.love" }, .{ "api_key", "any" } }, .code = 3, .status = 400 },
        .{ .params = &.{.{ "method", "auth.getToken" }}, .code = 10, .status = 400 },
        .{ .params = &.{ .{ "method", "track.scrobble" }, .{ "api_key", "any" }, .{ "sk", "0000" }, .{ "artist", "A" }, .{ "track", "T" }, .{ "timestamp", "1700000000" } }, .code = 9, .status = 403 },
        .{ .params = &.{ .{ "method", "track.scrobble" }, .{ "api_key", "any" }, .{ "sk", key }, .{ "artist", "A" } }, .code = 6, .status = 400 },
        .{ .params = too_many.items, .code = 6, .status = 400 },
    };
    for (cases) |case| {
        var params: std.ArrayList(Param) = .empty;
        try params.appendSlice(arena, case.params);
        try params.append(arena, .{ "format", "json" });
        const response = try post(t, params.items);
        try expectEqual(case.status, response.status);
        try expectEqual(case.code, (try t.parse(struct { @"error": u8 }, response)).@"error");
    }
    try expectEqual(0, try t.count("select count(*) from scrobbles"));
}

test "one play sent through all three protocols at once is stored once" {
    const t = try TestApp.start(allocator, .{});
    defer t.deinit();
    const user = try t.user("eli");
    const key = try sessionKey(t, user);
    const arena = t.arena.allocator();

    const Send = struct {
        fn run(port: u16, path: []const u8, authorization: []const u8, content_type: []const u8, body: []const u8) !void {
            var client: std.http.Client = .{ .io = std.testing.io, .allocator = std.testing.allocator };
            defer client.deinit();
            var buffer: [64]u8 = undefined;
            const url = try std.fmt.bufPrint(&buffer, "http://127.0.0.1:{d}{s}", .{ port, path });
            const result = try client.fetch(.{
                .location = .{ .url = url },
                .payload = body,
                .keep_alive = false,
                .extra_headers = &.{ .{ .name = "authorization", .value = authorization }, .{ .name = "content-type", .value = content_type } },
            });
            try expectEqual(std.http.Status.ok, result.status);
        }
    };
    const io = std.testing.io;
    var native = try io.concurrent(Send.run, .{ t.port, "/v1/scrobbles", try std.fmt.allocPrint(arena, "Bearer {s}", .{user.token}), "application/json", "{\"scrobbles\":[{\"artist\":\"Björk\",\"title\":\"Jóga\",\"listened_at\":1700000000}]}" });
    var listenbrainz = try io.concurrent(Send.run, .{ t.port, "/1/submit-listens", try std.fmt.allocPrint(arena, "Token {s}", .{user.token}), "application/json", "{\"listen_type\":\"single\",\"payload\":[{\"listened_at\":1700000000,\"track_metadata\":{\"artist_name\":\"BJÖRK\",\"track_name\":\"jóga\"}}]}" });
    var lastfm = try io.concurrent(Send.run, .{ t.port, "/2.0/", "none", "application/x-www-form-urlencoded", try encode(t, &.{ .{ "method", "track.scrobble" }, .{ "api_key", "any" }, .{ "sk", key }, .{ "artist", "björk" }, .{ "track", "JÓGA" }, .{ "timestamp", "1700000000" } }) });
    const a = native.await(io);
    const b = listenbrainz.await(io);
    const c = lastfm.await(io);
    try a;
    try b;
    try c;
    try expectEqual(1, try t.count("select count(*) from scrobbles"));
}

test "a full batch with every documented parameter keeps all 50 plays" {
    const t = try TestApp.start(allocator, .{});
    defer t.deinit();
    const key = try sessionKey(t, try t.user("fred"));
    const arena = t.arena.allocator();

    var params: std.ArrayList(Param) = .empty;
    try params.appendSlice(arena, &.{ .{ "method", "track.scrobble" }, .{ "api_key", "any" }, .{ "api_sig", "x" }, .{ "sk", key } });
    for (0..50) |i| {
        for ([_][]const u8{ "artist", "track", "timestamp", "album", "albumArtist", "duration", "trackNumber", "mbid", "context", "streamId", "chosenByUser" }) |name| {
            const value = if (std.mem.eql(u8, name, "timestamp")) try std.fmt.allocPrint(arena, "{d}", .{1_700_000_000 + i}) else "1";
            try params.append(arena, .{ try std.fmt.allocPrint(arena, "{s}[{d}]", .{ name, i }), value });
        }
    }
    try expectEqual(200, (try post(t, params.items)).status);
    try expectEqual(50, try t.count("select count(*) from scrobbles"));
}

test "request tokens are rate limited per address" {
    const t = try TestApp.start(allocator, .{});
    defer t.deinit();
    for (0..30) |_| try expectEqual(200, (try t.request(.GET, "/2.0/?method=auth.getToken&api_key=any", &.{}, null)).status);
    const limited = try t.request(.GET, "/2.0/?method=auth.getToken&api_key=any", &.{}, null);
    try expectEqual(400, limited.status);
    try expect(std.mem.find(u8, limited.body, "<error code=\"29\">") != null);
    try expectEqual(30, try t.count("select count(*) from lastfm_requests"));
}

test "a broken percent escape is the caller's mistake in every protocol" {
    const t = try TestApp.start(allocator, .{});
    defer t.deinit();
    const lastfm = try t.request(.GET, "/2.0/?method=auth.getToken&api_key=%zz", &.{}, null);
    try expectEqual(400, lastfm.status);
    try expect(std.mem.find(u8, lastfm.body, "<error code=\"6\">") != null);
    const native = try t.request(.GET, "/v1/genres?q=%zz", &.{}, null);
    try expectEqual(400, native.status);
    try expect(std.mem.find(u8, native.body, "invalid_request") != null);
}
