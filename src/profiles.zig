//! How users present themselves: display names, avatars and banners.
const std = @import("std");
const App = @import("app.zig").App;
const art = @import("art.zig");
const auth = @import("auth.zig");
const catalog = @import("catalog.zig");
const db = @import("db/db.zig");
const objects = @import("objects.zig");

pub const Picture = enum { avatar, banner };

pub const max_image = 1024 * 1024;
/// A replaced image keeps its space until the database cleans up, so one per kind does not bound it.
const max_per_hour = 60;
const max_name = 50;

/// SQL for where a user's picture is served, or null when there is none.
pub inline fn address(comptime picture: Picture, comptime user_id: []const u8) []const u8 {
    return "(select '/v1/art/profiles/' || i.key from profile_images i where i.user_id = " ++ user_id ++ " and i.kind = '" ++ @tagName(picture) ++ "')";
}

/// SQL for a user in a list: the username, the display name and the avatar.
pub inline fn person(comptime table: []const u8) []const u8 {
    return table ++ ".username, " ++ table ++ ".display_name, " ++ address(.avatar, table ++ ".id");
}

pub fn cleanName(raw: []const u8) ?[]const u8 {
    return cleanLine(raw, max_name);
}

/// The trimmed text, or null unless it is 1 to `max` characters that show and keep their order: the
/// ones that hide or turn text around could make one name look like another.
pub fn cleanLine(raw: []const u8, max: usize) ?[]const u8 {
    const name = catalog.cleanText(raw) orelse return null;
    var points = std.unicode.Utf8View.initUnchecked(name).iterator();
    var length: usize = 0;
    while (points.nextCodepoint()) |c| {
        length += 1;
        switch (c) {
            0x61c, 0x200b, 0x200e, 0x200f, 0x2028...0x202e, 0x2060...0x206f, 0xfeff => return null,
            else => {},
        }
    }
    return if (length <= max) name else null;
}

test "a display name is 1 to 50 visible characters" {
    try std.testing.expectEqualStrings("Björk 🎧", cleanName("  Björk 🎧 ").?);
    const long: [51][2]u8 = @splat("é".*);
    try std.testing.expectEqual(100, cleanName(std.mem.sliceAsBytes(long[0..50])).?.len);
    for ([_][]const u8{ "", "  ", std.mem.sliceAsBytes(&long), "a\nb", "evil\u{202e}moc", "a\u{200b}da", "\xff" }) |bad| try std.testing.expectEqual(null, cleanName(bad));
}

/// SQL for the colour of a user's banner, or null when there is no banner or its colour is not known.
pub const banner_color = "(select i.color from profile_images i where i.user_id = users.id and i.kind = 'banner')";

/// `#rrggbb` in lowercase, or null for anything else and for pure black and white, on which either
/// the page or the text would vanish.
pub fn cleanColor(arena: std.mem.Allocator, raw: []const u8) !?[]const u8 {
    if (raw.len != 7 or raw[0] != '#') return null;
    for (raw[1..]) |c| if (!std.ascii.isHex(c)) return null;
    const color = try std.ascii.allocLowerString(arena, raw);
    return if (std.mem.eql(u8, color, "#000000") or std.mem.eql(u8, color, "#ffffff")) null else color;
}

/// SQL for how the profile shows what its user is playing.
pub const widget_columns = "coalesce(widget_color, 'cover'), widget_visualizer, widget_background, widget_cover, widget_client";

pub const Visualizer = enum { bars, mirror, blocks, dots, wave, rings, none };
pub const Background = enum { moving, still, none };

/// The countries of ISO 3166-1, and Kosovo, which has no code there but one that everybody uses.
const countries = "AD AE AF AG AI AL AM AO AQ AR AS AT AU AW AX AZ BA BB BD BE BF BG BH BI BJ BL BM BN BO BQ BR BS BT BV BW BY BZ " ++
    "CA CC CD CF CG CH CI CK CL CM CN CO CR CU CV CW CX CY CZ DE DJ DK DM DO DZ EC EE EG EH ER ES ET FI FJ FK FM FO FR " ++
    "GA GB GD GE GF GG GH GI GL GM GN GP GQ GR GS GT GU GW GY HK HM HN HR HT HU ID IE IL IM IN IO IQ IR IS IT JE JM JO JP " ++
    "KE KG KH KI KM KN KP KR KW KY KZ LA LB LC LI LK LR LS LT LU LV LY MA MC MD ME MF MG MH MK ML MM MN MO MP MQ MR MS MT MU MV MW MX MY MZ " ++
    "NA NC NE NF NG NI NL NO NP NR NU NZ OM PA PE PF PG PH PK PL PM PN PR PS PT PW PY QA RE RO RS RU RW " ++
    "SA SB SC SD SE SG SH SI SJ SK SL SM SN SO SR SS ST SV SX SY SZ TC TD TF TG TH TJ TK TL TM TN TO TR TT TV TW TZ " ++
    "UA UG UM US UY UZ VA VC VE VG VI VN VU WF WS XK YE YT ZA ZM ZW";

pub fn isCountry(code: []const u8) bool {
    var known = std.mem.tokenizeScalar(u8, countries, ' ');
    while (known.next()) |one| if (std.mem.eql(u8, one, code)) return true;
    return false;
}

pub const max_about = 10_000;

/// The trimmed text, or null unless it is at most `max` characters. Line breaks and tabs are the only
/// control characters it may have.
pub fn cleanBlock(arena: std.mem.Allocator, raw: []const u8, max: usize) !?[]const u8 {
    const text = std.mem.trim(u8, try std.mem.replaceOwned(u8, arena, raw, "\r\n", "\n"), " \t\n");
    const view = std.unicode.Utf8View.init(text) catch return null;
    var points = view.iterator();
    var length: usize = 0;
    while (points.nextCodepoint()) |c| {
        length += 1;
        if (c != '\n' and c != '\t' and (c < 0x20 or (c >= 0x7f and c <= 0x9f))) return null;
    }
    return if (length <= max) text else null;
}

pub const Outcome = enum { stored, not_image, too_large, too_many, unavailable };

/// Sets the user's picture. The same image again keeps its address.
pub fn set(app: *App, arena: std.mem.Allocator, user_id: i64, picture: Picture, image: []const u8) !Outcome {
    if (image.len > max_image) return .too_large;
    if (art.imageType(image) == null) return .not_image;
    const key = std.fmt.bytesToHex(try auth.newSecret(app.io), .lower);

    const digest = objects.digestOf(image);

    // No connection is held while waiting for a slot, or for the bucket.
    try app.cover_slots.wait(app.io);
    defer app.cover_slots.post(app.io);
    {
        const conn = try app.pool.acquire();
        defer app.pool.release(conn);
        const State = struct { same: bool };
        const state = (try db.one(State, conn, arena, "select exists(select 1 from profile_images where user_id = $1 and kind = $2 and digest = $3)", .{ user_id, @tagName(picture), &digest })).?;
        if (state.same) return .stored;
        if (try auth.hit(conn, try std.fmt.allocPrint(arena, "picture:{d}", .{user_id}), 60 * 60) > max_per_hour) return .too_many;
    }
    const in_row = objects.store(app, arena, .profile_images, &key, image) catch |err| return if (objects.isOutage(err)) .unavailable else err;
    const conn = try app.pool.acquire();
    defer app.pool.release(conn);
    try conn.begin();
    errdefer db.rollback(conn);
    _ = try conn.exec(
        \\insert into profile_images (user_id, kind, key, image, digest) values ($1, $2, $3, $4, $5)
        \\on conflict (user_id, kind) do update set key = excluded.key, image = excluded.image, digest = excluded.digest, color = null
    , .{ user_id, @tagName(picture), &key, in_row, &digest });
    if (in_row == null) try objects.claim(conn, arena, .profile_images, &key);
    try conn.commit();
    return .stored;
}
