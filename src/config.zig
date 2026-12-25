const std = @import("std");
const Environ = std.process.Environ;

pub const Config = struct {
    database_url: []const u8,
    listen: std.Io.net.IpAddress = .{ .ip4 = .{ .bytes = .{ 127, 0, 0, 1 }, .port = 5882 } },
    db_pool: u16 = 16,
    cors_origin: ?[]const u8 = null,
    trust_proxy: bool = false,
    web_url: ?[]const u8 = null,
    /// Where clients reach this server; Last.fm responses carry absolute links and images.
    public_url: ?[]const u8 = null,
    mb_mirror_url: ?[]const u8 = null,
    mb_public_url: []const u8 = "https://musicbrainz.org",
    mb_min_interval_ms: u32 = 1100,
    liebe_url: []const u8 = "http://127.0.0.1:8080",
    caa_url: []const u8 = "https://coverartarchive.org",
    /// Reads per minute from one address without a token, and with an API key; 0 is no limit.
    anon_rate: u32 = 120,
    key_rate: u32 = 600,

    pub const Error = error{ MissingFemmeDatabaseUrl, InvalidValue };

    /// The returned slices borrow from `map`. An empty variable counts as unset.
    pub fn fromEnv(map: *const Environ.Map) Error!Config {
        // Not DATABASE_URL: a shell often has that set for another project, and migrate would change its database.
        var config: Config = .{ .database_url = get(map, "FEMME_DATABASE_URL") orelse return error.MissingFemmeDatabaseUrl };
        if (get(map, "FEMME_LISTEN")) |v| config.listen = std.Io.net.IpAddress.parseLiteral(v) catch return error.InvalidValue;
        if (get(map, "FEMME_DB_POOL")) |v| {
            config.db_pool = std.fmt.parseInt(u16, v, 10) catch return error.InvalidValue;
            if (config.db_pool == 0) return error.InvalidValue;
        }
        if (get(map, "FEMME_TRUST_PROXY")) |v| {
            if (std.mem.eql(u8, v, "1")) config.trust_proxy = true else if (!std.mem.eql(u8, v, "0")) return error.InvalidValue;
        }
        if (get(map, "FEMME_MB_MIN_INTERVAL_MS")) |v| config.mb_min_interval_ms = std.fmt.parseInt(u32, v, 10) catch return error.InvalidValue;
        if (get(map, "FEMME_ANON_RATE")) |v| config.anon_rate = std.fmt.parseInt(u32, v, 10) catch return error.InvalidValue;
        if (get(map, "FEMME_KEY_RATE")) |v| config.key_rate = std.fmt.parseInt(u32, v, 10) catch return error.InvalidValue;
        config.cors_origin = get(map, "FEMME_CORS_ORIGIN");
        config.web_url = get(map, "FEMME_WEB_URL");
        config.public_url = get(map, "FEMME_PUBLIC_URL");
        config.mb_mirror_url = get(map, "FEMME_MB_MIRROR_URL");
        if (get(map, "FEMME_MB_PUBLIC_URL")) |v| config.mb_public_url = v;
        if (get(map, "FEMME_LIEBE_URL")) |v| config.liebe_url = v;
        if (get(map, "FEMME_CAA_URL")) |v| config.caa_url = v;
        return config;
    }

    fn get(map: *const Environ.Map, key: []const u8) ?[]const u8 {
        const value = map.get(key) orelse return null;
        return if (value.len == 0) null else value;
    }
};

test "only FEMME_DATABASE_URL is required and the rest has defaults" {
    var map = Environ.Map.init(std.testing.allocator);
    defer map.deinit();
    try map.put("DATABASE_URL", "postgresql://other@127.0.0.1:5432/other");
    try std.testing.expectError(error.MissingFemmeDatabaseUrl, Config.fromEnv(&map));

    try map.put("FEMME_DATABASE_URL", "postgresql://femme@127.0.0.1:5432/femme");
    const config = try Config.fromEnv(&map);
    try std.testing.expectEqualStrings("postgresql://femme@127.0.0.1:5432/femme", config.database_url);
    try std.testing.expectEqual(5882, config.listen.ip4.port);
    try std.testing.expectEqual([4]u8{ 127, 0, 0, 1 }, config.listen.ip4.bytes);
    try std.testing.expectEqual(16, config.db_pool);
    try std.testing.expectEqual(null, config.cors_origin);
    try std.testing.expectEqual(false, config.trust_proxy);
    try std.testing.expectEqual(1100, config.mb_min_interval_ms);
    try std.testing.expectEqualStrings("https://musicbrainz.org", config.mb_public_url);
    try std.testing.expectEqualStrings("http://127.0.0.1:8080", config.liebe_url);
    try std.testing.expectEqualStrings("https://coverartarchive.org", config.caa_url);
}

test "variables override the defaults and bad values are rejected" {
    var map = Environ.Map.init(std.testing.allocator);
    defer map.deinit();
    try map.put("FEMME_DATABASE_URL", "postgresql://x");
    try map.put("FEMME_LISTEN", "0.0.0.0:80");
    try map.put("FEMME_TRUST_PROXY", "1");
    const config = try Config.fromEnv(&map);
    try std.testing.expectEqual(80, config.listen.ip4.port);
    try std.testing.expectEqual(true, config.trust_proxy);

    const bad = [_][2][]const u8{ .{ "FEMME_LISTEN", "localhost" }, .{ "FEMME_DB_POOL", "0" }, .{ "FEMME_TRUST_PROXY", "yes" }, .{ "FEMME_MB_MIN_INTERVAL_MS", "-1" } };
    for (bad) |pair| {
        var copy = try map.clone(std.testing.allocator);
        defer copy.deinit();
        try copy.put(pair[0], pair[1]);
        try std.testing.expectError(error.InvalidValue, Config.fromEnv(&copy));
    }
}
