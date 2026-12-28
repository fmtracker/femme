const std = @import("std");
const femme = @import("femme");
const harness = @import("harness.zig");

const TestApp = harness.TestApp;
const allocator = std.testing.allocator;
const expect = std.testing.expect;
const expectEqual = std.testing.expectEqual;
const expectString = std.testing.expectEqualStrings;

const png = "\x89PNG\r\n\x1a\n-pixels";
const jpeg = "\xff\xd8\xff-pixels";

const Person = struct { username: []const u8, display_name: ?[]const u8, avatar: ?[]const u8 };
const Profile = struct { username: []const u8, display_name: ?[]const u8, avatar: ?[]const u8, banner: ?[]const u8 };
const Shout = struct { id: i64, author: Person, body: []const u8, created_at: i64 };
const Shouts = struct { items: []const Shout, next: ?i64 };

fn profile(t: *TestApp, name: []const u8, token: ?[]const u8) !Profile {
    return t.parse(Profile, try t.json(.GET, try std.fmt.allocPrint(t.arena.allocator(), "/v1/users/{s}", .{name}), token, null));
}

fn put(t: *TestApp, path: []const u8, token: []const u8, image: []const u8) !u16 {
    const bearer = try std.fmt.allocPrint(t.arena.allocator(), "Bearer {s}", .{token});
    return (try t.request(.PUT, path, &.{.{ .name = "authorization", .value = bearer }}, image)).status;
}

fn change(t: *TestApp, token: []const u8, changes: anytype) !harness.Response {
    return t.json(.PATCH, "/v1/me", token, changes);
}

fn shout(t: *TestApp, on: []const u8, token: ?[]const u8, body: []const u8) !harness.Response {
    return t.json(.POST, try std.fmt.allocPrint(t.arena.allocator(), "/v1/users/{s}/shouts", .{on}), token, .{ .body = body });
}

fn shouts(t: *TestApp, on: []const u8, token: ?[]const u8, query: []const u8) !Shouts {
    return t.parse(Shouts, try t.json(.GET, try std.fmt.allocPrint(t.arena.allocator(), "/v1/users/{s}/shouts{s}", .{ on, query }), token, null));
}

test "a display name is set, shown and taken away, and other settings stay" {
    const t = try TestApp.start(allocator, .{});
    defer t.deinit();
    const user = try t.user("ada");
    try expectEqual(null, (try profile(t, "ada", null)).display_name);

    try expectEqual(200, (try change(t, user.token, .{ .display_name = "  Ada Lovelace " })).status);
    try expectString("Ada Lovelace", (try profile(t, "ada", null)).display_name.?);
    const Found = struct { users: []const Person };
    try expectString("Ada Lovelace", (try t.parse(Found, try t.json(.GET, "/v1/users?q=ad", null, null))).users[0].display_name.?);
    try expectEqual(0, try t.count("select count(*) from users where is_private or username <> 'ada'"));

    for ([_][]const u8{ "   ", "a\u{202e}b", "two\nlines" }) |bad| try expectEqual(400, (try change(t, user.token, .{ .display_name = bad })).status);
    try expectEqual(400, (try change(t, user.token, .{ .unknown = true })).status);
    try expectEqual(200, (try change(t, user.token, .{ .display_name = "" })).status);
    try expectEqual(null, (try profile(t, "ada", null)).display_name);
}

test "about is kept as typed, for the profile only" {
    const t = try TestApp.start(allocator, .{});
    defer t.deinit();
    const user = try t.user("ada");
    const About = struct { about: ?[]const u8 };
    const typed = "# Hi\r\n\n<script>alert(1)</script>\t**bold**";
    try expectEqual(200, (try change(t, user.token, .{ .about = typed })).status);
    try expectString("# Hi\n\n<script>alert(1)</script>\t**bold**", (try t.parse(About, try t.json(.GET, "/v1/users/ada", null, null))).about.?);
    try expect(std.mem.find(u8, (try t.json(.GET, "/v1/me/export", user.token, null)).body, "**bold**") != null);

    const long = try t.arena.allocator().alloc(u8, t.app.values().about_length + 1);
    @memset(long, 'x');
    for ([_][]const u8{ long, "nul\x00" }) |bad| try expectEqual(400, (try change(t, user.token, .{ .about = bad })).status);
    try expectEqual(200, (try change(t, user.token, .{ .about = long[1..] })).status);
    try expectEqual(200, (try change(t, user.token, .{ .about = " \n" })).status);
    try expectEqual(null, (try t.parse(About, try t.json(.GET, "/v1/users/ada", null, null))).about);
}

test "the accent is the site's own, the banner's or a chosen colour" {
    const t = try TestApp.start(allocator, .{});
    defer t.deinit();
    const user = try t.user("ada");
    const Me = struct { accent: ?[]const u8, banner_color: ?[]const u8 };
    const Look = struct { accent_color: ?[]const u8 };
    const shown = struct {
        fn get(app: *TestApp) !?[]const u8 {
            return (try app.parse(Look, try app.json(.GET, "/v1/users/ada", null, null))).accent_color;
        }
    }.get;
    try expectEqual(null, try shown(t));
    try expectString("#ffb454", (try t.parse(Me, try change(t, user.token, .{ .accent = "#FFB454" }))).accent.?);
    try expectString("#ffb454", (try shown(t)).?);
    for ([_][]const u8{ "#000000", "#ffffff", "#FFFFFF", "", "red", "#fff", "#12345g", "ffb4540", "#ffb454;" }) |bad| {
        try expectEqual(400, (try change(t, user.token, .{ .accent = bad })).status);
        try expectEqual(400, (try change(t, user.token, .{ .banner_color = bad })).status);
    }
    try expectEqual(400, (try change(t, user.token, .{ .banner_color = "banner" })).status);
    try expectString("#ffb454", (try shown(t)).?);

    // Without a banner, or while its colour is not known, the site's own shows.
    try expectString("banner", (try t.parse(Me, try change(t, user.token, .{ .accent = "banner", .banner_color = "#112233" }))).accent.?);
    try expectEqual(null, try shown(t));
    try expectEqual(204, try put(t, "/v1/me/banner", user.token, png));
    try expectEqual(null, try shown(t));
    try expectString("#112233", (try t.parse(Me, try change(t, user.token, .{ .banner_color = "#112233" }))).banner_color.?);
    try expectString("#112233", (try shown(t)).?);
    // The same banner keeps its colour, and another has none yet.
    try expectEqual(204, try put(t, "/v1/me/banner", user.token, png));
    try expectString("#112233", (try shown(t)).?);
    try expectEqual(204, try put(t, "/v1/me/banner", user.token, jpeg));
    try expectEqual(null, try shown(t));
    try expectEqual(200, (try change(t, user.token, .{ .banner_color = "#445566" })).status);
    try expectEqual(204, (try t.json(.DELETE, "/v1/me/banner", user.token, null)).status);
    try expectEqual(null, try shown(t));

    try expectEqual(200, (try change(t, user.token, .{ .accent = "#010101" })).status);
    try expect(std.mem.find(u8, (try t.json(.GET, "/v1/me/export", user.token, null)).body, "#010101") != null);
    try expectEqual(null, (try t.parse(Me, try change(t, user.token, .{ .accent = "default" }))).accent);
    try expectEqual(null, try shown(t));
}

test "a country is one of the known codes, or none" {
    const t = try TestApp.start(allocator, .{});
    defer t.deinit();
    const user = try t.user("ada");
    const Country = struct { country: ?[]const u8 };
    try expectEqual(null, (try t.parse(Country, try t.json(.GET, "/v1/users/ada", null, null))).country);
    try expectString("SE", (try t.parse(Country, try change(t, user.token, .{ .country = "SE" }))).country.?);
    for ([_][]const u8{ "se", "ZZ", "S", "SWE", "SE ", "E A" }) |bad| try expectEqual(400, (try change(t, user.token, .{ .country = bad })).status);
    try expectString("SE", (try t.parse(Country, try t.json(.GET, "/v1/users/ada", null, null))).country.?);
    try expect(std.mem.find(u8, (try t.json(.GET, "/v1/me/export", user.token, null)).body, "\"SE\"") != null);
    try expectEqual(null, (try t.parse(Country, try change(t, user.token, .{ .country = "" }))).country);
}

test "each part of the widget changes alone, and the profile does not tell that it is hidden" {
    const t = try TestApp.start(allocator, .{});
    defer t.deinit();
    const user = try t.user("ada");
    const Widget = struct { color: []const u8, visualizer: []const u8, background: []const u8, cover: bool, client: bool, visibility: ?[]const u8 = null };
    const Has = struct { widget: Widget };
    try std.testing.expectEqualDeep(
        Widget{ .color = "cover", .visualizer = "bars", .background = "moving", .cover = true, .client = true },
        (try t.parse(Has, try t.json(.GET, "/v1/users/ada", null, null))).widget,
    );
    try expectEqual(200, (try change(t, user.token, .{ .widget = .{ .color = "#FFB454", .background = "none", .client = false } })).status);
    try std.testing.expectEqualDeep(
        Widget{ .color = "#ffb454", .visualizer = "mirror", .background = "none", .cover = true, .client = false, .visibility = "me" },
        (try t.parse(Has, try change(t, user.token, .{ .widget = .{ .visualizer = "mirror", .visibility = "me" } }))).widget,
    );
    try expectEqual(null, (try t.parse(Has, try t.json(.GET, "/v1/users/ada", null, null))).widget.visibility);

    try expectEqual(400, (try change(t, user.token, .{ .widget = .{ .color = "#000000" } })).status);
    try expectEqual(400, (try change(t, user.token, .{ .widget = .{ .visualizer = "loud" } })).status);
    for (std.enums.values(femme.profiles.Visualizer)) |visualizer|
        try expectString(@tagName(visualizer), (try t.parse(Has, try change(t, user.token, .{ .widget = .{ .visualizer = visualizer } }))).widget.visualizer);
    for ([_][]const u8{ "accent", "cover" }) |color|
        try expectString(color, (try t.parse(Has, try change(t, user.token, .{ .widget = .{ .color = color } }))).widget.color);
}

test "a username changes to a free one, and the session, tokens and plays stay" {
    const t = try TestApp.start(allocator, .{});
    defer t.deinit();
    const user = try t.user("ada");
    _ = try t.user("grace");
    const player = try t.newToken(user.id, .api);
    try expectEqual(200, (try t.json(.POST, "/v1/scrobbles", player, .{ .scrobbles = .{.{ .artist = "A", .title = "T", .listened_at = 1_700_000_000 }} })).status);

    const taken = try change(t, user.token, .{ .username = "GRACE", .display_name = "Not this" });
    try expectEqual(409, taken.status);
    try expect(std.mem.find(u8, taken.body, "username_taken") != null);
    try expectEqual(null, (try profile(t, "ada", null)).display_name);
    try expectEqual(400, (try change(t, user.token, .{ .username = "no spaces" })).status);
    try expectEqual(403, (try change(t, player, .{ .username = "robot" })).status);

    try expectEqual(200, (try change(t, user.token, .{ .username = "Countess" })).status);
    try expectString("Countess", (try profile(t, "countess", null)).username);
    try expectEqual(404, (try t.json(.GET, "/v1/users/ada", null, null)).status);
    const Me = struct { username: []const u8 };
    for ([_][]const u8{ user.token, player }) |token| try expectString("Countess", (try t.parse(Me, try t.json(.GET, "/v1/me", token, null))).username);
    const Plays = struct { plays: i64 };
    try expectEqual(1, (try t.parse(Plays, try t.json(.GET, "/v1/users/Countess", null, null))).plays);

    // Only the letter case, the same name again, and then too often.
    try expectEqual(200, (try change(t, user.token, .{ .username = "countess" })).status);
    try expectEqual(200, (try change(t, user.token, .{ .username = "countess" })).status);
    for ([_][]const u8{ "c1", "c2", "c3" }) |name| try expectEqual(200, (try change(t, user.token, .{ .username = name })).status);
    try expectEqual(429, (try change(t, user.token, .{ .username = "c4" })).status);
    try expectString("c3", (try profile(t, "c3", null)).username);
}

test "an avatar and a banner show, change and go" {
    const t = try TestApp.start(allocator, .{});
    defer t.deinit();
    const user = try t.user("ada");
    try expectEqual(204, try put(t, "/v1/me/avatar", user.token, png));
    try expectEqual(204, try put(t, "/v1/me/banner", user.token, jpeg));
    const first = try profile(t, "ada", null);
    const image = try t.request(.GET, first.avatar.?, &.{}, null);
    try expectString(png, image.body);
    try expectString("image/png", image.header("content-type").?);
    try expectString("nosniff", image.header("x-content-type-options").?);
    try expectString(jpeg, (try t.request(.GET, first.banner.?, &.{}, null)).body);

    // The same image keeps its address, so browsers keep their copy.
    try expectEqual(204, try put(t, "/v1/me/avatar", user.token, png));
    try expectString(first.avatar.?, (try profile(t, "ada", null)).avatar.?);
    try expectEqual(204, try put(t, "/v1/me/avatar", user.token, jpeg));
    try expect(!std.mem.eql(u8, first.avatar.?, (try profile(t, "ada", null)).avatar.?));
    try expectEqual(404, (try t.request(.GET, first.avatar.?, &.{}, null)).status);

    const large = try t.arena.allocator().alloc(u8, t.app.values().picture_bytes + 1);
    @memset(large, 0);
    @memcpy(large[0..jpeg.len], jpeg);
    for ([_][]const u8{ "<svg onload=alert(1)>", "", large }) |bad| try expectEqual(400, try put(t, "/v1/me/avatar", user.token, bad));
    try expectEqual(403, try put(t, "/v1/me/avatar", try t.newToken(user.id, .api), png));

    try expectEqual(204, (try t.json(.DELETE, "/v1/me/avatar", user.token, null)).status);
    const left = try profile(t, "ada", null);
    try expectEqual(null, left.avatar);
    try expect(left.banner != null);
    _ = try t.pool.exec("delete from users", .{});
    try expectEqual(0, try t.count("select count(*) from profile_images"));
}

test "shouts are listed newest first, in pages, with who wrote them" {
    const t = try TestApp.start(allocator, .{});
    defer t.deinit();
    const ada = try t.user("ada");
    const grace = try t.user("grace");
    try expectEqual(200, (try change(t, grace.token, .{ .display_name = "Grace" })).status);
    try expectEqual(204, try put(t, "/v1/me/avatar", grace.token, png));

    const sent = try shout(t, "ADA", grace.token, "  +rep\r\n<b>great</b> taste \n");
    try expectEqual(201, sent.status);
    try expectString("+rep\n<b>great</b> taste", (try t.parse(Shout, sent)).body);
    try expectEqual(201, (try shout(t, "ada", ada.token, "thanks")).status);

    const page = try shouts(t, "ada", null, "?limit=1");
    try expectEqual(1, page.items.len);
    try expectString("thanks", page.items[0].body);
    const older = try shouts(t, "ada", null, try std.fmt.allocPrint(t.arena.allocator(), "?limit=1&before={d}", .{page.next.?}));
    try expectString("Grace", older.items[0].author.display_name.?);
    try expect(older.items[0].author.avatar != null);
    try expectEqual(null, older.next);
    try expectEqual(0, (try shouts(t, "grace", null, "")).items.len);

    const long = try t.arena.allocator().alloc(u8, 1001);
    @memset(long, 'x');
    for ([_][]const u8{ "", " \n ", "nul\x00", long }) |bad| try expectEqual(400, (try shout(t, "ada", grace.token, bad)).status);
    try expectEqual(201, (try shout(t, "ada", grace.token, long[0..1000])).status);
    try expectEqual(401, (try shout(t, "ada", null, "hi")).status);
    try expectEqual(403, (try shout(t, "ada", try t.newToken(grace.id, .api), "hi")).status);
    try expectEqual(404, (try shout(t, "nobody", grace.token, "hi")).status);
    _ = try t.pool.exec("update rate_limits set count = 30 where bucket = 'shout:' || $1::bigint", .{grace.id});
    try expectEqual(429, (try shout(t, "ada", grace.token, "hi")).status);
}

test "a shout is deleted by its writer or by the owner of the profile, and nobody else" {
    const t = try TestApp.start(allocator, .{});
    defer t.deinit();
    const ada = try t.user("ada");
    const grace = try t.user("grace");
    const eve = try t.user("eve");
    for ([_]TestApp.User{ grace, ada }) |deleter| {
        const id = (try t.parse(Shout, try shout(t, "ada", grace.token, "hello"))).id;
        const path = try std.fmt.allocPrint(t.arena.allocator(), "/v1/shouts/{d}", .{id});
        try expectEqual(404, (try t.json(.DELETE, path, eve.token, null)).status);
        try expectEqual(401, (try t.json(.DELETE, path, null, null)).status);
        try expectEqual(204, (try t.json(.DELETE, path, deleter.token, null)).status);
        try expectEqual(404, (try t.json(.DELETE, path, deleter.token, null)).status);
    }
}

test "a private user's shouts show to nobody else, and a private profile takes none" {
    const t = try TestApp.start(allocator, .{});
    defer t.deinit();
    const ada = try t.user("ada");
    const pia = try t.user("pia");
    try expectEqual(201, (try shout(t, "ada", pia.token, "before")).status);
    try expectEqual(200, (try change(t, pia.token, .{ .is_private = true })).status);

    try expectEqual(0, (try shouts(t, "ada", null, "")).items.len);
    try expectEqual(0, (try shouts(t, "ada", ada.token, "")).items.len);
    try expectEqual(1, (try shouts(t, "ada", pia.token, "")).items.len);
    try expectEqual(403, (try shout(t, "ada", pia.token, "after")).status);
    try expectEqual(404, (try shout(t, "pia", ada.token, "hi")).status);
    try expectEqual(404, (try t.json(.GET, "/v1/users/pia/shouts", ada.token, null)).status);
    try expectEqual(201, (try shout(t, "pia", pia.token, "note to self")).status);
}

test "an export has pictures and written shouts, and importing it skips them" {
    const t = try TestApp.start(allocator, .{});
    defer t.deinit();
    const ada = try t.user("ada");
    _ = try t.user("pia");
    try expectEqual(204, try put(t, "/v1/me/avatar", ada.token, png));
    try expectEqual(204, try put(t, "/v1/me/banner", ada.token, jpeg));
    for ([_][]const u8{ "ada", "pia" }) |on| try expectEqual(201, (try shout(t, on, ada.token, "hello")).status);
    _ = try t.pool.exec("update users set is_private = true where username = 'pia'", .{});

    const exported = (try t.json(.GET, "/v1/me/export", ada.token, null)).body;
    try expectEqual(1 + 2 + 2, std.mem.countScalar(u8, exported, '\n'));
    try expect(std.mem.find(u8, exported, "\"kind\" : \"banner\"") != null);
    try expect(std.mem.find(u8, exported, "pia") == null);
    const file = try std.mem.concat(t.arena.allocator(), u8, &.{ exported, "{\"artist\":\"A\",\"title\":\"T\",\"listened_at\":1700000000}\n" });
    const bearer = try std.fmt.allocPrint(t.arena.allocator(), "Bearer {s}", .{ada.token});
    const imported = try t.request(.POST, "/v1/me/imports", &.{.{ .name = "authorization", .value = bearer }}, file);
    try expectEqual(202, imported.status);
    const Import = struct { total: i32, ignored: i32 };
    const result = try t.parse(Import, imported);
    try expectEqual(1, result.total);
    try expectEqual(0, result.ignored);
}
