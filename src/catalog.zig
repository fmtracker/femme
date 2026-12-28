//! Artists, albums and tracks, keyed by normalised name.
const std = @import("std");
const pg = @import("pg");
const Submission = @import("scrobbles.zig").Submission;

/// The names are the tables.
pub const Kind = enum { artists, albums, tracks };

const max_text = 800;

/// The trimmed name, or null unless it is 1 to 800 bytes of UTF-8 without control characters.
pub fn cleanText(raw: []const u8) ?[]const u8 {
    const text = std.mem.trim(u8, raw, " \t\r\n");
    if (text.len == 0 or text.len > max_text) return null;
    var view = std.unicode.Utf8View.init(text) catch return null;
    var points = view.iterator();
    while (points.nextCodepoint()) |c| if (c < 0x20 or (c >= 0x7f and c <= 0x9f)) return null;
    return text;
}

/// `artists` are those of the track and of the album.
pub const Resolved = struct { track_id: i64, album_id: ?i64, artists: [2]i64 };

/// Finds or creates the rows for a submission whose names passed `cleanText`.
/// Runs outside any transaction so concurrent batches cannot deadlock; an unused row is harmless.
pub fn resolve(conn: *pg.Conn, item: Submission) !Resolved {
    const artist_id = try resolveArtist(conn, item.artist);
    var album_id: ?i64 = null;
    var owner = artist_id;
    if (item.album) |title| {
        if (item.album_artist) |name| owner = try resolveArtist(conn, name);
        album_id = try resolveTitle(conn, "albums", owner, title);
    }
    const track_id = try resolveTitle(conn, "tracks", artist_id, item.title);
    // A hint, which the lookup checks. The length stays with the play: a wrong one would count for everyone.
    if (item.recording_mbid) |mbid| _ = try conn.exec("update tracks set mbid = $2 where id = $1 and mbid is null", .{ track_id, mbid });
    return .{ .track_id = track_id, .album_id = album_id, .artists = .{ artist_id, owner } };
}

/// Finds or creates one item. The names passed `cleanText`; an artist has no `title`.
pub fn resolveItem(conn: *pg.Conn, kind: Kind, artist: []const u8, title: []const u8) !i64 {
    const artist_id = try resolveArtist(conn, artist);
    return switch (kind) {
        .artists => artist_id,
        inline .albums, .tracks => |known| resolveTitle(conn, @tagName(known), artist_id, title),
    };
}

fn resolveTitle(conn: *pg.Conn, comptime table: []const u8, artist_id: i64, title: []const u8) !i64 {
    return findOrInsert(
        conn,
        // Also by a title it had before an admin changed it.
        "select id from (select id, 0 as rank from " ++ table ++ " where artist_id = $1 and title_key = text_key($2)" ++
            " union all select item_id, 1 from title_aliases where kind = '" ++ table ++ "' and artist_id = $1 and title_key = text_key($2)) x order by rank limit 1",
        "insert into " ++ table ++ " (artist_id, title, title_key) values ($1, $2, text_key($2)) on conflict do nothing returning id",
        .{ artist_id, title },
    );
}

/// The artist that `id` stands for: itself, unless it is another name of one.
pub fn followArtist(conn: *pg.Conn, id: i64) !i64 {
    return try queryId(conn, "select redirect_id from artists where id = $1 and redirect_id is not null", .{id}) orelse id;
}

/// The item with this MusicBrainz id.
pub fn findByMbid(conn: *pg.Conn, comptime kind: Kind, mbid: []const u8) !?i64 {
    return queryId(conn, "select id from " ++ @tagName(kind) ++ " where mbid = $1" ++ (if (kind == .artists) " and redirect_id is null" else "") ++ " order by id limit 1", .{mbid});
}

/// The item with these names, which passed `cleanText`. An artist has no `title`.
pub fn findByName(conn: *pg.Conn, comptime kind: Kind, artist: []const u8, title: []const u8) !?i64 {
    if (kind == .artists) return queryId(conn, find_artist, .{artist});
    const by = " x join artists a on x.artist_id = coalesce(a.redirect_id, a.id) where a.name_key = text_key($1) and x.title_key = text_key($2)";
    return try queryId(conn, "select x.id from " ++ @tagName(kind) ++ by, .{ artist, title }) orelse
        queryId(conn, "select x.item_id from title_aliases" ++ by ++ " and x.kind = '" ++ @tagName(kind) ++ "'", .{ artist, title });
}

/// Also by its other names.
const find_artist = "select coalesce(redirect_id, id) from artists where name_key = text_key($1)";

fn resolveArtist(conn: *pg.Conn, name: []const u8) !i64 {
    return findOrInsert(
        conn,
        find_artist,
        "insert into artists (name, name_key) values ($1, text_key($1)) on conflict do nothing returning id",
        .{name},
    );
}

fn findOrInsert(conn: *pg.Conn, select: []const u8, insert: []const u8, args: anytype) !i64 {
    if (try queryId(conn, select, args)) |id| return id;
    if (try queryId(conn, insert, args)) |id| return id;
    // Someone else inserted it between the two statements.
    return try queryId(conn, select, args) orelse error.CatalogRowVanished;
}

fn queryId(conn: *pg.Conn, sql: []const u8, args: anytype) !?i64 {
    var row = try conn.row(sql, args) orelse return null;
    const id = try row.get(i64, 0);
    try row.deinit();
    return id;
}
