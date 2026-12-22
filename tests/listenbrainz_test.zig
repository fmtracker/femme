const std = @import("std");
const harness = @import("harness.zig");

const TestApp = harness.TestApp;
const allocator = std.testing.allocator;
const expectEqual = std.testing.expectEqual;
const expectString = std.testing.expectEqualStrings;

/// The complete document from https://listenbrainz.readthedocs.io/en/latest/users/json.html, unchanged.
const documented =
    \\{
    \\  "listen_type": "single",
    \\  "payload": [
    \\    {
    \\      "listened_at": 1443521965,
    \\      "track_metadata": {
    \\        "additional_info": {
    \\          "media_player": "Rhythmbox",
    \\          "submission_client": "Rhythmbox ListenBrainz Plugin",
    \\          "submission_client_version": "1.0",
    \\          "release_mbid": "bf9e91ea-8029-4a04-a26a-224e00a83266",
    \\          "artist_mbids": [
    \\            "db92a151-1ac2-438b-bc43-b82e149ddd50"
    \\          ],
    \\          "recording_mbid": "98255a8c-017a-4bc7-8dd6-1fa36124572b",
    \\          "tags": [ "you", "just", "got", "rick rolled!"],
    \\          "duration_ms": 222000
    \\        },
    \\        "artist_name": "Rick Astley",
    \\        "track_name": "Never Gonna Give You Up",
    \\        "release_name": "Whenever you need somebody"
    \\      }
    \\    }
    \\  ]
    \\}
;

fn call(t: *TestApp, method: std.http.Method, path: []const u8, token: ?[]const u8, body: ?[]const u8) !harness.Response {
    if (token) |value| {
        const header = try std.fmt.allocPrint(t.arena.allocator(), "Token {s}", .{value});
        return t.request(method, path, &.{.{ .name = "authorization", .value = header }}, body);
    }
    return t.request(method, path, &.{}, body);
}

test "the documented submission is stored once however often it is sent" {
    const t = try TestApp.start(allocator, .{});
    defer t.deinit();
    const user = try t.user("rick");
    const token = try t.newToken(user.id, .api);

    for (0..2) |_| {
        const response = try call(t, .POST, "/1/submit-listens", token, documented);
        try expectEqual(200, response.status);
        try expectString("{\"status\":\"ok\"}", response.body);
    }
    try expectEqual(1, try t.count(
        \\select count(*) from scrobbles s join tracks tr on tr.id = s.track_id join artists a on a.id = tr.artist_id
        \\join albums al on al.id = s.album_id
        \\where a.name = 'Rick Astley' and tr.title = 'Never Gonna Give You Up' and al.title = 'Whenever you need somebody'
        \\  and s.duration_ms = 222000 and tr.mbid = '98255a8c-017a-4bc7-8dd6-1fa36124572b'
        \\  and s.client = 'Rhythmbox ListenBrainz Plugin' and s.source = 'listenbrainz' and s.listened_at = to_timestamp(1443521965)
    ));
}

test "durations in seconds are read, and a short play is the player's call" {
    const t = try TestApp.start(allocator, .{});
    defer t.deinit();
    const user = try t.user("sue");

    const response = try call(t, .POST, "/1/submit-listens", user.token,
        \\{"listen_type":"import","payload":[{"listened_at":1700000000,"track_metadata":{"artist_name":"A","track_name":"T",
        \\"additional_info":{"duration":200,"duration_played":3}}}]}
    );
    try expectEqual(200, response.status);
    try expectEqual(1, try t.count("select count(*) from scrobbles where duration_ms = 200000 and played_ms = 3000"));
}

test "an invalid request is rejected whole with the ListenBrainz error shape" {
    const t = try TestApp.start(allocator, .{});
    defer t.deinit();
    const user = try t.user("tom");

    const good = "{\"listened_at\":1700000000,\"track_metadata\":{\"artist_name\":\"A\",\"track_name\":\"T\"}}";
    const bodies = [_][]const u8{
        "{\"listen_type\":\"single\",\"payload\":[" ++ good ++ "," ++ good ++ "]}",
        "{\"listen_type\":\"import\",\"payload\":[]}",
        "{\"listen_type\":\"other\",\"payload\":[" ++ good ++ "]}",
        "{\"listen_type\":\"playing_now\",\"payload\":[" ++ good ++ "]}",
        "{\"listen_type\":\"single\",\"payload\":[{\"track_metadata\":{\"artist_name\":\"A\",\"track_name\":\"T\"}}]}",
        "{\"listen_type\":\"import\",\"payload\":[" ++ good ++ ",{\"listened_at\":1700000001,\"track_metadata\":{\"artist_name\":\"\",\"track_name\":\"T\"}}]}",
        "{\"listen_type\":\"import\",\"payload\":[" ++ good ++ ",{\"listened_at\":5,\"track_metadata\":{\"artist_name\":\"A\",\"track_name\":\"U\"}}]}",
        "{",
    };
    for (bodies) |body| {
        const response = try call(t, .POST, "/1/submit-listens", user.token, body);
        try expectEqual(400, response.status);
        const failure = try t.parse(struct { code: u16, @"error": []const u8 }, response);
        try expectEqual(400, failure.code);
    }
    try expectEqual(0, try t.count("select count(*) from scrobbles"));

    const anonymous = try call(t, .POST, "/1/submit-listens", null, "{}");
    try expectEqual(401, anonymous.status);
    try expectEqual(401, (try t.parse(struct { code: u16, @"error": []const u8 }, anonymous)).code);
}

test "playing now is set without a timestamp and can be deleted" {
    const t = try TestApp.start(allocator, .{});
    defer t.deinit();
    const user = try t.user("uma");

    const response = try call(t, .POST, "/1/submit-listens", user.token,
        \\{"listen_type":"playing_now","payload":[{"track_metadata":{"artist_name":"A","track_name":"T"}}]}
    );
    try expectEqual(200, response.status);
    try expectEqual(1, try t.count("select count(*) from now_playing"));
    const deleted = try call(t, .POST, "/1/playing-now/delete", user.token, "{}");
    try expectEqual(200, deleted.status);
    try expectString("{\"status\":\"ok\"}", deleted.body);
    try expectEqual(0, try t.count("select count(*) from now_playing"));
}

test "validate-token describes the token" {
    const t = try TestApp.start(allocator, .{});
    defer t.deinit();
    const user = try t.user("vic");

    const valid = try call(t, .GET, "/1/validate-token", user.token, null);
    try expectEqual(200, valid.status);
    try expectString("{\"code\":200,\"message\":\"Token valid.\",\"valid\":true,\"user_name\":\"vic\"}", valid.body);
    const invalid = try call(t, .GET, "/1/validate-token", "00000000000000000000000000000000", null);
    try expectEqual(200, invalid.status);
    try expectString("{\"code\":200,\"message\":\"Token invalid.\",\"valid\":false}", invalid.body);
    try expectEqual(400, (try call(t, .GET, "/1/validate-token", null, null)).status);
}
