//! Registration, sessions, the caller's own account and its player tokens.
const std = @import("std");
const httpz = @import("httpz");
const pg = @import("pg");
const api = @import("common.zig");
const auth = @import("../auth.zig");
const db = @import("../db/db.zig");
const profiles = @import("../profiles.zig");
const taste = @import("../taste.zig");
const RequestContext = @import("../app.zig").RequestContext;

pub fn routes(router: anytype) void {
    router.post("/v1/auth/register", register, .{});
    router.post("/v1/auth/login", login, .{});
    router.post("/v1/auth/logout", logout, .{});
    router.post("/v1/auth/reset", resetPassword, .{});
    router.get("/v1/me", me, .{});
    router.patch("/v1/me", updateMe, .{});
    router.delete("/v1/me", deleteMe, .{});
    router.post("/v1/me/password", changePassword, .{});
    router.get("/v1/me/tokens", listTokens, .{});
    router.post("/v1/me/tokens", createToken, .{});
    router.delete("/v1/me/tokens/:id", deleteToken, .{});
}

const Credentials = struct { username: []const u8, password: []const u8 };

const Visibility = enum { everyone, me };
const Widget = struct { color: []const u8, visualizer: []const u8, background: []const u8, cover: bool, client: bool, visibility: Visibility };
const User = struct { username: []const u8, display_name: ?[]const u8, avatar: ?[]const u8, banner: ?[]const u8, accent: ?[]const u8, banner_color: ?[]const u8, country: ?[]const u8, widget: Widget, is_private: bool, is_admin: bool, role: ?[]const u8, created_at: i64 };

fn userJson(account: anytype) User {
    return .{
        .username = account.username,
        .display_name = account.display_name,
        .avatar = account.avatar,
        .banner = account.banner,
        .accent = account.accent,
        .banner_color = account.banner_color,
        .country = account.country,
        .widget = .{
            .color = account.widget_color,
            .visualizer = account.widget_visualizer,
            .background = account.widget_background,
            .cover = account.widget_cover,
            .client = account.widget_client,
            .visibility = if (account.widget_hidden) .me else .everyone,
        },
        .is_private = account.is_private,
        .is_admin = account.role != null,
        .role = account.role,
        .created_at = account.created_at,
    };
}

const username_rule = "usernames are 2 to 32 letters, digits, _ or -";

fn register(context: *RequestContext, req: *httpz.Request, res: *httpz.Response) !void {
    const app = context.app;
    const values = app.values();
    if (!values.sign_ups) return api.fail(res, .forbidden, "sign-ups are closed");
    const body = api.parseBody(Credentials, req) catch return api.fail(res, .invalid_request, "expected username and password");
    if (!auth.validUsername(body.username)) return api.fail(res, .invalid_request, username_rule);
    if (!auth.validPassword(body.password)) return api.fail(res, .invalid_request, "passwords are 8 to 128 bytes");

    const bucket = try std.fmt.allocPrint(req.arena, "register:{s}", .{try context.clientIp(req)});
    {
        const conn = try app.pool.acquire();
        defer app.pool.release(conn);
        if (try auth.hit(conn, bucket, 60 * 60) > values.registrations_per_hour) return api.fail(res, .rate_limited, "too many registrations, try again later");
    }

    const hash = try auth.hashPassword(app, req.arena, body.password);
    const key = try auth.usernameKey(req.arena, body.username);

    const conn = try app.pool.acquire();
    defer app.pool.release(conn);
    try conn.begin();
    errdefer db.rollback(conn);
    const account = try db.one(auth.Account, conn, req.arena, "insert into users (username, username_key, password_hash) values ($1, $2, $3) on conflict (username_key) do nothing returning " ++ auth.account_columns, .{ body.username, key, hash }) orelse {
        try conn.rollback();
        return api.fail(res, .username_taken, "that username is taken");
    };
    const token = try auth.createToken(app, conn, account.id, .session, null);
    try conn.commit();

    res.status = 201;
    try res.json(.{ .token = &token.text, .user = userJson(account) }, .{});
}

/// Verifies the password, answering the request itself on failure.
fn checkPassword(context: *RequestContext, req: *httpz.Request, res: *httpz.Response, username: []const u8, password: []const u8, failure: api.Code) !?auth.Login {
    return auth.login(context.app, req.arena, username, password, try context.clientIp(req)) catch |err| switch (err) {
        error.BadCredentials => {
            try api.fail(res, failure, "wrong username or password");
            return null;
        },
        error.RateLimited => {
            try api.fail(res, .rate_limited, "too many failed attempts, try again later");
            return null;
        },
        else => return err,
    };
}

fn login(context: *RequestContext, req: *httpz.Request, res: *httpz.Response) !void {
    const body = api.parseBody(Credentials, req) catch return api.fail(res, .invalid_request, "expected username and password");
    const account = try checkPassword(context, req, res, body.username, body.password, .unauthorized) orelse return;
    // Only to whoever knows the password.
    if (account.suspended) |reason| return api.failWith(res, .forbidden, "this account is suspended{s}{s}", .{ if (reason.len > 0) ": " else "", reason });
    const conn = try context.app.pool.acquire();
    defer context.app.pool.release(conn);
    const token = try auth.createLoginToken(context.app, conn, account, .session) orelse
        return api.fail(res, .unauthorized, "wrong username or password");
    try res.json(.{ .token = &token.text, .user = userJson(account) }, .{});
}

fn logout(context: *RequestContext, req: *httpz.Request, res: *httpz.Response) !void {
    const caller = try context.require(req, res, .session) orelse return;
    _ = try context.app.pool.exec("delete from tokens where id = $1", .{caller.token_id});
    res.status = 204;
}

fn respondWithAccount(context: *RequestContext, req: *httpz.Request, res: *httpz.Response, user_id: i64) !void {
    const conn = try context.app.pool.acquire();
    defer context.app.pool.release(conn);
    const account = try db.one(auth.Account, conn, req.arena, "select " ++ auth.account_columns ++ " from users where id = $1", .{user_id}) orelse
        return api.fail(res, .unauthorized, "account no longer exists");
    try res.json(userJson(account), .{});
}

fn me(context: *RequestContext, req: *httpz.Request, res: *httpz.Response) !void {
    const caller = try context.require(req, res, .identity) orelse return;
    try respondWithAccount(context, req, res, caller.user_id);
}

fn updateMe(context: *RequestContext, req: *httpz.Request, res: *httpz.Response) !void {
    const caller = try context.require(req, res, .session) orelse return;
    const WidgetChanges = struct { color: ?[]const u8 = null, visualizer: ?profiles.Visualizer = null, background: ?profiles.Background = null, cover: ?bool = null, client: ?bool = null, visibility: ?Visibility = null };
    const Changes = struct { is_private: ?bool = null, username: ?[]const u8 = null, display_name: ?[]const u8 = null, about: ?[]const u8 = null, accent: ?[]const u8 = null, banner_color: ?[]const u8 = null, country: ?[]const u8 = null, widget: ?WidgetChanges = null };
    const expected = "expected is_private, username, display_name, about, accent, banner_color, country or widget";
    const body = api.parseBody(Changes, req) catch return api.fail(res, .invalid_request, expected);
    if (body.is_private == null and body.username == null and body.display_name == null and body.about == null and body.accent == null and body.banner_color == null and body.country == null and body.widget == null) return api.fail(res, .invalid_request, expected);
    const checked = try checkProfile(context, req, res, .{ .username = body.username, .display_name = body.display_name, .about = body.about, .accent = body.accent, .country = body.country }) orelse return;
    const banner_color: ?[]const u8 = if (body.banner_color) |text| try profiles.cleanColor(req.arena, text) orelse return api.fail(res, .invalid_request, color_rule) else null;
    const widget_color: ?[]const u8 = if (body.widget) |widget| if (widget.color) |text| color: {
        if (std.mem.eql(u8, text, "cover") or std.mem.eql(u8, text, "accent")) break :color text;
        break :color try profiles.cleanColor(req.arena, text) orelse return api.fail(res, .invalid_request, color_rule);
    } else null else null;
    if (!try writeProfile(context, req, res, caller.user_id, checked, context.app.values().renames_per_day)) return;
    if (banner_color) |color| _ = try context.app.pool.exec("update profile_images set color = $2 where user_id = $1 and kind = 'banner'", .{ caller.user_id, color });
    if (body.widget) |widget| _ = try context.app.pool.exec(
        \\update users set widget_color = nullif(coalesce($2, widget_color, 'cover'), 'cover'), widget_visualizer = coalesce($3, widget_visualizer),
        \\  widget_background = coalesce($4, widget_background), widget_cover = coalesce($5, widget_cover), widget_client = coalesce($6, widget_client),
        \\  widget_hidden = coalesce($7, widget_hidden) where id = $1
    , .{
        caller.user_id,
        widget_color,
        @as(?[]const u8, if (widget.visualizer) |choice| @tagName(choice) else null),
        @as(?[]const u8, if (widget.background) |choice| @tagName(choice) else null),
        widget.cover,
        widget.client,
        @as(?bool, if (widget.visibility) |choice| choice == .me else null),
    });
    if (body.is_private) |is_private| try setPrivacy(context, caller.user_id, is_private);
    try respondWithAccount(context, req, res, caller.user_id);
}

const color_rule = "a color is like #58bfff, but not pure black or white";

/// What a profile says about its user. Empty for none, and the accent `default`.
pub const ProfileChanges = struct { username: ?[]const u8 = null, display_name: ?[]const u8 = null, about: ?[]const u8 = null, accent: ?[]const u8 = null, country: ?[]const u8 = null };

/// The changes as they are stored. Answers the request itself and returns null when one is not allowed.
pub fn checkProfile(context: *RequestContext, req: *httpz.Request, res: *httpz.Response, changes: ProfileChanges) !?ProfileChanges {
    var checked = changes;
    if (changes.username) |name| if (!auth.validUsername(name)) return refused(res, username_rule);
    if (changes.display_name) |name| checked.display_name = if (name.len == 0) "" else profiles.cleanName(name) orelse
        return refused(res, "display names are up to 50 characters, without hidden ones");
    const longest = context.app.values().about_length;
    if (changes.about) |text| checked.about = try profiles.cleanBlock(req.arena, text, longest) orelse
        return refused(res, try std.fmt.allocPrint(res.arena, "about is at most {d} characters", .{longest}));
    if (changes.accent) |text| checked.accent = accent: {
        if (std.mem.eql(u8, text, "default")) break :accent "";
        if (std.mem.eql(u8, text, "banner")) break :accent text;
        break :accent try profiles.cleanColor(req.arena, text) orelse return refused(res, color_rule);
    };
    if (changes.country) |code| if (code.len > 0 and !profiles.isCountry(code)) return refused(res, "a country is a code of two capital letters, such as SE");
    return checked;
}

fn refused(res: *httpz.Response, message: []const u8) !?ProfileChanges {
    try api.fail(res, .invalid_request, message);
    return null;
}

/// Stores what `checkProfile` gave. Answers the request itself and returns false when the username
/// cannot be had. Without `renames` a day there is no limit.
pub fn writeProfile(context: *RequestContext, req: *httpz.Request, res: *httpz.Response, user_id: i64, changes: ProfileChanges, renames: ?u32) !bool {
    if (changes.username) |name| switch (try rename(context, req.arena, user_id, name, renames)) {
        .done => {},
        .taken => {
            try api.fail(res, .username_taken, "that username is taken");
            return false;
        },
        .too_many => {
            try api.failWith(res, .rate_limited, "a username can change {d} times a day, try again later", .{renames.?});
            return false;
        },
    };
    _ = try context.app.pool.exec(
        \\update users set display_name = case when $2::text is null then display_name else nullif($2::text, '') end,
        \\  about = case when $3::text is null then about else nullif($3::text, '') end,
        \\  accent = case when $4::text is null then accent else nullif($4::text, '') end,
        \\  country = case when $5::text is null then country else nullif($5::text, '') end where id = $1
    , .{ user_id, changes.display_name, changes.about, changes.accent, changes.country });
    return true;
}

/// Everything else refers to a user by id. The old name is free for anyone at once.
fn rename(context: *RequestContext, arena: std.mem.Allocator, user_id: i64, name: []const u8, limit: ?u32) !enum { done, taken, too_many } {
    const conn = try context.app.pool.acquire();
    defer context.app.pool.release(conn);
    try conn.begin();
    errdefer db.rollback(conn);
    // The name it already has does not count.
    const renamed = conn.exec("update users set username = $2, username_key = $3 where id = $1 and username <> $2", .{ user_id, name, try auth.usernameKey(arena, name) }) catch |err| {
        const taken = err == error.PG and if (conn.err) |cause| cause.isUnique() else false;
        if (!taken) return err;
        conn.err = null;
        try conn.rollback();
        return .taken;
    };
    if (limit) |most| if (renamed == 1 and try auth.hit(conn, try std.fmt.allocPrint(arena, "rename:{d}", .{user_id}), 24 * 60 * 60) > most) {
        try conn.rollback();
        return .too_many;
    };
    try conn.commit();
    return .done;
}

fn setPrivacy(context: *RequestContext, user_id: i64, is_private: bool) !void {
    const conn = try context.app.pool.acquire();
    defer context.app.pool.release(conn);
    try conn.begin();
    errdefer db.rollback(conn);
    try holdForPrivacy(conn, user_id);
    // Suspended while this waited: hidden either way until that is lifted, and then as asked for here.
    if (try conn.exec("update users set private_before = $2 where id = $1 and suspended_at is not null", .{ user_id, is_private }) == 0) try writePrivacy(conn, user_id, is_private);
    try conn.commit();
}

/// Takes everyone whom a change of `user_id`'s privacy reaches, the user too. First in its transaction.
pub fn holdForPrivacy(conn: *pg.Conn, user_id: i64) !void {
    // Waits for running refreshes and other privacy changes, before this takes any row lock.
    _ = try conn.exec("select pg_advisory_xact_lock(" ++ taste.privacy_lock ++ ")", .{});
    // Everyone this changes, in one order with whoever else changes several users.
    _ = try conn.exec(taste.holding("select $1::bigint union select user_id from user_neighbours where neighbour_id = $1") ++ "select id from held", .{user_id});
}

/// Turning private also withdraws the user from what others were computed to see.
pub fn writePrivacy(conn: *pg.Conn, user_id: i64, is_private: bool) !void {
    _ = try conn.exec("update users set is_private = $2 where id = $1", .{ user_id, is_private });
    if (is_private) {
        _ = try conn.exec(
            \\with affected as (delete from user_neighbours where neighbour_id = $1 returning user_id),
            \\stale as (delete from recommendations r using affected a where r.user_id = a.user_id)
            \\update users set taste_dirty = true, taste_refreshed_at = null where id in (select user_id from affected)
        , .{user_id});
    }
}

/// Ends all access to the account but that of the token `keep`; no token has the id 0.
pub fn endAccess(conn: *pg.Conn, user_id: i64, keep: i64) !void {
    // Someone may have approved something that is not a token yet, or hold a link to a new password.
    inline for (.{ "oauth_codes", "oauth_devices", "lastfm_requests", "password_resets" }) |table| _ = try conn.exec("delete from " ++ table ++ " where user_id = $1", .{user_id});
    // Players too, which read a private profile.
    _ = try conn.exec("delete from tokens where user_id = $1 and id <> $2", .{ user_id, keep });
}

/// Sets the password with a link that an admin made.
fn resetPassword(context: *RequestContext, req: *httpz.Request, res: *httpz.Response) !void {
    const app = context.app;
    const body = api.parseBody(struct { token: []const u8, new_password: []const u8 }, req) catch return api.fail(res, .invalid_request, "expected token and new_password");
    if (!auth.validPassword(body.new_password)) return api.fail(res, .invalid_request, "passwords are 8 to 128 bytes");
    const gone = "this link was used already or is too old";
    const secret = auth.parseSecret(body.token) orelse return api.fail(res, .not_found, gone);
    const token = auth.tokenHash(secret);
    {
        // Before hashing, which is what costs.
        const conn = try app.pool.acquire();
        defer app.pool.release(conn);
        if (try auth.hit(conn, try std.fmt.allocPrint(req.arena, "reset:{s}", .{try context.clientIp(req)}), 15 * 60) > 20) return api.fail(res, .rate_limited, "too many attempts, try again later");
        if (try conn.exec("select 1 from password_resets where token_hash = $1 and expires_at > now()", .{&token}) != 1) return api.fail(res, .not_found, gone);
    }
    const hash = try auth.hashPassword(app, req.arena, body.new_password);

    const conn = try app.pool.acquire();
    defer app.pool.release(conn);
    try conn.begin();
    errdefer db.rollback(conn);
    const Owner = struct { user_id: i64 };
    // The user before the link, as when an admin replaces it. Of two at once, one finds it gone.
    const owner = try db.one(Owner, conn, req.arena, "update users u set password_hash = $2 from password_resets r where r.token_hash = $1 and r.expires_at > now() and u.id = r.user_id returning u.id", .{ &token, hash });
    if (owner == null or try conn.exec("delete from password_resets where token_hash = $1", .{&token}) != 1) {
        try conn.rollback();
        return api.fail(res, .not_found, gone);
    }
    try endAccess(conn, owner.?.user_id, 0);
    try conn.commit();
    res.status = 204;
}

fn changePassword(context: *RequestContext, req: *httpz.Request, res: *httpz.Response) !void {
    const caller = try context.require(req, res, .session) orelse return;
    const body = api.parseBody(struct { current_password: []const u8, new_password: []const u8 }, req) catch
        return api.fail(res, .invalid_request, "expected current_password and new_password");
    if (!auth.validPassword(body.new_password)) return api.fail(res, .invalid_request, "passwords are 8 to 128 bytes");
    const account = try checkPassword(context, req, res, caller.username, body.current_password, .forbidden) orelse return;
    const hash = try auth.hashPassword(context.app, req.arena, body.new_password);

    const conn = try context.app.pool.acquire();
    defer context.app.pool.release(conn);
    try conn.begin();
    errdefer db.rollback(conn);
    // Another change since the check wins, or whoever has the old password could undo it.
    if (try conn.exec("update users set password_hash = $2 where id = $1 and password_hash = $3", .{ caller.user_id, hash, account.password_hash }) != 1) {
        try conn.rollback();
        return api.fail(res, .forbidden, "wrong username or password");
    }
    try endAccess(conn, caller.user_id, caller.token_id);
    try conn.commit();
    res.status = 204;
}

fn deleteMe(context: *RequestContext, req: *httpz.Request, res: *httpz.Response) !void {
    const caller = try context.require(req, res, .session) orelse return;
    const body = api.parseBody(struct { password: []const u8 }, req) catch return api.fail(res, .invalid_request, "expected password");
    _ = try checkPassword(context, req, res, caller.username, body.password, .forbidden) orelse return;
    const conn = try context.app.pool.acquire();
    defer context.app.pool.release(conn);
    try conn.begin();
    errdefer db.rollback(conn);
    // Every admin is locked, as when roles change.
    const Owner = struct { id: i64, active: bool };
    const admins = try db.all(Owner, conn, req.arena, "select id, role = 'owner' and suspended_at is null from users where role is not null order by id for no key update", .{});
    var others: usize = 0;
    var owns = false;
    for (admins) |admin| if (admin.active) {
        if (admin.id == caller.user_id) owns = true else others += 1;
    };
    if (owns and others == 0) {
        try conn.rollback();
        return api.fail(res, .conflict, "you are the only owner of this site, make someone else one first");
    }
    _ = try conn.exec("delete from users where id = $1", .{caller.user_id});
    try conn.commit();
    res.status = 204;
}

const TokenRow = struct { id: i64, kind: []const u8, name: ?[]const u8, created_at: i64 };

fn listTokens(context: *RequestContext, req: *httpz.Request, res: *httpz.Response) !void {
    const caller = try context.require(req, res, .session) orelse return;
    const conn = try context.app.pool.acquire();
    defer context.app.pool.release(conn);
    const tokens = try db.all(TokenRow, conn, req.arena, "select id, kind, name, extract(epoch from created_at)::bigint from tokens where user_id = $1 and kind in ('api', 'lastfm') order by id", .{caller.user_id});
    try res.json(.{ .tokens = tokens }, .{});
}

fn createToken(context: *RequestContext, req: *httpz.Request, res: *httpz.Response) !void {
    const caller = try context.require(req, res, .session) orelse return;
    const body = api.parseBody(struct { name: []const u8 }, req) catch return api.fail(res, .invalid_request, "expected name");
    if (body.name.len == 0 or body.name.len > 100 or std.mem.findScalar(u8, body.name, 0) != null)
        return api.fail(res, .invalid_request, "names are 1 to 100 bytes");
    const conn = try context.app.pool.acquire();
    defer context.app.pool.release(conn);
    try conn.begin();
    errdefer db.rollback(conn);
    if (!try auth.holdToken(conn, caller)) return api.signedOut(res, conn);
    const token = try auth.createToken(context.app, conn, caller.user_id, .api, body.name);
    try conn.commit();
    res.status = 201;
    try res.json(.{ .id = token.id, .kind = "api", .name = body.name, .created_at = token.created_at, .token = &token.text }, .{});
}

fn deleteToken(context: *RequestContext, req: *httpz.Request, res: *httpz.Response) !void {
    const caller = try context.require(req, res, .session) orelse return;
    const id = std.fmt.parseInt(i64, req.param("id").?, 10) catch return api.fail(res, .not_found, "no such token");
    const deleted = try context.app.pool.exec("delete from tokens where id = $1 and user_id = $2 and kind in ('api', 'lastfm')", .{ id, caller.user_id });
    if (deleted != 1) return api.fail(res, .not_found, "no such token");
    res.status = 204;
}
