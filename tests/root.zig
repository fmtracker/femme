// accounts_test, history_test and live_test are programs of their own, see build.zig.
test {
    _ = @import("harness.zig");
    _ = @import("server_test.zig");
    _ = @import("admin_test.zig");
    _ = @import("dashboard_test.zig");
    _ = @import("catalog_test.zig");
    _ = @import("scrobbles_test.zig");
    _ = @import("listenbrainz_test.zig");
    _ = @import("lastfm_test.zig");
    _ = @import("lastfm_reads_test.zig");
    _ = @import("stats_test.zig");
    _ = @import("charts_test.zig");
    _ = @import("enrich_test.zig");
    _ = @import("discovery_test.zig");
    _ = @import("art_test.zig");
    _ = @import("players_test.zig");
    _ = @import("oauth_test.zig");
    _ = @import("loves_test.zig");
    _ = @import("search_test.zig");
    _ = @import("covers_test.zig");
    _ = @import("profiles_test.zig");
    _ = @import("social_test.zig");
    _ = @import("bucket_test.zig");
    _ = @import("connections_test.zig");
    _ = @import("redirects_test.zig");
}
