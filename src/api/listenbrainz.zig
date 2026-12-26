//! The ListenBrainz submission protocol, `/1`.
const std = @import("std");
const httpz = @import("httpz");
const api = @import("common.zig");
const auth = @import("../auth.zig");
const Loose = @import("../imports.zig").Loose;
const scrobbles = @import("../scrobbles.zig");
const RequestContext = @import("../app.zig").RequestContext;

/// For players that take the whole address to send plays to, such as Web Scrobbler.
pub const short_path = "/listenbrainz";

pub fn routes(router: anytype) void {
    for ([_][]const u8{ "/1/submit-listens", short_path }) |path| {
        router.post(path, submitListens, .{});
        router.options(path, preflight, .{});
    }
    router.get("/1/validate-token", validateToken, .{});
    router.post("/1/playing-now/delete", deletePlayingNow, .{});
}

pub fn fail(res: *httpz.Response, status: u16, message: []const u8) !void {
    res.status = status;
    try res.json(.{ .code = status, .@"error" = message }, .{});
}

/// A browser extension calls from its own origin. A caller is known by the token it sends and never
/// by a cookie, so any origin may.
fn allowAnyOrigin(res: *httpz.Response) void {
    const name = "Access-Control-Allow-Origin";
    if (res.headers.get(name) == null) res.header(name, "*");
}

fn preflight(_: *RequestContext, _: *httpz.Request, res: *httpz.Response) !void {
    allowAnyOrigin(res);
    res.header("Access-Control-Allow-Methods", "POST");
    res.header("Access-Control-Allow-Headers", "Authorization, Content-Type");
    res.header("Access-Control-Max-Age", "86400");
    res.status = 204;
}

/// The caller, if its token may submit plays.
fn submitter(context: *RequestContext, req: *httpz.Request) !?auth.Identity {
    const caller = try context.identify(req, "Token") orelse return null;
    return if (caller.allows(.scrobble)) caller else null;
}

const Listen = struct {
    listened_at: ?i64 = null,
    track_metadata: struct {
        artist_name: []const u8,
        track_name: []const u8,
        release_name: ?[]const u8 = null,
        additional_info: Loose(Info) = .{},
    },

    /// Anything a player likes to add. A web page's length of a track can have a fraction, and
    /// none of this is worth losing a play over.
    const Info = struct {
        recording_mbid: Loose([]const u8) = .{},
        release_artist_name: Loose([]const u8) = .{},
        duration_ms: Loose(i64) = .{},
        duration: Loose(i64) = .{},
        duration_played_ms: Loose(i64) = .{},
        duration_played: Loose(i64) = .{},
        submission_client: Loose([]const u8) = .{},
    };

    fn submission(listen: Listen, listened_at: i64) scrobbles.Submission {
        const metadata = listen.track_metadata;
        const info: Info = metadata.additional_info.value orelse .{};
        return .{
            .artist = metadata.artist_name,
            .title = metadata.track_name,
            .album = metadata.release_name,
            .album_artist = info.release_artist_name.value,
            .recording_mbid = info.recording_mbid.value,
            .listened_at = listened_at,
            .duration_ms = scrobbles.validDuration(info.duration_ms.value orelse milliseconds(info.duration.value)),
            .played_ms = scrobbles.validDuration(info.duration_played_ms.value orelse milliseconds(info.duration_played.value)),
            .client = info.submission_client.value,
            .rule = .client,
        };
    }

    fn milliseconds(seconds: ?i64) ?i64 {
        return std.math.mul(i64, seconds orelse return null, 1000) catch null;
    }
};

const Document = struct {
    listen_type: enum { single, playing_now, import },
    payload: []const Listen,
};

fn submitListens(context: *RequestContext, req: *httpz.Request, res: *httpz.Response) !void {
    allowAnyOrigin(res);
    const caller = try submitter(context, req) orelse return fail(res, 401, "invalid authorization token");
    const document = api.parseBody(Document, req) catch return fail(res, 400, "invalid JSON document");
    const count = document.payload.len;
    const max: usize = if (document.listen_type == .import) 1000 else 1;
    if (count == 0 or count > max) return fail(res, 400, "single and playing_now take one listen, import 1 to 1000");

    if (document.listen_type == .playing_now) {
        const listen = document.payload[0];
        if (listen.listened_at != null) return fail(res, 400, "playing_now takes no listened_at");
        scrobbles.setNowPlaying(context.app, req.arena, caller.user_id, listen.submission(0)) catch |err| switch (err) {
            error.BadArtist, error.BadTrack => return fail(res, 400, "invalid artist_name or track_name"),
            else => return err,
        };
        return res.json(.{ .status = "ok" }, .{});
    }

    const items = try req.arena.alloc(scrobbles.Submission, count);
    for (document.payload, items) |listen, *item| {
        item.* = listen.submission(listen.listened_at orelse return fail(res, 400, "listened_at is required"));
        if (scrobbles.rejection(context.app, item.*)) |reason| return fail(res, 400, @tagName(reason));
    }
    _ = try scrobbles.submit(context.app, req.arena, caller.user_id, .listenbrainz, items);
    try res.json(.{ .status = "ok" }, .{});
}

fn validateToken(context: *RequestContext, req: *httpz.Request, res: *httpz.Response) !void {
    if (req.header("authorization") == null) return fail(res, 400, "you need to provide an Authorization token");
    const caller = try submitter(context, req) orelse
        return res.json(.{ .code = 200, .message = "Token invalid.", .valid = false }, .{});
    try res.json(.{ .code = 200, .message = "Token valid.", .valid = true, .user_name = caller.username }, .{});
}

fn deletePlayingNow(context: *RequestContext, req: *httpz.Request, res: *httpz.Response) !void {
    const caller = try submitter(context, req) orelse return fail(res, 401, "invalid authorization token");
    try scrobbles.clearNowPlaying(context.app, caller.user_id);
    try res.json(.{ .status = "ok" }, .{});
}
