//! What owners change while femme runs. The database holds only what differs from the defaults.
const std = @import("std");
const pg = @import("pg");
const App = @import("app.zig").App;
const Config = @import("config.zig").Config;
const db = @import("db/db.zig");
const profiles = @import("profiles.zig");

const log = std.log.scoped(.settings);
const Allocator = std.mem.Allocator;

/// Switches and limits. Every process keeps a copy, as most requests need one.
pub const Values = struct {
    sign_ups: bool = true,
    shouts: bool = true,
    playlists: bool = true,
    imports: bool = true,
    connections: bool = true,
    pictures: bool = true,
    apps: bool = true,

    /// Reads per minute from one address without a token, and with an API key; 0 is no limit.
    anon_rate: u32,
    key_rate: u32,
    registrations_per_hour: u32 = 5,
    /// Failures one client address may make across all usernames in 15 minutes.
    login_failures: u32 = 50,
    renames_per_day: u32 = 5,
    /// A replaced image keeps its space until the database cleans up, so one per kind does not bound it.
    pictures_per_hour: u32 = 60,
    picture_bytes: u32 = 1024 * 1024,
    about_length: u32 = 10_000,
    shout_length: u32 = 1000,
    shouts_per_hour: u32 = 30,
    following: u32 = 2000,
    follows_per_hour: u32 = 200,
    playlists_per_user: u32 = 200,
    playlist_tracks: u32 = 1000,
    playlist_members: u32 = 50,
    apps_per_user: u32 = 10,
    corrections_per_user: u32 = 1000,
    covers_per_hour: u32 = 500,
    covers_bytes: u32 = 100 * 1024 * 1024,
    imports_waiting: u32 = 5,
    streams_per_address: u32 = 20,
    musicbrainz_interval_ms: u32,
    /// A service that is being listened to is asked often, others rarely.
    connection_busy_seconds: u32 = 3 * 60,
    connection_quiet_seconds: u32 = 15 * 60,

    /// Without anything from the database.
    pub fn from(config: Config) Values {
        return .{ .anon_rate = config.anon_rate, .key_rate = config.key_rate, .musicbrainz_interval_ms = config.mb_min_interval_ms };
    }
};

const names = @typeInfo(Values).@"struct".field_names;

/// The least and the most of each limit. All of them fit an `int` of the database.
const bounds = struct {
    const anon_rate = .{ 0, 100_000 };
    const key_rate = .{ 0, 100_000 };
    const registrations_per_hour = .{ 1, 10_000 };
    const login_failures = .{ 10, 10_000 };
    const renames_per_day = .{ 0, 1000 };
    const pictures_per_hour = .{ 1, 10_000 };
    /// The server takes bodies of 2 MB.
    const picture_bytes = .{ 64 * 1024, 2 * 1024 * 1024 };
    const about_length = .{ 0, 100_000 };
    const shout_length = .{ 1, 10_000 };
    const shouts_per_hour = .{ 1, 10_000 };
    const following = .{ 0, 100_000 };
    const follows_per_hour = .{ 1, 100_000 };
    const playlists_per_user = .{ 0, 10_000 };
    const playlist_tracks = .{ 1, 10_000 };
    const playlist_members = .{ 0, 1000 };
    const apps_per_user = .{ 0, 1000 };
    const corrections_per_user = .{ 0, 100_000 };
    const covers_per_hour = .{ 1, 100_000 };
    const covers_bytes = .{ 0, 2_000_000_000 };
    const imports_waiting = .{ 1, 100 };
    const streams_per_address = .{ 1, 1000 };
    /// The public service asks for no more than one call a second.
    const musicbrainz_interval_ms = .{ 1000, 60_000 };
    /// 50 plays of 30 seconds, the most one answer of a service has, take 25 minutes.
    const connection_busy_seconds = .{ 60, 1500 };
    const connection_quiet_seconds = .{ 60, 1500 };
};

/// What the website shows. Only it reads these, so no process keeps them.
pub const Text = enum {
    site_name,
    site_address,
    site_description,
    home_title,
    home_text,
    footer_text,
    accent,
    banner_text,
    banner_link,
    banner_tone,

    const Rule = struct { default: []const u8 = "", max: u32, required: bool = false, lines: bool = false };

    fn rule(text: Text) Rule {
        return switch (text) {
            .site_name => .{ .default = "fmtracker", .max = 40, .required = true },
            .site_address => .{ .default = "fm.elisiei.cc", .max = 60, .required = true },
            .site_description => .{ .max = 200 },
            .home_title => .{ .max = 80 },
            .home_text => .{ .max = 500, .lines = true },
            .footer_text => .{ .max = 200 },
            .accent => .{ .default = "#58bfff", .max = 7, .required = true },
            .banner_text => .{ .max = 300 },
            .banner_link => .{ .max = 300 },
            .banner_tone => .{ .default = "info", .max = 7, .required = true },
        };
    }

    fn clean(text: Text, arena: Allocator, raw: []const u8) !?[]const u8 {
        const about = text.rule();
        if (raw.len == 0) return if (about.required) null else "";
        return switch (text) {
            .accent => profiles.cleanColor(arena, raw),
            .banner_tone => if (std.mem.eql(u8, raw, "info") or std.mem.eql(u8, raw, "warning")) raw else null,
            .banner_link => if (isLink(raw) and raw.len <= about.max) raw else null,
            else => if (about.lines) profiles.cleanBlock(arena, raw, about.max) else profiles.cleanLine(raw, about.max),
        };
    }
};

/// A path of the website or a web address, so that no link can run a script.
fn isLink(text: []const u8) bool {
    for (text) |c| if (c <= ' ' or c == '\\' or c >= 0x7f) return false;
    if (std.mem.startsWith(u8, text, "/")) return !std.mem.startsWith(u8, text, "//");
    return std.mem.startsWith(u8, text, "https://") or std.mem.startsWith(u8, text, "http://");
}

pub const Cache = struct {
    mutex: std.Io.Mutex = .init,
    values: Values,
    read_at: ?std.Io.Timestamp = null,
    /// Held while reading, so that an older answer cannot replace a newer one.
    reading: std.Io.Mutex = .init,

    const max_age_ms = 5000;

    pub fn current(cache: *Cache, io: std.Io) Values {
        cache.mutex.lockUncancelable(io);
        defer cache.mutex.unlock(io);
        return cache.values;
    }

    /// Reads the settings again when they are old. Others go on with the last ones meanwhile, and so
    /// does everyone while the database cannot be read. The caller holds no connection.
    pub fn refresh(cache: *Cache, app: *App) void {
        {
            cache.mutex.lockUncancelable(app.io);
            defer cache.mutex.unlock(app.io);
            if (cache.read_at) |at| if (at.untilNow(app.io, .awake).toMilliseconds() < max_age_ms) return;
            cache.read_at = .now(app.io, .awake);
        }
        cache.read(app) catch |err| log.warn("settings stay as they were: {t}", .{err});
    }

    pub fn read(cache: *Cache, app: *App) !void {
        try cache.reading.lock(app.io);
        defer cache.reading.unlock(app.io);
        var arena: std.heap.ArenaAllocator = .init(app.allocator);
        defer arena.deinit();
        const conn = try app.pool.acquire();
        defer app.pool.release(conn);
        var values: Values = .from(app.config);
        for (try stored(conn, arena.allocator())) |row| inline for (names) |name| if (std.mem.eql(u8, row.key, name)) {
            if (parse(@FieldType(Values, name), row.value)) |value| @field(values, name) = value;
        };
        cache.mutex.lockUncancelable(app.io);
        defer cache.mutex.unlock(app.io);
        cache.values = values;
    }
};

fn parse(comptime T: type, text: []const u8) ?T {
    if (T == bool) return std.mem.eql(u8, text, "true");
    return std.fmt.parseInt(T, text, 10) catch null;
}

const Row = struct { key: []const u8, value: []const u8 };

fn stored(conn: *pg.Conn, arena: Allocator) ![]Row {
    return db.all(Row, conn, arena, "select key, value from settings", .{});
}

pub const Texts = std.EnumArray(Text, []const u8);

pub fn texts(conn: *pg.Conn, arena: Allocator) !Texts {
    var out: Texts = undefined;
    for (std.enums.values(Text)) |text| out.set(text, text.rule().default);
    for (try stored(conn, arena)) |row| if (std.meta.stringToEnum(Text, row.key)) |text| out.set(text, row.value);
    return out;
}

/// One setting as an owner sees it.
pub const Item = struct {
    key: []const u8,
    type: enum { @"switch", number, text, color, choice },
    value: std.json.Value,
    default: std.json.Value,
    min: ?u32 = null,
    max: ?u32 = null,
    choices: ?[]const []const u8 = null,
};

pub fn list(conn: *pg.Conn, arena: Allocator, config: Config) ![]Item {
    var items: std.ArrayList(Item) = .empty;
    const rows = try stored(conn, arena);
    const shown = try texts(conn, arena);
    for (std.enums.values(Text)) |text| {
        const about = text.rule();
        try items.append(arena, .{
            .key = @tagName(text),
            .type = switch (text) {
                .accent => .color,
                .banner_tone => .choice,
                else => .text,
            },
            .value = .{ .string = shown.get(text) },
            .default = .{ .string = about.default },
            .min = if (about.required) 1 else 0,
            .max = about.max,
            .choices = if (text == .banner_tone) &.{ "info", "warning" } else null,
        });
    }
    const defaults: Values = .from(config);
    inline for (names) |name| {
        const T = @FieldType(Values, name);
        const default = @field(defaults, name);
        var value = default;
        for (rows) |row| if (std.mem.eql(u8, row.key, name)) {
            value = parse(T, row.value) orelse default;
        };
        try items.append(arena, if (T == bool)
            .{ .key = name, .type = .@"switch", .value = .{ .bool = value }, .default = .{ .bool = default } }
        else
            .{ .key = name, .type = .number, .value = .{ .integer = value }, .default = .{ .integer = default }, .min = @field(bounds, name)[0], .max = @field(bounds, name)[1] });
    }
    return items.items;
}

/// What the database keeps for a value, or null when `key` cannot have it.
pub fn encode(arena: Allocator, key: []const u8, value: std.json.Value) !?[]const u8 {
    if (std.meta.stringToEnum(Text, key)) |text| return if (value == .string) try text.clean(arena, value.string) else null;
    inline for (names) |name| if (std.mem.eql(u8, key, name)) {
        if (@FieldType(Values, name) == bool) return if (value != .bool) null else if (value.bool) "true" else "false";
        if (value != .integer or value.integer < @field(bounds, name)[0] or value.integer > @field(bounds, name)[1]) return null;
        return try std.fmt.allocPrint(arena, "{d}", .{value.integer});
    };
    return null;
}

pub fn isKey(key: []const u8) bool {
    if (std.meta.stringToEnum(Text, key) != null) return true;
    inline for (names) |name| if (std.mem.eql(u8, key, name)) return true;
    return false;
}

test "a banner links to a page or the web, and to nothing else" {
    for ([_][]const u8{ "/charts", "https://example.org/a?b#c", "http://example.org" }) |good| try std.testing.expect(isLink(good));
    for ([_][]const u8{ "//evil.example", "/\\evil.example", "javascript:alert(1)", "charts", "https://a b", "data:text/html,x" }) |bad| try std.testing.expect(!isLink(bad));
}
