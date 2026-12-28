//! What a website needs to know about this server before anyone signs in.
const httpz = @import("httpz");
const settings = @import("../settings.zig");
const RequestContext = @import("../app.zig").RequestContext;

pub fn routes(router: anytype) void {
    router.get("/v1/site", site, .{});
}

fn site(context: *RequestContext, req: *httpz.Request, res: *httpz.Response) !void {
    const values = context.app.values();
    const conn = try context.app.pool.acquire();
    defer context.app.pool.release(conn);
    const texts = try settings.texts(conn, req.arena);
    const Banner = struct { text: []const u8, link: ?[]const u8, tone: []const u8 };
    const link = texts.get(.banner_link);
    try res.json(.{
        .name = texts.get(.site_name),
        .description = texts.get(.site_description),
        .home_title = texts.get(.home_title),
        .home_text = texts.get(.home_text),
        .footer_text = texts.get(.footer_text),
        .address = texts.get(.site_address),
        .accent = texts.get(.accent),
        .banner = if (texts.get(.banner_text).len == 0) null else @as(?Banner, .{
            .text = texts.get(.banner_text),
            .link = if (link.len > 0) link else null,
            .tone = texts.get(.banner_tone),
        }),
        .features = .{
            .sign_ups = values.sign_ups,
            .shouts = values.shouts,
            .playlists = values.playlists,
            .imports = values.imports,
            .connections = values.connections,
            .pictures = values.pictures,
            .apps = values.apps,
        },
        .limits = .{
            .shout_length = values.shout_length,
            .about_length = values.about_length,
            .playlist_tracks = values.playlist_tracks,
            .playlist_members = values.playlist_members,
            .picture_bytes = values.picture_bytes,
        },
    }, .{});
}
