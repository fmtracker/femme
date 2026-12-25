//! The only writer of corrections: names a user wants replaced in everything they play.
const std = @import("std");
const pg = @import("pg");
const App = @import("app.zig").App;
const catalog = @import("catalog.zig");
const db = @import("db/db.zig");
const Submission = @import("scrobbles.zig").Submission;

const Allocator = std.mem.Allocator;
const Kind = catalog.Kind;

pub const max_per_user = 1000;

/// An artist, or an album or track by its artist. An artist has no title.
pub const Name = struct {
    artist: []const u8,
    title: []const u8 = "",

    /// The name as the catalog takes it, or null when it cannot name a `kind`.
    pub fn clean(name: Name, kind: Kind) ?Name {
        const artist = catalog.cleanText(name.artist) orelse return null;
        if (kind == .artists) return if (name.title.len == 0) .{ .artist = artist } else null;
        return .{ .artist = artist, .title = catalog.cleanText(name.title) orelse return null };
    }
};

pub fn exist(conn: *pg.Conn, user_id: i64) !bool {
    return (try conn.exec("select 1 from corrections where user_id = $1 limit 1", .{user_id}) orelse 0) > 0;
}

/// The play under the names its user wants. A correction of the artist comes first, then one of the
/// track, which may name the artist either way. An album keeps its artist when only the track changes.
pub fn apply(conn: *pg.Conn, arena: Allocator, user_id: i64, item: Submission) !Submission {
    const Names = struct { artist: []const u8, title: []const u8, album: ?[]const u8, album_artist: ?[]const u8 };
    const names = (try db.one(Names, conn, arena, "with n as (select coalesce(" ++ artistFor("$2::text") ++ ", $2::text) as artist," ++
        " coalesce(" ++ artistFor("$5::text") ++ ", $5::text) as album_artist)" ++
        " select coalesce(t.to_artist, n.artist), coalesce(t.to_title, $3::text), coalesce(al.to_title, $4::text), coalesce(al.to_artist, n.album_artist, n.artist)" ++
        " from n left join lateral (" ++ titled("tracks", "$2::text", "n.artist", "$3::text") ++ ") t on true" ++
        " left join lateral (" ++ titled("albums", "coalesce($5::text, $2::text)", "coalesce(n.album_artist, n.artist)", "$4::text") ++ ") al on true", .{ user_id, item.artist, item.title, item.album, item.album_artist })).?;
    var out = item;
    out.artist = names.artist;
    out.title = names.title;
    out.album = names.album;
    out.album_artist = names.album_artist;
    // It identified the track by its old name.
    if (!std.mem.eql(u8, item.artist, out.artist) or !std.mem.eql(u8, item.title, out.title)) out.recording_mbid = null;
    return out;
}

inline fn artistFor(comptime name: []const u8) []const u8 {
    return "(select to_artist from corrections where user_id = $1 and kind = 'artists' and text_key(from_artist) = text_key(" ++ name ++ ") and text_key(from_title) = '')";
}

inline fn titled(comptime kind: []const u8, comptime sent: []const u8, comptime corrected: []const u8, comptime title: []const u8) []const u8 {
    return "select to_artist, to_title from corrections where user_id = $1 and kind = '" ++ kind ++ "'" ++
        " and text_key(from_artist) in (text_key(" ++ sent ++ "), text_key(" ++ corrected ++ ")) and text_key(from_title) = text_key(" ++ title ++ ")" ++
        " order by text_key(from_artist) = text_key(" ++ sent ++ ") desc limit 1";
}

pub const Outcome = union(enum) { added: i64, same_name, full };

/// Replaces `from` with `to` in the user's past plays, loves and covers, and in every play to come.
/// Both names passed `clean`.
pub fn add(app: *App, arena: Allocator, user_id: i64, kind: Kind, from: Name, to: Name) !Outcome {
    const conn = try app.pool.acquire();
    defer app.pool.release(conn);
    const Same = struct { same: bool };
    if ((try db.one(Same, conn, arena, "select text_key($1) = text_key($2) and text_key($3) = text_key($4)", .{ from.artist, to.artist, from.title, to.title })).?.same) return .same_name;

    // Catalog rows come first and outside the transaction, as for scrobbles.
    const new = try catalog.resolveItem(conn, kind, to.artist, to.title);
    const old = switch (kind) {
        inline else => |known| try catalog.findByName(conn, known, from.artist, from.title),
    };
    if (kind == .artists) if (old) |id| {
        // Sorted, so two of these at once cannot deadlock.
        _ = try conn.exec("insert into tracks (artist_id, title, title_key, duration_ms) select $2, t.title, t.title_key, t.duration_ms from tracks t where t.artist_id = $3" ++
            " and (exists(select 1 from scrobbles s where s.user_id = $1 and s.track_id = t.id) or exists(select 1 from loves l where l.user_id = $1 and l.kind = 'tracks' and l.item_id = t.id)" ++
            " or exists(select 1 from covers c where c.user_id = $1 and c.track_id = t.id) or exists(select 1 from now_playing p where p.user_id = $1 and p.track_id = t.id))" ++
            " order by t.title_key on conflict do nothing", .{ user_id, new, id });
        _ = try conn.exec("insert into albums (artist_id, title, title_key) select $2, al.title, al.title_key from albums al where al.artist_id = $3" ++
            " and (exists(select 1 from scrobbles s where s.user_id = $1 and s.album_id = al.id) or exists(select 1 from loves l where l.user_id = $1 and l.kind = 'albums' and l.item_id = al.id)" ++
            " or exists(select 1 from now_playing p where p.user_id = $1 and p.album_id = al.id))" ++
            " order by al.title_key on conflict do nothing", .{ user_id, new, id });
    };

    try conn.begin();
    errdefer db.rollback(conn);
    // First, as for scrobbles: the row lock orders this write against others and the taste refresh.
    _ = try conn.exec("update users set taste_dirty = true where id = $1", .{user_id});
    const id = try store(conn, arena, user_id, kind, from, to) orelse {
        try conn.rollback();
        return .full;
    };
    if (old) |old_id| {
        const ids = .{ user_id, old_id, new };
        switch (kind) {
            .artists => {
                try moveTracks(conn, renamed("tracks"), ids);
                try moveAlbums(conn, renamed("albums"), ids);
                try moveLoves(conn, "artists", one, ids);
            },
            .albums => try moveAlbums(conn, one, ids),
            .tracks => try moveTracks(conn, one, ids),
        }
    }
    try conn.commit();
    return .{ .added = id };
}

/// Null when the user has too many. No stored correction leads to a name that another one replaces.
fn store(conn: *pg.Conn, arena: Allocator, user_id: i64, kind: Kind, from: Name, to: Name) !?i64 {
    _ = try conn.exec("delete from corrections where user_id = $1 and kind = $2 and text_key(from_artist) = text_key($3) and text_key(from_title) = text_key($4)", .{ user_id, @tagName(kind), to.artist, to.title });
    if (kind == .artists) {
        _ = try conn.exec("update corrections set to_artist = $3 where user_id = $1 and text_key(to_artist) = text_key($2)", .{ user_id, from.artist, to.artist });
    } else {
        _ = try conn.exec("update corrections set to_artist = $5, to_title = $6 where user_id = $1 and kind = $2 and text_key(to_artist) = text_key($3) and text_key(to_title) = text_key($4)", .{ user_id, @tagName(kind), from.artist, from.title, to.artist, to.title });
    }
    const Row = struct { id: i64 };
    const row = try db.one(Row, conn, arena,
        \\insert into corrections (user_id, kind, from_artist, from_title, to_artist, to_title)
        \\select $1, $2, $3, $4, $5, $6 where (select count(*) from corrections where user_id = $1) < $7::int
        \\on conflict (user_id, kind, text_key(from_artist), text_key(from_title))
        \\do update set to_artist = excluded.to_artist, to_title = excluded.to_title returning id
    , .{ user_id, @tagName(kind), from.artist, from.title, to.artist, to.title, @as(i32, max_per_user) });
    return if (row) |found| found.id else null;
}

/// `(old, new)` ids to move between; `$2` and `$3` are the item's, or its artist's.
const one = "(select $2::bigint as old, $3::bigint as new) m";

inline fn renamed(comptime table: []const u8) []const u8 {
    return "(select o.id as old, n.id as new from " ++ table ++ " o join " ++ table ++ " n on n.artist_id = $3::bigint and n.title_key = o.title_key where o.artist_id = $2::bigint) m";
}

fn moveTracks(conn: *pg.Conn, comptime moves: []const u8, ids: anytype) !void {
    // A play that exists under both names counts once.
    _ = try conn.exec("delete from scrobbles s using " ++ moves ++ " where s.user_id = $1 and s.track_id = m.old" ++
        " and exists(select 1 from scrobbles o where o.user_id = $1 and o.track_id = m.new and o.listened_at = s.listened_at)", ids);
    _ = try conn.exec("update scrobbles s set track_id = m.new from " ++ moves ++ " where s.user_id = $1 and s.track_id = m.old", ids);
    _ = try conn.exec("update now_playing p set track_id = m.new from " ++ moves ++ " where p.user_id = $1 and p.track_id = m.old", ids);
    _ = try conn.exec("update covers c set track_id = m.new from " ++ moves ++ " where c.user_id = $1 and c.track_id = m.old" ++
        " and not exists(select 1 from covers o where o.user_id = $1 and o.track_id = m.new)", ids);
    _ = try conn.exec("delete from covers c using " ++ moves ++ " where c.user_id = $1 and c.track_id = m.old", ids);
    try moveLoves(conn, "tracks", moves, ids);
}

fn moveAlbums(conn: *pg.Conn, comptime moves: []const u8, ids: anytype) !void {
    _ = try conn.exec("update scrobbles s set album_id = m.new from " ++ moves ++ " where s.user_id = $1 and s.album_id = m.old", ids);
    _ = try conn.exec("update now_playing p set album_id = m.new from " ++ moves ++ " where p.user_id = $1 and p.album_id = m.old", ids);
    try moveLoves(conn, "albums", moves, ids);
}

fn moveLoves(conn: *pg.Conn, comptime kind: []const u8, comptime moves: []const u8, ids: anytype) !void {
    _ = try conn.exec("with gone as (delete from loves l using " ++ moves ++ " where l.user_id = $1 and l.kind = '" ++ kind ++ "' and l.item_id = m.old returning m.new, l.loved_at)" ++
        " insert into loves (user_id, kind, item_id, loved_at) select $1, '" ++ kind ++ "', new, loved_at from gone on conflict do nothing", ids);
}
