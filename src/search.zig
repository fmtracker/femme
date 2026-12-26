//! Finding artists, albums and tracks by part of their name.
const std = @import("std");
const pg = @import("pg");
const db = @import("db/db.zig");
const Kind = @import("catalog.zig").Kind;
const public_plays = @import("stats.zig").public_plays;

/// `artist_id` and `artist` name the item itself for an artist. `total` counts the matches ranked.
pub const Hit = struct { id: i64, name: []const u8, mbid: ?[]const u8, artist_id: i64, artist: []const u8, total: i64 };

/// The matches for `text`: the exact name first, then names that start with it, then those that
/// contain it, each group by plays of public users. `artist` narrows albums and tracks. Both passed `cleanText`.
///
/// shortcut: ranks at most 500 names of each group and counts plays up to 100, so a very common
/// word can miss a popular item; keep a play count per item when that starts to matter.
pub fn search(conn: *pg.Conn, arena: std.mem.Allocator, kind: Kind, text: []const u8, artist: ?[]const u8, limit: u32, offset: i64) ![]Hit {
    return switch (kind) {
        .artists => db.all(Hit, conn, arena, "with found as (" ++ candidates("coalesce(redirect_id, id) as id", "artists", "name_key", "") ++ ")" ++
            " select x.id, x.name, x.mbid::text, x.id, x.name, count(*) over () from found join artists x using (id)" ++
            rank("(x.name_key = text_key($1) or exists(select 1 from artists where redirect_id = x.id and name_key = text_key($1)))", "x.name_key", "scrobbles s" ++ public_plays ++ "join tracks t on t.id = s.track_id where t.artist_id = x.id") ++ " limit $2 offset $3", .{ text, limit, offset }),
        inline .albums, .tracks => |known| db.all(Hit, conn, arena, "with found as (" ++ candidates("id", @tagName(known), "title_key", by_artist) ++ ")" ++
            " select x.id, x.title, x.mbid::text, a.id, a.name, count(*) over () from found join " ++ @tagName(known) ++ " x using (id) join artists a on a.id = x.artist_id and a.redirect_id is null" ++
            rank("x.title_key = text_key($1)", "x.title_key", "scrobbles s" ++ public_plays ++ "where s." ++ (if (known == .albums) "album_id" else "track_id") ++ " = x.id") ++ " limit $2 offset $3", .{ text, limit, offset, artist }),
    };
}

const by_artist = " and ($4::text is null or artist_id in (select coalesce(redirect_id, id) from artists where name_key like contains_key($4)))";

inline fn candidates(comptime id: []const u8, comptime table: []const u8, comptime key: []const u8, comptime filter: []const u8) []const u8 {
    // Text that is only spaces has an empty key, which every name contains.
    const from = "(select " ++ id ++ " from " ++ table ++ " where text_key($1) <> '' and " ++ key;
    return from ++ " = text_key($1)" ++ filter ++ " limit 500) union " ++
        from ++ " like substr(contains_key($1), 2)" ++ filter ++ " limit 500) union " ++
        from ++ " like contains_key($1)" ++ filter ++ " limit 500)";
}

inline fn rank(comptime exact: []const u8, comptime key: []const u8, comptime plays: []const u8) []const u8 {
    return " order by " ++ exact ++ " desc, starts_with(" ++ key ++ ", text_key($1)) desc," ++
        " (select count(*) from (select 1 from " ++ plays ++ " limit 100) p) desc, length(" ++ key ++ "), " ++ key ++ ", x.id";
}
