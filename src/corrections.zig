//! The only writer of corrections: names a user wants replaced in everything they play.
//!
//! The rules of a user stay in a form where one pass gives the final name: no rule leads to a name
//! that another rule replaces, and album and track rules use artist names that no artist rule
//! replaces. What is stored for the user is always what that pass gives, for old plays and new ones.
const std = @import("std");
const pg = @import("pg");

const log = std.log.scoped(.corrections);
const App = @import("app.zig").App;
const catalog = @import("catalog.zig");
const db = @import("db/db.zig");
const Submission = @import("scrobbles.zig").Submission;

const Allocator = std.mem.Allocator;
const Kind = catalog.Kind;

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

/// The user's rules at one moment. Names corrected with them may be stored only while `lock` agrees.
pub const State = struct { version: i32, any: bool };

pub fn load(conn: *pg.Conn, arena: Allocator, user_id: i64) !State {
    return try db.one(State, conn, arena, "select corrections_version, exists(select 1 from corrections where user_id = $1) from users where id = $1", .{user_id}) orelse error.UserDeleted;
}

/// Takes the user's row for a write to their history, first in its transaction: this orders it
/// against other writes and the taste refresh. `artists` are those of what is about to be stored.
/// False when the rules changed since `load`, or one of the artists became another name of one.
pub fn lock(conn: *pg.Conn, user_id: i64, state: State, artists: []const i64) !bool {
    return try conn.exec("update users set taste_dirty = true where id = $1 and corrections_version = $2", .{ user_id, state.version }) == 1 and
        try holdArtists(conn, artists);
}

/// Keeps `artists` from being joined to others until the transaction ends. Comes after the user's
/// row. False when one was joined already, so its tracks and albums may be gone.
pub fn holdArtists(conn: *pg.Conn, artists: []const i64) !bool {
    // Only `redirects.join` takes a lock that this one meets.
    return try isTrue(conn, "select coalesce(bool_and(redirect_id is null), true) from (select redirect_id from artists where id = any($1::bigint[]) order by id for key share) held", .{artists});
}

/// `holdArtists` for the artist of one item. False also when the item is gone.
pub fn holdItem(conn: *pg.Conn, kind: Kind, id: i64) !bool {
    return switch (kind) {
        .artists => isTrue(conn, "select redirect_id is null from artists where id = $1 for key share", .{id}),
        inline .albums, .tracks => |known| try isTrue(conn, "select a.redirect_id is null from " ++ @tagName(known) ++ " x join artists a on a.id = x.artist_id where x.id = $1 for key share of a", .{id}) and
            // On its own, to see what a merge that held the artist has committed.
            try conn.exec("select 1 from " ++ @tagName(known) ++ " where id = $1", .{id}) == 1,
    };
}

fn isTrue(conn: *pg.Conn, sql: []const u8, args: anytype) !bool {
    var row = try conn.row(sql, args) orelse return false;
    const value = try row.get(bool, 0);
    try row.deinit();
    return value;
}

/// Makes this user's corrections and a write that keeps losing to them take turns. Two numbers, so
/// it never meets the locks of the worker.
const turn = "(72180, hashint8($1::bigint))";

/// Runs `attempt`, which gives null when the rules changed under it. New rules then wait for a second
/// run, or a steady stream of them could hold up a large batch forever.
pub fn retry(comptime T: type, conn: *pg.Conn, user_id: i64, comptime attempt: anytype, args: anytype) !T {
    if (try @call(.auto, attempt, args)) |result| return result;
    _ = try conn.exec("select pg_advisory_lock_shared(72181)", .{});
    defer _ = conn.exec("select pg_advisory_unlock_shared(72181)", .{}) catch |err| log.warn("unlock failed: {t}", .{err});
    _ = try conn.exec("select pg_advisory_lock_shared" ++ turn, .{user_id});
    // The pool keeps the session open, so the lock must be given back explicitly.
    defer _ = conn.exec("select pg_advisory_unlock_shared" ++ turn, .{user_id}) catch |err| log.warn("unlock failed: {t}", .{err});
    return try @call(.auto, attempt, args) orelse error.UserDeleted;
}

/// Keeps everyone's rules as they are while artists are joined or split, and waits for the writes
/// having their turn. Other writes go on. First in its transaction.
pub fn lockRules(conn: *pg.Conn) !void {
    _ = try conn.exec("select pg_advisory_xact_lock(72181)", .{});
}

/// The item that `id` stands for under the user's rules, or null when there is none. Rules cannot
/// change while the caller's transaction has the user's row, which it must take first.
pub fn current(conn: *pg.Conn, arena: Allocator, user_id: i64, kind: Kind, id: i64) !?i64 {
    const Item = struct { id: i64, artist: []const u8, title: []const u8 };
    const name = switch (kind) {
        .artists => try db.one(Item, conn, arena, "select a.id, a.name, '' from artists x join artists a on a.id = coalesce(x.redirect_id, x.id) where x.id = $1", .{id}),
        inline .albums, .tracks => |known| try db.one(Item, conn, arena, "select x.id, a.name, x.title from " ++ @tagName(known) ++ " x join artists a on a.id = x.artist_id where x.id = $1", .{id}),
    } orelse return null;
    const rules = try load(conn, arena, user_id);
    const album = kind == .albums;
    const out = try apply(conn, arena, user_id, rules, .{
        .artist = name.artist,
        .title = if (album) "" else name.title,
        .album = if (album) name.title else null,
        .listened_at = 0,
    });
    const artist = if (album) out.album_artist orelse out.artist else out.artist;
    const title = if (album) out.album.? else out.title;
    var found = if (rules.any) try catalog.resolveItem(conn, kind, artist, title) else name.id;
    // Its artist was joined to another meanwhile. The same names lead there now.
    while (!try holdItem(conn, kind, found)) found = try catalog.resolveItem(conn, kind, artist, title);
    return found;
}

/// The play under the names its user wants. An album keeps its artist when only the track changes.
pub fn apply(conn: *pg.Conn, arena: Allocator, user_id: i64, state: State, item: Submission) !Submission {
    if (!state.any) return item;
    const Names = struct { artist: []const u8, title: []const u8, album: ?[]const u8, album_artist: ?[]const u8 };
    const names = (try db.one(Names, conn, arena, "with n as (select coalesce(" ++ artistRule("text_key(artist_name($2::text))") ++ ", artist_name($2::text)) as artist," ++
        " coalesce(" ++ artistRule("text_key(artist_name($5::text))") ++ ", artist_name($5::text)) as album_artist)" ++
        " select coalesce(t.to_artist, n.artist), coalesce(t.to_title, $3::text), coalesce(al.to_title, $4::text), coalesce(al.to_artist, n.album_artist, n.artist)" ++
        " from n left join corrections t on " ++ titleRule("t", "tracks", "n.artist", "text_key($3::text)") ++
        " left join corrections al on " ++ titleRule("al", "albums", "coalesce(n.album_artist, n.artist)", "text_key($4::text)"), .{ user_id, item.artist, item.title, item.album, item.album_artist })).?;
    var out = item;
    out.artist = names.artist;
    out.title = names.title;
    out.album = names.album;
    out.album_artist = names.album_artist;
    // It identified the track by its old name.
    if (!std.mem.eql(u8, item.artist, out.artist) or !std.mem.eql(u8, item.title, out.title)) out.recording_mbid = null;
    return out;
}

/// What the user calls an artist, or null when no rule replaces the name.
inline fn artistRule(comptime key: []const u8) []const u8 {
    return "(select to_artist from corrections where user_id = $1 and kind = 'artists' and text_key(from_artist) = " ++ key ++ " and text_key(from_title) = '')";
}

inline fn titleRule(comptime rule: []const u8, comptime kind: []const u8, comptime artist: []const u8, comptime title_key: []const u8) []const u8 {
    return rule ++ ".user_id = $1 and " ++ rule ++ ".kind = '" ++ kind ++ "' and text_key(" ++ rule ++ ".from_artist) = text_key(" ++ artist ++ ") and text_key(" ++ rule ++ ".from_title) = " ++ title_key;
}

pub const Outcome = union(enum) { added: i64, same_name, full };

/// Replaces `from` with `to` in the user's past plays, loves and covers, and in every play to come.
/// Both names passed `clean`.
pub fn add(app: *App, arena: Allocator, user_id: i64, kind: Kind, from: Name, to: Name) !Outcome {
    const conn = try app.pool.acquire();
    defer app.pool.release(conn);
    const outcome = try store(conn, arena, user_id, kind, from, to, @intCast(app.values().corrections_per_user));
    // The rule counts for new plays from here on. This is repeated by the next correction if cut short.
    if (outcome == .added) try fixPast(conn, arena, user_id);
    return outcome;
}

fn store(conn: *pg.Conn, arena: Allocator, user_id: i64, kind: Kind, sent_from: Name, sent_to: Name, most: i32) !Outcome {
    try conn.begin();
    errdefer db.rollback(conn);
    // Joining artists rewrites rules too.
    _ = try conn.exec("select pg_advisory_xact_lock_shared(72181)", .{});
    // Before the user's row, which a write holding its turn still needs.
    _ = try conn.exec("select pg_advisory_xact_lock" ++ turn, .{user_id});
    _ = try conn.exec("update users set corrections_version = corrections_version + 1 where id = $1", .{user_id});
    const Right = struct { from: []const u8, to: []const u8 };
    const right = (try db.one(Right, conn, arena, "select artist_name($1), artist_name($2)", .{ sent_from.artist, sent_to.artist })).?;
    const from: Name = .{ .artist = right.from, .title = sent_from.title };
    const to: Name = .{ .artist = right.to, .title = sent_to.title };
    const Artists = struct { from: []const u8, to: []const u8, same: bool };
    const artists = if (kind == .artists)
        // The new name may have been replaced before, unless by this very artist.
        (try db.one(Artists, conn, arena, "select $2::text, case when text_key(r.name) <> text_key($2::text) then r.name else $3::text end, text_key($2::text) = text_key($3::text)" ++
            " from (select " ++ artistRule("text_key($3::text)") ++ " as name) r", .{ user_id, from.artist, to.artist })).?
    else
        (try db.one(Artists, conn, arena, "with n as (select coalesce(" ++ artistRule("text_key($2::text)") ++ ", $2::text) as old, coalesce(" ++ artistRule("text_key($3::text)") ++ ", $3::text) as new)" ++
            " select old, new, text_key(old) = text_key(new) and text_key($4::text) = text_key($5::text) from n", .{ user_id, from.artist, to.artist, from.title, to.title })).?;
    if (artists.same) {
        try conn.rollback();
        return .same_name;
    }

    // Going back takes the older rule's place. Any other rule for the new name still counts.
    _ = try conn.exec("delete from corrections where user_id = $1 and kind = $2 and text_key(from_artist) = text_key($3) and text_key(from_title) = text_key($4)" ++
        " and text_key(to_artist) = text_key($5) and text_key(to_title) = text_key($6)", .{ user_id, @tagName(kind), artists.to, to.title, artists.from, from.title });
    const Row = struct { id: i64 };
    const row = try db.one(Row, conn, arena,
        \\insert into corrections (user_id, kind, from_artist, from_title, to_artist, to_title)
        \\select $1, $2, $3, $4, $5, $6 where (select count(*) from corrections where user_id = $1) < $7::int
        \\  or exists(select 1 from corrections where user_id = $1 and kind = $2 and text_key(from_artist) = text_key($3) and text_key(from_title) = text_key($4))
        \\on conflict (user_id, kind, text_key(from_artist), text_key(from_title))
        \\do update set to_artist = excluded.to_artist, to_title = excluded.to_title returning id
    , .{ user_id, @tagName(kind), artists.from, from.title, artists.to, to.title, most }) orelse {
        try conn.rollback();
        return .full;
    };
    if (kind == .artists) try renameInTitles(conn, user_id, artists.from, artists.to);
    try unchain(conn, user_id);
    try conn.commit();
    return .{ .added = row.id };
}

/// Forgets one rule. What it renamed keeps its name. False when the user has no such rule.
pub fn remove(conn: *pg.Conn, user_id: i64, id: i64) !bool {
    try conn.begin();
    errdefer db.rollback(conn);
    // As in `store`: a play that read this rule already is named again.
    _ = try conn.exec("select pg_advisory_xact_lock" ++ turn, .{user_id});
    _ = try conn.exec("update users set corrections_version = corrections_version + 1 where id = $1", .{user_id});
    if (try conn.exec("delete from corrections where id = $1 and user_id = $2", .{ id, user_id }) != 1) {
        try conn.rollback();
        return false;
    }
    try conn.commit();
    return true;
}

/// Album and track rules use the name that an artist rule gives.
fn renameInTitles(conn: *pg.Conn, user_id: i64, from: []const u8, to: []const u8) !void {
    // Where both artists have a rule for the same title, the one of the right artist stays.
    _ = try conn.exec(
        \\delete from corrections r where user_id = $1 and kind <> 'artists' and text_key(from_artist) = text_key($2)
        \\and exists(select 1 from corrections o where o.user_id = $1 and o.kind = r.kind and text_key(o.from_artist) = text_key($3) and text_key(o.from_title) = text_key(r.from_title))
    , .{ user_id, from, to });
    _ = try conn.exec("update corrections set from_artist = $3 where user_id = $1 and kind <> 'artists' and text_key(from_artist) = text_key($2)", .{ user_id, from, to });
    _ = try conn.exec("update corrections set to_artist = $3 where user_id = $1 and kind <> 'artists' and text_key(to_artist) = text_key($2)", .{ user_id, from, to });
}

fn unchain(conn: *pg.Conn, user_id: i64) !void {
    const next = "r.user_id = $1 and s.user_id = $1 and r.kind = s.kind and text_key(s.from_artist) = text_key(r.to_artist) and text_key(s.from_title) = text_key(r.to_title)";
    // Each round halves the longest chain. What is left after ten goes in a circle.
    for (0..10) |_| {
        const unchanged = "r.user_id = $1 and text_key(r.from_artist) = text_key(r.to_artist) and text_key(r.from_title) = text_key(r.to_title)";
        _ = try conn.exec("delete from corrections r where " ++ unchanged, .{user_id});
        if (try conn.exec("update corrections r set to_artist = s.to_artist, to_title = s.to_title from corrections s where " ++ next, .{user_id}) == 0) break;
    } else {
        _ = try conn.exec("delete from corrections r using corrections s where " ++ next, .{user_id});
    }
}

/// Brings the user's rules in line after the artist `from` became another name of `to` for everyone.
pub fn artistJoined(conn: *pg.Conn, arena: Allocator, user_id: i64, from: []const u8, to: []const u8) !void {
    // Where both have a rule, the one of the right name stays.
    _ = try conn.exec("delete from corrections where user_id = $1 and kind = 'artists' and text_key(from_artist) = text_key($2)" ++
        " and exists(select 1 from corrections where user_id = $1 and kind = 'artists' and text_key(from_artist) = text_key($3))", .{ user_id, from, to });
    _ = try conn.exec("update corrections set from_artist = $3 where user_id = $1 and kind = 'artists' and text_key(from_artist) = text_key($2)", .{ user_id, from, to });
    _ = try conn.exec("update corrections set to_artist = $3 where user_id = $1 and kind = 'artists' and text_key(to_artist) = text_key($2)", .{ user_id, from, to });
    try renameInTitles(conn, user_id, from, to);
    try unchain(conn, user_id);
    const Rule = struct { to: []const u8 };
    if (try db.one(Rule, conn, arena, "select to_artist from corrections where user_id = $1 and kind = 'artists' and text_key(from_artist) = text_key($2)", .{ user_id, to })) |rule| {
        try renameInTitles(conn, user_id, to, rule.to);
        try unchain(conn, user_id);
    }
}

/// Ids to replace, and what with.
pub const Moves = struct { old: []const i64, new: []const i64 };
const moves = "unnest($2::bigint[], $3::bigint[]) as m(old, new)";

/// Moves everything of the user that a rule renames. Nothing is left for a second run.
pub fn fixPast(conn: *pg.Conn, arena: Allocator, user_id: i64) !void {
    // Catalog rows come first and outside the transaction, as for scrobbles.
    inline for (.{ Kind.tracks, Kind.albums }) |kind| try createRenamed(conn, user_id, kind);
    _ = try conn.exec("insert into artists (name, name_key) select distinct on (text_key(name)) name, text_key(name) from (" ++ loved_artists ++ ") x order by text_key(name) on conflict do nothing", .{user_id});

    try conn.begin();
    errdefer db.rollback(conn);
    // Joining artists moves the same plays.
    _ = try conn.exec("select pg_advisory_xact_lock_shared(72181)", .{});
    _ = try conn.exec("update users set taste_dirty = true where id = $1", .{user_id});
    const tracks = try findMoves(conn, arena, renamedTo(.tracks), .{user_id});
    const albums = try findMoves(conn, arena, renamedTo(.albums), .{user_id});
    const artists = try findMoves(conn, arena, "select x.old, a.id from (" ++ loved_artists ++ ") x join artists a on a.name_key = text_key(x.name)", .{user_id});

    try move(conn, .one, user_id, .tracks, tracks);
    try move(conn, .one, user_id, .albums, albums);
    try move(conn, .one, user_id, .artists, artists);
    try conn.commit();
}

const Whose = enum { one, everyone };

/// Puts the new ids in place of the old ones, in what `user_id` has or, without it, in what everyone has.
pub fn move(conn: *pg.Conn, comptime whose: Whose, user_id: ?i64, comptime kind: Kind, ids: Moves) !void {
    if (ids.old.len == 0) return;
    const args = .{ user_id, ids.old, ids.new };
    const table = @tagName(kind);
    if (kind == .tracks) {
        // A play that exists under several of these names counts once, with the album if any has it.
        const same = "(select s.id, s.album_id, first_value(s.id) over same as kept, row_number() over same as n from scrobbles s left join " ++ moves ++ " on m.old = s.track_id" ++
            " where " ++ of(whose, "s") ++ " and s.track_id = any($2::bigint[] || $3::bigint[])" ++
            " window same as (partition by s.user_id, coalesce(m.new, s.track_id), s.listened_at order by m.new nulls first, s.id))";
        _ = try conn.exec("update scrobbles s set album_id = x.album_id from (select distinct on (kept) kept, album_id from " ++ same ++ " y where n > 1 and album_id is not null order by kept, n) x" ++
            " where s.id = x.kept and s.album_id is null", args);
        _ = try conn.exec("delete from scrobbles where id in (select id from " ++ same ++ " x where n > 1)", args);
        _ = try conn.exec("delete from covers where (user_id, track_id) in (select user_id, track_id from (" ++
            "select c.user_id, c.track_id, row_number() over (partition by c.user_id, coalesce(m.new, c.track_id) order by m.new nulls first, c.track_id) as n" ++
            " from covers c left join " ++ moves ++ " on m.old = c.track_id where " ++ of(whose, "c") ++ " and c.track_id = any($2::bigint[] || $3::bigint[])) ranked where n > 1)", args);
        _ = try conn.exec("update covers c set track_id = m.new from " ++ moves ++ " where " ++ of(whose, "c") ++ " and c.track_id = m.old", args);
    }
    // A playlist is not one user's history, so only a change for everyone reaches it.
    if (kind == .tracks and whose == .everyone) {
        const names = .{ ids.old, ids.new };
        const joined = "unnest($1::bigint[], $2::bigint[]) as m(old, new)";
        _ = try conn.exec("select 1 from playlists where id in (select playlist_id from playlist_tracks where track_id = any($1::bigint[])) and $2::bigint[] is not null order by id for update", names);
        // A track that is there under several names keeps the first place.
        _ = try conn.exec("delete from playlist_tracks p using (select x.playlist_id, x.track_id, row_number() over (partition by x.playlist_id, coalesce(m.new, x.track_id) order by x.position, x.track_id) as n" ++
            " from playlist_tracks x left join " ++ joined ++ " on m.old = x.track_id where x.track_id = any($1::bigint[] || $2::bigint[])) twice" ++
            " where p.playlist_id = twice.playlist_id and p.track_id = twice.track_id and twice.n > 1", names);
        _ = try conn.exec("update playlist_tracks p set track_id = m.new from " ++ joined ++ " where p.track_id = m.old", names);
    }
    if (kind != .artists) {
        const id = if (kind == .tracks) "track_id" else "album_id";
        inline for (.{ "scrobbles", "now_playing" }) |place| {
            _ = try conn.exec("update " ++ place ++ " p set " ++ id ++ " = m.new from " ++ moves ++ " where " ++ of(whose, "p") ++ " and p." ++ id ++ " = m.old", args);
        }
    }
    _ = try conn.exec("with gone as (delete from loves l using " ++ moves ++ " where " ++ of(whose, "l") ++ " and l.kind = '" ++ table ++ "' and l.item_id = m.old returning l.user_id, m.new, l.loved_at)" ++
        " insert into loves (user_id, kind, item_id, loved_at) select user_id, '" ++ table ++ "', new, min(loved_at) from gone group by user_id, new" ++
        " on conflict (user_id, kind, item_id) do update set loved_at = least(loves.loved_at, excluded.loved_at)", args);
}

inline fn of(comptime whose: Whose, comptime row: []const u8) []const u8 {
    return if (whose == .one) row ++ ".user_id = $1" else "$1::bigint is null";
}

/// `sql` gives the old and the new id of each.
pub fn findMoves(conn: *pg.Conn, arena: Allocator, sql: []const u8, args: anytype) !Moves {
    const Move = struct { old: i64, new: i64 };
    const rows = try db.all(Move, conn, arena, sql, args);
    const old = try arena.alloc(i64, rows.len);
    const new = try arena.alloc(i64, rows.len);
    for (rows, old, new) |row, *o, *n| {
        o.* = row.old;
        n.* = row.new;
    }
    return .{ .old = old, .new = new };
}

/// `(old, name)` of the loved artists of `$1` that a rule replaces.
const loved_artists = "select a.id as old, c.to_artist as name from loves l join artists a on a.id = l.item_id" ++
    " join corrections c on c.user_id = $1 and c.kind = 'artists' and text_key(c.from_artist) = a.name_key where l.user_id = $1 and l.kind = 'artists'";

/// `(old, artist, title)` of everything of `$1` that a rule renames; the same pass as `apply`.
inline fn renamed(comptime kind: Kind) []const u8 {
    const table = @tagName(kind);
    const id = if (kind == .albums) "album_id" else "track_id";
    const covers = if (kind == .tracks) " or exists(select 1 from covers where user_id = $1 and track_id = x.id)" else "";
    return "select i.id as old, coalesce(r.to_artist, i.artist) as artist, coalesce(r.to_title, i.title) as title from (" ++
        // Only the artists of the rules can change. They are few, so this starts there and not at the history.
        "select x.id, x.title, x.title_key, a.name_key, coalesce(" ++ artistRule("a.name_key") ++ ", a.name) as artist" ++
        " from (select distinct text_key(from_artist) as name_key from corrections where user_id = $1) c" ++
        " join artists a using (name_key) join " ++ table ++ " x on x.artist_id = a.id" ++
        " where exists(select 1 from scrobbles where user_id = $1 and " ++ id ++ " = x.id)" ++
        " or exists(select 1 from now_playing where user_id = $1 and " ++ id ++ " = x.id)" ++
        " or exists(select 1 from loves where user_id = $1 and kind = '" ++ table ++ "' and item_id = x.id)" ++ covers ++ ") i" ++
        " left join corrections r on " ++ titleRule("r", table, "i.artist", "i.title_key") ++
        " where text_key(coalesce(r.to_artist, i.artist)) <> i.name_key or text_key(coalesce(r.to_title, i.title)) <> i.title_key";
}

/// The old and the new id of everything that a rule renames. A title that an admin has changed leads
/// to what it became, which may be the very item.
inline fn renamedTo(comptime kind: Kind) []const u8 {
    const table = @tagName(kind);
    return "select x.old, n.id from (" ++ renamed(kind) ++ ") x join artists a on a.name_key = text_key(x.artist) join lateral (" ++
        "select id from (select id, 0 as rank from " ++ table ++ " where artist_id = a.id and title_key = text_key(x.title)" ++
        " union all select item_id, 1 from title_aliases where kind = '" ++ table ++ "' and artist_id = a.id and title_key = text_key(x.title)) y order by rank limit 1) n on n.id <> x.old";
}

/// Sorted, so two of these at once cannot deadlock.
fn createRenamed(conn: *pg.Conn, user_id: i64, comptime kind: Kind) !void {
    _ = try conn.exec("insert into artists (name, name_key) select distinct on (text_key(artist)) artist, text_key(artist) from (" ++ renamed(kind) ++ ") x order by text_key(artist) on conflict do nothing", .{user_id});
    _ = try conn.exec("insert into " ++ @tagName(kind) ++ " (artist_id, title, title_key) select distinct on (a.id, text_key(x.title)) a.id, x.title, text_key(x.title) from (" ++ renamed(kind) ++
        ") x join artists a on a.name_key = text_key(x.artist)" ++
        " where not exists (select 1 from title_aliases where kind = '" ++ @tagName(kind) ++ "' and artist_id = a.id and title_key = text_key(x.title)) order by a.id, text_key(x.title) on conflict do nothing", .{user_id});
}
