//! The Last.fm 2.0 methods players use to sign in and scrobble. `lastfm_reads.zig` has the reads.
//!
//! Any `api_key` and `api_sig` are accepted: players ship with Last.fm's own key and secret,
//! which we cannot know. The secret session key `sk` is what authenticates a user.
const std = @import("std");
const httpz = @import("httpz");
const api = @import("common.zig");
const auth = @import("../auth.zig");
const db = @import("../db/db.zig");
const catalog = @import("../catalog.zig");
const corrections = @import("../corrections.zig");
const reads = @import("lastfm_reads.zig");
const oauth = @import("oauth.zig");
const scrobbles = @import("../scrobbles.zig");
const loves = @import("../loves.zig");
const RequestContext = @import("../app.zig").RequestContext;

const max_batch = 50;

pub fn routes(router: anytype) void {
    router.get("/2.0", handle, .{});
    router.post("/2.0", handle, .{});
    router.get("/api/auth", redirectToWebsite, .{});
    router.post("/v1/me/lastfm/approve", approve, .{});
    router.post("/v1/me/lastfm/authorize", authorizeCallback, .{});
}

const Format = enum { xml, json };

const Failure = enum(u8) {
    unknown_method = 3,
    bad_credentials = 4,
    missing_parameter = 6,
    bad_session = 9,
    missing_api_key = 10,
    not_approved = 14,
    token_expired = 15,
    internal = 16,
    rate_limited = 29,

    fn status(failure: Failure) u16 {
        return switch (failure) {
            .bad_credentials, .bad_session, .not_approved, .token_expired => 403,
            .internal => 503,
            else => 400,
        };
    }
};

pub const Call = struct {
    context: *RequestContext,
    req: *httpz.Request,
    res: *httpz.Response,
    format: Format,

    /// A parameter from the POST body, or else the query string.
    pub fn param(call: Call, name: []const u8) !?[]const u8 {
        if (call.req.method == .POST) {
            if ((try call.req.formData()).get(name)) |value| return value;
        }
        return (try call.req.query()).get(name);
    }

    pub fn fail(call: Call, failure: Failure, message: []const u8) !void {
        try writeFailure(call.res, call.format, failure, message);
    }

    /// Answers with the fields of `value`: the JSON body, or the elements inside `<lfm>`.
    pub fn ok(call: Call, value: anytype) !void {
        switch (call.format) {
            .json => try call.res.json(value, .{ .emit_null_optional_fields = false }),
            .xml => {
                call.res.content_type = .XML;
                const out = call.res.writer();
                try out.writeAll(xml_declaration ++ "<lfm status=\"ok\">\n");
                try writeFields(out, value, 1);
                try out.writeAll("</lfm>\n");
            },
        }
    }
};

/// Last.fm's JSON is its XML with attributes under `@attr`, or beside `#text` in an element that
/// has text, so a value shaped for JSON says everything the XML needs.
fn writeFields(out: *std.Io.Writer, value: anytype, depth: usize) !void {
    inline for (@typeInfo(@TypeOf(value)).@"struct".field_names) |name| {
        if (comptime !std.mem.eql(u8, name, "@attr")) try writeElement(out, name, @field(value, name), depth);
    }
}

fn writeElement(out: *std.Io.Writer, comptime name: []const u8, value: anytype, depth: usize) !void {
    const T = @TypeOf(value);
    switch (@typeInfo(T)) {
        .optional => if (value) |present| try writeElement(out, name, present, depth),
        .@"struct" => {
            try out.splatByteAll(' ', 2 * depth);
            try out.writeAll("<" ++ name);
            if (@hasField(T, "#text")) {
                try writeAttributes(out, value);
                try out.writeByte('>');
                try escape(out, value.@"#text");
            } else {
                if (@hasField(T, "@attr")) try writeAttributes(out, value.@"@attr");
                try out.writeAll(">\n");
                try writeFields(out, value, depth + 1);
                try out.splatByteAll(' ', 2 * depth);
            }
            try out.writeAll("</" ++ name ++ ">\n");
        },
        .int, .comptime_int => {
            try out.splatByteAll(' ', 2 * depth);
            try out.print("<" ++ name ++ ">{d}</" ++ name ++ ">\n", .{value});
        },
        else => if (comptime isText(T)) {
            try out.splatByteAll(' ', 2 * depth);
            try out.writeAll("<" ++ name ++ ">");
            try escape(out, value);
            try out.writeAll("</" ++ name ++ ">\n");
        } else for (value) |item| try writeElement(out, name, item, depth),
    }
}

fn isText(comptime T: type) bool {
    const pointer = @typeInfo(T).pointer;
    return pointer.child == u8 or pointer.size == .one;
}

fn writeAttributes(out: *std.Io.Writer, value: anytype) !void {
    if (@typeInfo(@TypeOf(value)) == .optional) {
        if (value) |present| try writeAttributes(out, present);
        return;
    }
    inline for (@typeInfo(@TypeOf(value)).@"struct".field_names) |name| {
        if (comptime std.mem.eql(u8, name, "#text")) continue;
        const field = @field(value, name);
        try out.writeAll(" " ++ name ++ "=\"");
        if (@typeInfo(@TypeOf(field)) == .int) try out.print("{d}", .{field}) else try escape(out, field);
        try out.writeByte('"');
    }
}

fn writeFailure(res: *httpz.Response, format: Format, failure: Failure, message: []const u8) !void {
    res.status = failure.status();
    switch (format) {
        .json => try res.json(.{ .@"error" = @backingInt(failure), .message = message }, .{}),
        .xml => {
            res.content_type = .XML;
            const out = res.writer();
            try out.print(xml_declaration ++ "<lfm status=\"failed\">\n  <error code=\"{d}\">", .{@backingInt(failure)});
            try escape(out, message);
            try out.writeAll("</error>\n</lfm>\n");
        },
    }
}

/// For errors no handler answered. Players retry error 16.
pub fn fail(req: *httpz.Request, res: *httpz.Response, bad_request: bool) !void {
    var format: Format = .xml;
    // A query that cannot be parsed may be why we are here.
    if (req.query()) |query| {
        if (query.get("format")) |name| format = std.meta.stringToEnum(Format, name) orelse .xml;
    } else |_| {}
    if (bad_request) return writeFailure(res, format, .missing_parameter, "malformed parameters");
    try writeFailure(res, format, .internal, "temporary error, please try again");
}

const Method = enum {
    @"auth.gettoken",
    @"auth.getsession",
    @"auth.getmobilesession",
    @"track.updatenowplaying",
    @"track.removenowplaying",
    @"track.scrobble",
    @"track.love",
    @"track.unlove",
};

fn handle(context: *RequestContext, req: *httpz.Request, res: *httpz.Response) !void {
    var call: Call = .{ .context = context, .req = req, .res = res, .format = .xml };
    if (try call.param("format")) |name| {
        if (std.ascii.eqlIgnoreCase(name, "json")) call.format = .json;
    }
    const name = try call.param("method") orelse return call.fail(.missing_parameter, "method is required");
    var buffer: [32]u8 = undefined;
    const lower = if (name.len <= buffer.len) std.ascii.lowerString(&buffer, name) else "";
    const read = std.meta.stringToEnum(reads.Method, lower);
    const other = std.meta.stringToEnum(Method, lower);
    if (read == null and other == null) return call.fail(.unknown_method, "no method with that name");
    const api_key = try call.param("api_key") orelse "";
    if (api_key.len == 0) return call.fail(.missing_api_key, "api_key is required");
    const method = other orelse return reads.handle(call, read.?);
    if (method != .@"auth.gettoken" and method != .@"auth.getsession" and req.method != .POST)
        return call.fail(.unknown_method, "this method needs POST");

    switch (method) {
        .@"auth.gettoken" => try getToken(call, api_key),
        .@"auth.getsession" => try getSession(call, api_key),
        .@"auth.getmobilesession" => try getMobileSession(call),
        .@"track.updatenowplaying" => try updateNowPlaying(call),
        .@"track.removenowplaying" => try removeNowPlaying(call),
        .@"track.scrobble" => try scrobble(call),
        .@"track.love" => try love(call, true),
        .@"track.unlove" => try love(call, false),
    }
}

const xml_declaration = "<?xml version='1.0' encoding='utf-8'?>\n";

fn escape(out: *std.Io.Writer, text: []const u8) !void {
    for (text, 0..) |c, i| switch (c) {
        '&' => try out.writeAll("&amp;"),
        '<' => try out.writeAll("&lt;"),
        '>' => try out.writeAll("&gt;"),
        '"' => try out.writeAll("&quot;"),
        '\'' => try out.writeAll("&apos;"),
        // XML forbids U+FFFE and U+FFFF even escaped, so they become U+FFFD, which differs in the last byte.
        0xbe, 0xbf => try out.writeByte(if (std.mem.endsWith(u8, text[0..i], "\xef\xbf")) 0xbd else c),
        else => try out.writeByte(c),
    };
}

/// Whether the database can keep it with a request token.
fn validApiKey(api_key: []const u8) bool {
    return api_key.len > 0 and api_key.len <= 200 and std.unicode.utf8ValidateSlice(api_key) and std.mem.findScalar(u8, api_key, 0) == null;
}

fn getToken(call: Call, api_key: []const u8) !void {
    const app = call.context.app;
    if (!validApiKey(api_key)) return call.fail(.missing_api_key, "invalid api_key");
    const secret = try auth.newSecret(app.io);
    const bucket = try std.fmt.allocPrint(call.req.arena, "gettoken:{s}", .{try call.context.clientIp(call.req)});
    const conn = try app.pool.acquire();
    defer app.pool.release(conn);
    // Anyone may ask for one and each is a row.
    if (try auth.hit(conn, bucket, 60 * 60) > 30) return call.fail(.rate_limited, "too many token requests, try again later");
    _ = try conn.exec("delete from lastfm_requests where expires_at < now() - interval '1 day'", .{});
    _ = try conn.exec("insert into lastfm_requests (token_hash, api_key, expires_at) values ($1, $2, now() + interval '60 minutes')", .{ &auth.tokenHash(secret), api_key });

    const token = std.fmt.bytesToHex(secret, .lower);
    try call.ok(.{ .token = &token });
}

fn writeSession(call: Call, username: []const u8, key: []const u8) !void {
    try call.ok(.{ .session = .{ .name = username, .key = key, .subscriber = 0 } });
}

fn getSession(call: Call, api_key: []const u8) !void {
    const app = call.context.app;
    const text = try call.param("token") orelse return call.fail(.missing_parameter, "token is required");
    const secret = auth.parseSecret(text) orelse return call.fail(.bad_credentials, "unknown token");
    const hash = auth.tokenHash(secret);

    const conn = try app.pool.acquire();
    defer app.pool.release(conn);
    try conn.begin();
    errdefer db.rollback(conn);
    const Owner = struct { id: i64, username: []const u8, api_key: []const u8 };
    // Deleting first makes the exchange single use.
    const owner = try db.one(Owner, conn, call.req.arena,
        \\delete from lastfm_requests r using users u
        \\where r.token_hash = $1 and u.id = r.user_id and r.expires_at > now()
        \\returning u.id, u.username, r.api_key
    , .{&hash}) orelse {
        try conn.rollback();
        const Request = struct { expired: bool };
        const pending = try db.one(Request, conn, call.req.arena, "select expires_at <= now() from lastfm_requests where token_hash = $1", .{&hash}) orelse
            return call.fail(.bad_credentials, "unknown token");
        if (pending.expired) return call.fail(.token_expired, "this token has expired");
        return call.fail(.not_approved, "this token has not been approved");
    };
    // A callback address can leak its token, but it does not carry the key. A wrong key uses the token up.
    if (!std.mem.eql(u8, owner.api_key, api_key)) {
        try conn.commit();
        return call.fail(.bad_credentials, "this token belongs to another api_key");
    }
    const token = try auth.createToken(app, conn, owner.id, .lastfm, null);
    try conn.commit();
    try writeSession(call, owner.username, &token.text);
}

fn getMobileSession(call: Call) !void {
    const app = call.context.app;
    const username = try call.param("username") orelse return call.fail(.missing_parameter, "username is required");
    const password = try call.param("password") orelse return call.fail(.missing_parameter, "password is required");
    const account = auth.login(app, call.req.arena, username, password, try call.context.clientIp(call.req)) catch |err| switch (err) {
        error.BadCredentials => return call.fail(.bad_credentials, "wrong username or password"),
        error.RateLimited => return call.fail(.rate_limited, "too many failed attempts, try again later"),
        else => return err,
    };
    const conn = try app.pool.acquire();
    defer app.pool.release(conn);
    const token = try auth.createLoginToken(app, conn, account, .lastfm) orelse
        return call.fail(.bad_credentials, "wrong username or password");
    try writeSession(call, account.username, &token.text);
}

/// The user the session key `sk` belongs to; answers the request itself when there is none.
fn sessionUser(call: Call) !?i64 {
    const key = try call.param("sk") orelse {
        try call.fail(.bad_session, "sk is required");
        return null;
    };
    const app = call.context.app;
    const conn = try app.pool.acquire();
    defer app.pool.release(conn);
    const identity = try auth.authenticate(conn, call.req.arena, key) orelse {
        try call.fail(.bad_session, "invalid session key, please re-authenticate");
        return null;
    };
    if (!identity.allows(.scrobble)) {
        try call.fail(.bad_session, "this session key may not scrobble");
        return null;
    }
    return identity.user_id;
}

/// Whole seconds. Some players send fractions (`1797925659.4576037`), which are dropped.
pub fn parseSeconds(text: []const u8) ?i64 {
    const point = std.mem.findScalar(u8, text, '.') orelse text.len;
    for (text[@min(point + 1, text.len)..]) |c| if (!std.ascii.isDigit(c)) return null;
    return std.fmt.parseInt(i64, text[0..point], 10) catch null;
}

/// The track parameters of one play; `suffix` is `""` or `"[i]"`.
fn submission(call: Call, suffix: []const u8, listened_at: i64) !?scrobbles.Submission {
    const arena = call.req.arena;
    const get = struct {
        fn get(c: Call, a: std.mem.Allocator, name: []const u8, s: []const u8) !?[]const u8 {
            return c.param(if (s.len == 0) name else try std.mem.concat(a, u8, &.{ name, s }));
        }
    }.get;
    const seconds: ?i64 = if (try get(call, arena, "duration", suffix)) |text| parseSeconds(text) else null;
    return .{
        .artist = try get(call, arena, "artist", suffix) orelse return null,
        .title = try get(call, arena, "track", suffix) orelse return null,
        .album = try get(call, arena, "album", suffix),
        .album_artist = try get(call, arena, "albumArtist", suffix),
        // `mbid` is a track id, not the recording id we store, so it is ignored.
        .listened_at = listened_at,
        .duration_ms = scrobbles.validDuration(if (seconds) |s| std.math.mul(i64, s, 1000) catch null else null),
        .rule = .client,
    };
}

const Text = struct { corrected: []const u8 = "0", @"#text": []const u8 };

/// One `<scrobble>` or `<nowplaying>` element, echoing what the player sent.
const Entry = struct {
    track: Text,
    artist: Text,
    album: Text,
    albumArtist: Text,
    timestamp: ?[]const u8 = null,
    ignoredMessage: struct { code: []const u8, @"#text": []const u8 = "" },

    fn init(arena: std.mem.Allocator, item: scrobbles.Submission, outcome: scrobbles.Outcome, timed: bool) !Entry {
        const echo = struct {
            fn echo(raw: ?[]const u8) Text {
                return .{ .@"#text" = catalog.cleanText(raw orelse "") orelse "" };
            }
        }.echo;
        return .{
            .track = echo(item.title),
            .artist = echo(item.artist),
            .album = echo(item.album),
            .albumArtist = echo(item.album_artist),
            .timestamp = if (timed) try std.fmt.allocPrint(arena, "{d}", .{item.listened_at}) else null,
            .ignoredMessage = .{ .code = switch (outcome) {
                .accepted, .duplicate, .too_short => "0",
                .bad_artist => "1",
                .bad_track => "2",
                .too_old => "3",
                .too_new => "4",
            } },
        };
    }
};

fn updateNowPlaying(call: Call) !void {
    const user_id = try sessionUser(call) orelse return;
    const item = try submission(call, "", 0) orelse return call.fail(.missing_parameter, "artist and track are required");
    var outcome: scrobbles.Outcome = .accepted;
    scrobbles.setNowPlaying(call.context.app, call.req.arena, user_id, item) catch |err| switch (err) {
        error.BadArtist => outcome = .bad_artist,
        error.BadTrack => outcome = .bad_track,
        else => return err,
    };
    try call.ok(.{ .nowplaying = try Entry.init(call.req.arena, item, outcome, false) });
}

fn removeNowPlaying(call: Call) !void {
    const user_id = try sessionUser(call) orelse return;
    try scrobbles.clearNowPlaying(call.context.app, user_id);
    try call.ok(@as(struct {}, .{}));
}

fn love(call: Call, loved: bool) !void {
    const user_id = try sessionUser(call) orelse return;
    const artist = catalog.cleanText(try call.param("artist") orelse "");
    const title = catalog.cleanText(try call.param("track") orelse "");
    if (artist == null or title == null) return call.fail(.missing_parameter, "artist and track are required");
    const app = call.context.app;
    const conn = try app.pool.acquire();
    defer app.pool.release(conn);
    // The love belongs with the plays, which are stored under the corrected name.
    const item = try corrections.apply(conn, call.req.arena, user_id, try corrections.load(conn, call.req.arena, user_id), .{ .artist = artist.?, .title = title.?, .listened_at = 0 });
    // A track can be loved before anyone played it; one nobody knows cannot be loved already.
    const track_id: ?i64 = if (loved)
        try catalog.resolveItem(conn, .tracks, item.artist, item.title)
    else
        try catalog.findByName(conn, .tracks, item.artist, item.title);
    if (track_id) |id| _ = try loves.set(conn, call.req.arena, user_id, .tracks, id, loved, null);
    try call.ok(@as(struct {}, .{}));
}

/// Whether the body uses `name[i]` parameters, and whether every index is one we take.
fn batchShape(call: Call) !enum { single, indexed, too_many } {
    var indexed = false;
    var fields = (try call.req.formData()).iterator();
    while (fields.next()) |field| {
        const open = std.mem.findScalar(u8, field.key, '[') orelse continue;
        if (!std.mem.endsWith(u8, field.key, "]")) continue;
        const index = std.fmt.parseInt(u32, field.key[open + 1 .. field.key.len - 1], 10) catch continue;
        if (index >= max_batch) return .too_many;
        indexed = true;
    }
    return if (indexed) .indexed else .single;
}

fn scrobble(call: Call) !void {
    const user_id = try sessionUser(call) orelse return;
    const arena = call.req.arena;
    const shape = try batchShape(call);
    if (shape == .too_many) return call.fail(.missing_parameter, "at most 50 scrobbles, numbered 0 to 49");

    var items: std.ArrayList(scrobbles.Submission) = .empty;
    for (0..if (shape == .indexed) max_batch else 1) |index| {
        const suffix = if (shape == .indexed) try std.fmt.allocPrint(arena, "[{d}]", .{index}) else "";
        const timestamp = try call.param(try std.mem.concat(arena, u8, &.{ "timestamp", suffix }));
        if (shape == .indexed and timestamp == null and
            try call.param(try std.mem.concat(arena, u8, &.{ "artist", suffix })) == null and
            try call.param(try std.mem.concat(arena, u8, &.{ "track", suffix })) == null) continue;
        const listened_at = parseSeconds(timestamp orelse "") orelse
            return call.fail(.missing_parameter, "timestamp is required");
        try items.append(arena, try submission(call, suffix, listened_at) orelse
            return call.fail(.missing_parameter, "artist and track are required"));
    }
    if (items.items.len == 0) return call.fail(.missing_parameter, "no scrobbles");

    const outcomes = try scrobbles.submit(call.context.app, arena, user_id, .lastfm, items.items);
    const entries = try arena.alloc(Entry, items.items.len);
    var accepted: usize = 0;
    for (items.items, outcomes, entries) |item, outcome, *entry| {
        if (outcome == .accepted or outcome == .duplicate) accepted += 1;
        entry.* = try .init(arena, item, outcome, true);
    }
    const ignored = items.items.len - accepted;

    const counts = .{ .accepted = accepted, .ignored = ignored };
    if (call.format == .xml) return call.ok(.{ .scrobbles = .{ .scrobble = entries, .@"@attr" = counts } });
    // Implementations read the counts from either place; one scrobble is an object, not an array.
    if (entries.len == 1) {
        try call.ok(.{ .scrobbles = .{ .scrobble = entries[0], .accepted = accepted, .ignored = ignored, .@"@attr" = counts } });
    } else {
        try call.ok(.{ .scrobbles = .{ .scrobble = entries, .accepted = accepted, .ignored = ignored, .@"@attr" = counts } });
    }
}

/// Where an app sends the user's browser: a desktop player with the token to approve, a web app
/// with the address `cb` that gets a token once the user approves.
fn redirectToWebsite(context: *RequestContext, req: *httpz.Request, res: *httpz.Response) !void {
    const web = context.app.config.web_url orelse return api.fail(res, .not_found, "no website is configured");
    const query = try req.query();
    const token = query.get("token");
    const page = try std.mem.concat(res.arena, u8, &.{ web, "/connect/lastfm" });
    const location = if (token) |text| location: {
        // Only hex reaches the header.
        if (auth.parseSecret(text) == null) return api.fail(res, .invalid_request, "invalid token");
        break :location try oauth.withParams(res.arena, page, &.{.{ "token", text }});
    } else location: {
        const callback = query.get("cb") orelse return api.fail(res, .invalid_request, "token or cb is required");
        if (!validCallback(callback)) return api.fail(res, .invalid_request, invalid_callback);
        const api_key = query.get("api_key") orelse "";
        if (!validApiKey(api_key)) return api.fail(res, .invalid_request, "invalid api_key");
        break :location try oauth.withParams(res.arena, page, &.{ .{ "cb", callback }, .{ "api_key", api_key } });
    };
    res.status = 302;
    res.header("Location", location);
}

const invalid_callback = "cb is an http or https address without a user name or fragment";

/// Nobody registers these, so the host the website shows is all a user can judge by. What makes
/// an address look like another host is refused. Plain http stays: self-hosted apps live on home networks.
fn validCallback(uri: []const u8) bool {
    if (uri.len > 500) return false;
    for (uri) |c| if (c <= ' ' or c >= 0x7f or c == '#' or c == '\\') return false;
    const rest = for ([_][]const u8{ "https://", "http://" }) |scheme| {
        if (std.mem.startsWith(u8, uri, scheme)) break uri[scheme.len..];
    } else return false;
    const host = rest[0 .. std.mem.findAny(u8, rest, "/?") orelse rest.len];
    return host.len > 0 and host[0] != ':' and std.mem.findAny(u8, host, "@%") == null;
}

/// The signed-in user approves a web app: answers where to send the browser next.
fn authorizeCallback(context: *RequestContext, req: *httpz.Request, res: *httpz.Response) !void {
    const caller = try context.require(req, res, .session) orelse return;
    const body = api.parseBody(struct { callback: []const u8, api_key: []const u8 }, req) catch return api.fail(res, .invalid_request, "expected callback and api_key");
    if (!validCallback(body.callback)) return api.fail(res, .invalid_request, invalid_callback);
    if (!validApiKey(body.api_key)) return api.fail(res, .invalid_request, "invalid api_key");
    const secret = try auth.newSecret(context.app.io);
    _ = try context.app.pool.exec("delete from lastfm_requests where expires_at < now() - interval '1 day'", .{});
    const conn = try context.app.pool.acquire();
    defer context.app.pool.release(conn);
    try conn.begin();
    errdefer db.rollback(conn);
    if (!try auth.holdToken(conn, caller)) return api.signedOut(res, conn);
    // Approved from the start. The app exchanges it as soon as the browser arrives, so it is short-lived.
    _ = try conn.exec("insert into lastfm_requests (token_hash, api_key, user_id, expires_at) values ($1, $2, $3, now() + interval '2 minutes')", .{ &auth.tokenHash(secret), body.api_key, caller.user_id });
    try conn.commit();
    const token = std.fmt.bytesToHex(secret, .lower);
    try res.json(.{ .redirect_to = try oauth.withParams(req.arena, body.callback, &.{.{ "token", &token }}) }, .{});
}

fn approve(context: *RequestContext, req: *httpz.Request, res: *httpz.Response) !void {
    const caller = try context.require(req, res, .session) orelse return;
    const body = api.parseBody(struct { token: []const u8 }, req) catch return api.fail(res, .invalid_request, "expected token");
    const secret = auth.parseSecret(body.token) orelse return api.fail(res, .not_found, "no such token");
    const conn = try context.app.pool.acquire();
    defer context.app.pool.release(conn);
    try conn.begin();
    errdefer db.rollback(conn);
    if (!try auth.holdToken(conn, caller)) return api.signedOut(res, conn);
    const updated = try conn.exec("update lastfm_requests set user_id = $1 where token_hash = $2 and user_id is null and expires_at > now()", .{ caller.user_id, &auth.tokenHash(secret) });
    try conn.commit();
    if (updated != 1) return api.fail(res, .not_found, "no such token");
    res.status = 204;
}
