//! Requests recorded from real players against `femme serve`, secrets replaced by placeholders.
//! listenbrainz-mpd 2.6.0 and yams 0.7.3 playing one 66 second file through MPD.
const std = @import("std");
const harness = @import("harness.zig");

const TestApp = harness.TestApp;
const allocator = std.testing.allocator;
const expectEqual = std.testing.expectEqual;

const Recorded = struct {
    method: []const u8,
    target: []const u8,
    content_type: ?[]const u8,
    user_agent: ?[]const u8,
    authorization: ?[]const u8,
    body: []const u8,
};

const Secret = struct { placeholder: []const u8, value: []const u8 };

fn replay(t: *TestApp, request: Recorded, secrets: []const Secret) !harness.Response {
    const arena = t.arena.allocator();
    var target = request.target;
    var body = request.body;
    var authorization = request.authorization;
    for (secrets) |secret| {
        target = try std.mem.replaceOwned(u8, arena, target, secret.placeholder, secret.value);
        body = try std.mem.replaceOwned(u8, arena, body, secret.placeholder, secret.value);
        if (authorization) |header| authorization = try std.mem.replaceOwned(u8, arena, header, secret.placeholder, secret.value);
    }
    var headers: std.ArrayList(std.http.Header) = .empty;
    if (request.content_type) |value| try headers.append(arena, .{ .name = "content-type", .value = value });
    if (authorization) |value| try headers.append(arena, .{ .name = "authorization", .value = value });
    const method = std.meta.stringToEnum(std.http.Method, request.method).?;
    const response = try t.request(method, target, headers.items, if (method == .POST) body else null);
    expectEqual(200, response.status) catch |err| {
        std.debug.print("{s} {s}: {s}\n", .{ request.method, request.target, response.body });
        return err;
    };
    return response;
}

fn recorded(t: *TestApp, comptime file: []const u8) ![]const Recorded {
    return std.json.parseFromSliceLeaky([]const Recorded, t.arena.allocator(), @embedFile("fixtures/players/" ++ file), .{});
}

test "listenbrainz-mpd's requests are accepted" {
    const t = try TestApp.start(allocator, .{});
    defer t.deinit();
    const user = try t.user("lbm");
    const token = try t.newToken(user.id, .api);

    for (try recorded(t, "listenbrainz-mpd.json")) |request| {
        _ = try replay(t, request, &.{.{ .placeholder = "LISTENBRAINZ_TOKEN", .value = token }});
    }
    try expectEqual(1, try t.count("select count(*) from scrobbles where source = 'listenbrainz' and duration_ms = 66000"));
}

test "yams signs in and its requests are accepted" {
    const t = try TestApp.start(allocator, .{});
    defer t.deinit();
    const user = try t.user("yams");
    var secrets = [_]Secret{
        .{ .placeholder = "REQUEST_TOKEN", .value = "" },
        .{ .placeholder = "SESSION_KEY", .value = "" },
    };

    for (try recorded(t, "yams.json")) |request| {
        const response = try replay(t, request, &secrets);
        if (std.mem.find(u8, request.target, "auth.gettoken") != null) {
            secrets[0].value = between(response.body, "<token>", "</token>");
            try expectEqual(204, (try t.json(.POST, "/v1/me/lastfm/approve", user.token, .{ .token = secrets[0].value })).status);
        }
        if (std.mem.find(u8, request.target, "auth.getsession") != null) secrets[1].value = between(response.body, "<key>", "</key>");
    }
    // It sends `timestamp=1797925659.4576037` and `duration=66.000`.
    try expectEqual(1, try t.count("select count(*) from scrobbles where source = 'lastfm' and duration_ms = 66000 and listened_at = to_timestamp(1797925659)"));
    try expectEqual(66, try t.count("select round(extract(epoch from expires_at - started_at))::bigint from now_playing"));
}

fn between(text: []const u8, open: []const u8, close: []const u8) []const u8 {
    const start = std.mem.find(u8, text, open).? + open.len;
    return text[start..std.mem.findPos(u8, text, start, close).?];
}
