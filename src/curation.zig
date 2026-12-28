//! Artists, albums and tracks as admins change them, for everyone. What an admin has set, lookups
//! leave alone. An old name keeps leading to its item, or the next play would create it again.
const std = @import("std");
const pg = @import("pg");
const catalog = @import("catalog.zig");
const corrections = @import("corrections.zig");
const db = @import("db/db.zig");
const redirects = @import("redirects.zig");
const taste = @import("taste.zig");

const Allocator = std.mem.Allocator;
const Kind = catalog.Kind;

pub const max_genres = 10;

/// Null leaves something as it is; empty or 0 is for none. The values are valid.
pub const Changes = struct {
    /// Of an artist, or the title of an album or track. Never empty.
    name: ?[]const u8 = null,
    country: ?[]const u8 = null,
    mbid: ?[]const u8 = null,
    release_year: ?i32 = null,
    duration_ms: ?i32 = null,
    genres: ?[]const []const u8 = null,
};

pub const Outcome = union(enum) {
    /// The item that has it all now.
    done: i64,
    missing,
    /// Another item has the name.
    taken,
    other_artist,
    same,
};

const Name = struct { name: []const u8 };

pub fn genresOf(conn: *pg.Conn, arena: Allocator, comptime kind: Kind, id: i64) ![]const []const u8 {
    const one = if (kind == .artists) "artist" else "track";
    const rows = try db.all(Name, conn, arena, "select g.name from " ++ one ++ "_genres x join genres g on g.id = x.genre_id where x." ++ one ++ "_id = $1 order by x.votes desc, g.name", .{id});
    const names = try arena.alloc([]const u8, rows.len);
    for (rows, names) |row, *name| name.* = row.name;
    return names;
}

pub fn editArtist(conn: *pg.Conn, arena: Allocator, asked_id: i64, sent: Changes) !Outcome {
    var changes = sent;
    var id = try catalog.followArtist(conn, asked_id);
    const Artist = struct { mbid: ?[]const u8, country: ?[]const u8, same: bool, taken: bool };
    const artist = try db.one(Artist, conn, arena, "select mbid::text, country::text, $2::text is null or name_key = text_key($2::text)," ++
        " exists(select 1 from artists where name_key = text_key($2::text)) from artists where id = $1", .{ id, changes.name }) orelse return .missing;
    // Tracks that had their genres from the artist follow it. The others know better.
    const Track = struct { id: i64 };
    const heirs = try db.all(Track, conn, arena,
        \\select t.id from tracks t where t.artist_id = $1
        \\  and array(select genre_id from track_genres where track_id = t.id order by 1) = array(select genre_id from artist_genres where artist_id = $1 order by 1)
    , .{id});
    if (!artist.same) {
        // Going back to a name it had: that one gets its own again first, and then takes everything.
        const former = try db.one(Track, conn, arena, "select id from artists where name_key = text_key($1) and redirect_id = $2", .{ changes.name.?, id });
        if (former == null and artist.taken) return .taken;
        // A new name is a new artist that this one becomes another name of. It takes along what was known.
        if (changes.mbid == null) changes.mbid = artist.mbid;
        if (changes.country == null) changes.country = artist.country;
        if (changes.genres == null) changes.genres = try genresOf(conn, arena, .artists, id);
        if (former) |other| if (!try redirects.split(conn, arena, other.id)) return .taken;
        id = try redirects.merge(conn, arena, id, changes.name.?) orelse return .taken;
    }

    try conn.begin();
    errdefer db.rollback(conn);
    // From here on it cannot become another name of one.
    try corrections.lockRules(conn);
    id = try catalog.followArtist(conn, id);
    if (changes.genres != null) try holdListeners(conn, .artists, id);
    _ = try conn.exec(
        \\update artists set name = coalesce($2::text, name), country = case when $3::text is null then country else nullif($3::text, '') end,
        \\  mbid = case when $4::text is null then mbid else nullif($4::text, '')::uuid end, enrich_state = 'fixed', enrich_attempts = 0 where id = $1
    , .{ id, changes.name, changes.country, changes.mbid });
    if (changes.genres) |genres| {
        const old = try arena.alloc(i64, heirs.len);
        for (heirs, old) |track, *out| out.* = track.id;
        // Some may have become others with the new name.
        const tracks = try db.all(Track, conn, arena, "select id from tracks where id = any($1::bigint[]) and artist_id = $2 and enrich_state <> 'fixed'", .{ old, id });
        const ids = try arena.alloc(i64, tracks.len);
        for (tracks, ids) |track, *out| out.* = track.id;
        try storeGenres(conn, .artists, &.{id}, genres);
        try storeGenres(conn, .tracks, ids, genres);
    }
    try conn.commit();
    return .{ .done = id };
}

/// Replaces the genres of `ids`, the first one weighing most.
fn storeGenres(conn: *pg.Conn, comptime kind: Kind, ids: []const i64, genres: []const []const u8) !void {
    const table = if (kind == .artists) "artist_genres" else "track_genres";
    const id = if (kind == .artists) "artist_id" else "track_id";
    _ = try conn.exec("insert into genres (name) select distinct lower(n) from unnest($1::text[]) as n on conflict do nothing", .{genres});
    _ = try conn.exec("delete from " ++ table ++ " where " ++ id ++ " = any($1::bigint[])", .{ids});
    _ = try conn.exec("insert into " ++ table ++ " (" ++ id ++ ", genre_id, votes) select i, g.id, cardinality($2::text[]) - n.place::int + 1" ++
        " from unnest($1::bigint[]) as i cross join unnest($2::text[]) with ordinality as n(name, place) join genres g on g.name = lower(n.name) on conflict do nothing", .{ ids, genres });
}

/// Takes the users with a play or love that a change of the item reaches, first in its transaction.
fn holdListeners(conn: *pg.Conn, comptime kind: Kind, id: i64) !void {
    const who = switch (kind) {
        .artists =>
        \\select s.user_id from scrobbles s join tracks t on t.id = s.track_id where t.artist_id = $1
        \\union select user_id from loves where kind = 'artists' and item_id = $1
        \\union select l.user_id from loves l join albums al on al.id = l.item_id where l.kind = 'albums' and al.artist_id = $1
        \\union select l.user_id from loves l join tracks t on t.id = l.item_id where l.kind = 'tracks' and t.artist_id = $1
        ,
        .albums => "select user_id from scrobbles where album_id = $1 union select user_id from now_playing where album_id = $1 union select user_id from loves where kind = 'albums' and item_id = $1",
        .tracks => "select user_id from scrobbles where track_id = $1 union select user_id from now_playing where track_id = $1 union select user_id from covers where track_id = $1" ++
            " union select user_id from loves where kind = 'tracks' and item_id = $1",
    };
    _ = try conn.exec(taste.holding(who) ++ "update users u set taste_dirty = true, corrections_version = u.corrections_version + 1 from held where u.id = held.id", .{id});
}

/// Changes an album or a track.
pub fn editTitle(conn: *pg.Conn, arena: Allocator, comptime kind: Kind, id: i64, changes: Changes) !Outcome {
    const table = @tagName(kind);
    try conn.begin();
    errdefer db.rollback(conn);
    // Joining artists takes the same rows in another order.
    try corrections.lockRules(conn);
    if (changes.genres != null) try holdListeners(conn, kind, id);
    const Item = struct { artist_id: i64, same: bool };
    const item = try db.one(Item, conn, arena, "select artist_id, $2::text is null or title_key = text_key($2::text) from " ++ table ++ " where id = $1 for update", .{ id, changes.name }) orelse {
        try conn.rollback();
        return .missing;
    };
    if (!item.same) {
        const Taken = struct { taken: bool };
        const other = (try db.one(Taken, conn, arena, "select exists(select 1 from " ++ table ++ " where artist_id = $1 and title_key = text_key($2))" ++
            " or exists(select 1 from title_aliases where kind = '" ++ table ++ "' and artist_id = $1 and title_key = text_key($2) and item_id <> $3)", .{ item.artist_id, changes.name.?, id })).?;
        if (other.taken) {
            try conn.rollback();
            return .taken;
        }
        // Going back to an old title.
        _ = try conn.exec("delete from title_aliases where kind = '" ++ table ++ "' and artist_id = $1 and title_key = text_key($2)", .{ item.artist_id, changes.name.? });
        try keepTitle(conn, kind, id, id);
    }
    _ = try conn.exec("update " ++ table ++
        \\ set title = coalesce($2::text, title), title_key = coalesce(text_key($2::text), title_key),
        \\  mbid = case when $3::text is null then mbid else nullif($3::text, '')::uuid end,
        \\  release_year = case when $4::int is null then release_year else nullif($4::int, 0) end,
    ++ (if (kind == .albums) " fixed = true where id = $1 and $5::int is null" else " duration_ms = case when $5::int is null then duration_ms else nullif($5::int, 0) end, enrich_state = 'fixed', enrich_attempts = 0 where id = $1"), .{ id, changes.name, changes.mbid, changes.release_year, changes.duration_ms });
    if (kind == .tracks) if (changes.genres) |genres| try storeGenres(conn, .tracks, &.{id}, genres);
    try conn.commit();
    return .{ .done = id };
}

/// The title that `id` has now leads to `to` from here on.
fn keepTitle(conn: *pg.Conn, comptime kind: Kind, id: i64, to: i64) !void {
    const table = @tagName(kind);
    _ = try conn.exec("insert into title_aliases (kind, artist_id, title_key, title, item_id) select '" ++ table ++ "', artist_id, title_key, title, $2 from " ++ table ++ " where id = $1" ++
        " on conflict (kind, artist_id, title_key) do update set title = excluded.title, item_id = excluded.item_id", .{ id, to });
}

pub fn mergeArtist(conn: *pg.Conn, arena: Allocator, asked_from: i64, asked_into: i64) !Outcome {
    const from = try catalog.followArtist(conn, asked_from);
    const into = try catalog.followArtist(conn, asked_into);
    if (from == into) return .same;
    const right = try db.one(Name, conn, arena, "select name from artists where id = $1", .{into}) orelse return .missing;
    return .{ .done = try redirects.merge(conn, arena, from, right.name) orelse return .missing };
}

/// Makes one album or track part of another one of its artist: plays, loves, covers and playlists.
pub fn mergeTitle(conn: *pg.Conn, arena: Allocator, comptime kind: Kind, from: i64, into: i64) !Outcome {
    if (from == into) return .same;
    const table = @tagName(kind);
    const ids: corrections.Moves = .{ .old = &.{from}, .new = &.{into} };
    try conn.begin();
    errdefer db.rollback(conn);
    try corrections.lockRules(conn);
    // The users first, as in every write.
    try holdListeners(conn, kind, from);
    const Item = struct { artist_id: i64 };
    const items = try db.all(Item, conn, arena, "select artist_id from " ++ table ++ " where id = any($1::bigint[]) order by id", .{@as([]const i64, &.{ from, into })});
    if (items.len != 2 or items[0].artist_id != items[1].artist_id) {
        try conn.rollback();
        return if (items.len != 2) .missing else .other_artist;
    }
    // Then the artist and the titles, in the order in which a play takes them. Nothing else changes a title meanwhile.
    // shortcut: a play that found the old id just before this fails once and is sent again; name it anew if players start to lose plays.
    _ = try conn.exec("select 1 from artists where id = $1 for update", .{items[0].artist_id});
    _ = try conn.exec("select 1 from " ++ table ++ " where id = any($1::bigint[]) order by id for update", .{@as([]const i64, &.{ from, into })});
    try corrections.move(conn, .everyone, null, kind, ids);
    try redirects.moveSet(conn, kind, ids);
    try keepTitle(conn, kind, from, into);
    _ = try conn.exec("delete from " ++ table ++ " where id = $1", .{from});
    try conn.commit();
    if (kind == .tracks) try redirects.dropRecommendations(conn, &.{}, ids.old);
    return .{ .done = into };
}

/// Lookups may change it again, and the next one comes soon.
pub fn lookUp(conn: *pg.Conn, comptime kind: Kind, asked_id: i64) !bool {
    const id = if (kind == .artists) try catalog.followArtist(conn, asked_id) else asked_id;
    // An artist without an id of MusicBrainz waits for a track to give it one.
    const state = if (kind == .artists) "case when mbid is null then 'waiting' else 'pending' end" else "'pending'";
    return try conn.exec("update " ++ @tagName(kind) ++ " set enrich_state = " ++ state ++ ", enrich_after = now(), enrich_attempts = 0 where id = $1", .{id}) == 1;
}
