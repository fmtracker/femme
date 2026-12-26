//! Joins an artist that is here under several names, for everyone.
const std = @import("std");
const pg = @import("pg");
const catalog = @import("catalog.zig");
const corrections = @import("corrections.zig");
const db = @import("db/db.zig");
const taste = @import("taste.zig");

const log = std.log.scoped(.redirects);
const Allocator = std.mem.Allocator;

/// Redirects every artist with this MusicBrainz id to the one called `name`, the name MusicBrainz
/// uses. An id alone is not enough, since it comes from matching one track: the other name must be
/// one of `aliases` or `name` too, apart from punctuation. `split` takes them apart again.
pub fn join(conn: *pg.Conn, arena: Allocator, mbid: []const u8, name: []const u8, aliases: []const []const u8) !void {
    const right = catalog.cleanText(name) orelse return;
    const Artist = struct { id: i64, name: []const u8 };
    const known = "select id, name from artists where mbid = $1 and redirect_id is null and not kept_apart" ++
        " and match_key(name) in (select match_key(n) from unnest($2::text || $3::text[]) as n)";
    if ((try db.all(Artist, conn, arena, known, .{ mbid, right, aliases })).len < 2) return settle(conn, arena, right);

    try conn.begin();
    errdefer db.rollback(conn);
    try corrections.lockRules(conn);
    var old: std.ArrayList(i64) = .empty;
    var names: std.ArrayList([]const u8) = .empty;
    for (try db.all(Artist, conn, arena, known ++ " and name_key <> text_key($2::text)", .{ mbid, right, aliases })) |artist| {
        try old.append(arena, artist.id);
        try names.append(arena, artist.name);
    }
    // A rule for the right name counts for these plays from now on.
    const named = try std.mem.concat(arena, []const u8, &.{ names.items, &.{right} });

    // The users first, as every write takes them: all who have anything of these artists or a rule
    // for them. A write of theirs that read its rules already starts over, as after a correction.
    _ = try conn.exec(taste.holding(
        \\select s.user_id from scrobbles s join tracks t on t.id = s.track_id where t.artist_id = any($1::bigint[])
        \\union select s.user_id from scrobbles s join albums al on al.id = s.album_id where al.artist_id = any($1::bigint[])
        \\union select p.user_id from now_playing p join tracks t on t.id = p.track_id where t.artist_id = any($1::bigint[])
        \\union select p.user_id from now_playing p join albums al on al.id = p.album_id where al.artist_id = any($1::bigint[])
        \\union select c.user_id from covers c join tracks t on t.id = c.track_id where t.artist_id = any($1::bigint[])
        \\union select user_id from loves where kind = 'artists' and item_id = any($1::bigint[])
        \\union select l.user_id from loves l join albums al on al.id = l.item_id where l.kind = 'albums' and al.artist_id = any($1::bigint[])
        \\union select l.user_id from loves l join tracks t on t.id = l.item_id where l.kind = 'tracks' and t.artist_id = any($1::bigint[])
        \\union
    ++ " " ++ ruled) ++ "update users u set taste_dirty = true, corrections_version = u.corrections_version + 1 from held where u.id = held.id", .{ old.items, named });
    // It may be here under its other names only.
    _ = try conn.exec("insert into artists (name, name_key, mbid, enrich_state) values ($1, text_key($1), $2, 'pending') on conflict do nothing", .{ right, mbid });
    // Another artist can have the name. Then nothing is joined.
    const to = try db.one(Artist, conn, arena, "select id, name from artists where name_key = text_key($1) and mbid = $2 and redirect_id is null and not kept_apart", .{ right, mbid }) orelse return conn.rollback();
    // Then the artists: what anyone else plays by them waits, and is named again.
    _ = try conn.exec("select 1 from artists where id = any($1::bigint[]) order by id for update", .{old.items});

    // Looked up again if this is cut short after the commit.
    _ = try conn.exec("update artists set enrich_state = 'pending', enrich_after = now() where id = $1", .{to.id});
    _ = try conn.exec("update artists set redirect_id = $1, enrich_state = 'done' where id = any($2::bigint[]) or redirect_id = any($2::bigint[])", .{ to.id, old.items });
    var gone_tracks: []const i64 = &.{};
    inline for (.{ catalog.Kind.tracks, catalog.Kind.albums }) |kind| {
        const table = @tagName(kind);
        // What came from an artist joined earlier is recorded under that one already.
        _ = try conn.exec("insert into joined_plays (scrobble_id, kind, artist_id, title) select s.id, '" ++ table ++ "', x.artist_id, x.title from scrobbles s join " ++ table ++ " x on x.id = s." ++
            (if (kind == .tracks) "track_id" else "album_id") ++ " where x.artist_id = any($1::bigint[]) on conflict do nothing", .{old.items});
        _ = try conn.exec("insert into joined_loves (user_id, artist_id, kind, title, loved_at) select l.user_id, x.artist_id, l.kind, x.title, l.loved_at" ++
            " from loves l join " ++ table ++ " x on x.id = l.item_id where l.kind = '" ++ table ++ "' and x.artist_id = any($1::bigint[]) on conflict do nothing", .{old.items});
        // Both artists can have the title. The older row of the right one stays.
        const twice = try corrections.findMoves(conn, arena, "select id, kept from (select id, first_value(id) over (partition by title_key order by artist_id = $1 desc, id) as kept" ++
            " from " ++ table ++ " where artist_id = $1 or artist_id = any($2::bigint[])) x where id <> kept", .{ to.id, old.items });
        try corrections.move(conn, .everyone, null, kind, twice);
        if (kind == .tracks) gone_tracks = twice.old;
        _ = try conn.exec("delete from " ++ table ++ " where id = any($1::bigint[])", .{twice.old});
        _ = try conn.exec("update " ++ table ++ " set artist_id = $1 where artist_id = any($2::bigint[])", .{ to.id, old.items });
    }
    // The right name may find what the other did not.
    _ = try conn.exec("update tracks set enrich_after = now() where artist_id = $1 and enrich_state = 'no_match'", .{to.id});
    _ = try conn.exec("insert into joined_loves (user_id, artist_id, kind, title, loved_at) select user_id, item_id, kind, '', loved_at from loves where kind = 'artists' and item_id = any($1::bigint[]) on conflict do nothing", .{old.items});
    const new = try arena.alloc(i64, old.items.len);
    @memset(new, to.id);
    try corrections.move(conn, .everyone, null, .artists, .{ .old = old.items, .new = new });
    _ = try conn.exec("delete from user_artist_taste where artist_id = any($1::bigint[])", .{old.items});
    _ = try conn.exec("delete from artist_genres where artist_id = any($1::bigint[])", .{old.items});

    const User = struct { id: i64 };
    const users = try db.all(User, conn, arena, "select distinct user_id from (" ++ ruled ++ ") r where $1::bigint[] is not null", .{ old.items, named });
    for (users) |user| for (names.items) |from| try corrections.artistJoined(conn, arena, user.id, from, to.name);
    try conn.commit();
    log.info("joined {d} other names of artist {d}", .{ old.items.len, to.id });
    try dropRecommendations(conn, old.items, gone_tracks);
    try settle(conn, arena, to.name);
}

/// On its own, since these can be anyone's: a user who turns private deletes some of the same.
fn dropRecommendations(conn: *pg.Conn, artists: []const i64, tracks: []const i64) !void {
    try conn.begin();
    errdefer db.rollback(conn);
    _ = try conn.exec("select pg_advisory_xact_lock_shared(" ++ taste.privacy_lock ++ ")", .{});
    _ = try conn.exec("delete from recommendations where (kind = 'artists' and item_id = any($1::bigint[])) or (kind = 'tracks' and item_id = any($2::bigint[]))", .{ artists, tracks });
    try conn.commit();
}

/// The users with a rule that names one of the artists `$2`.
const ruled = "select user_id from corrections where text_key(from_artist) in (select text_key(n) from unnest($2::text[]) as n)" ++
    " or text_key(to_artist) in (select text_key(n) from unnest($2::text[]) as n)";

/// Applies the rules of users to the plays that came to the artist `name` by joining. Nothing is
/// left for a second run.
fn settle(conn: *pg.Conn, arena: Allocator, name: []const u8) !void {
    const User = struct { id: i64 };
    const users = try db.all(User, conn, arena, "select distinct c.user_id from artists a join corrections c on text_key(c.from_artist) = a.name_key" ++
        " where a.name_key = text_key($1) and exists(select 1 from artists where redirect_id = a.id)", .{name});
    for (users) |user| try corrections.fixPast(conn, arena, user.id);
}

/// Takes an artist that was joined by mistake apart again, for good. It gets the plays and loves back
/// that it had, under the titles they had. Plays sent since then stay, and so do covers and changed
/// corrections. False when `id` is not another name of an artist.
pub fn split(conn: *pg.Conn, arena: Allocator, id: i64) !bool {
    try conn.begin();
    errdefer db.rollback(conn);
    try corrections.lockRules(conn);
    const Other = struct { id: i64 };
    const other = try db.one(Other, conn, arena, "select redirect_id from artists where id = $1 and redirect_id is not null", .{id}) orelse {
        try conn.rollback();
        return false;
    };
    // Before their plays and loves, as in every write.
    _ = try conn.exec(taste.holding("select s.user_id from joined_plays j join scrobbles s on s.id = j.scrobble_id where j.artist_id = $1 union select user_id from joined_loves where artist_id = $1") ++
        "update users u set taste_dirty = true from held where u.id = held.id", .{id});
    // Looked up again for the genres.
    _ = try conn.exec("update artists set redirect_id = null, kept_apart = true, enrich_state = 'pending', enrich_after = now() where id = $1", .{id});
    inline for (.{ "track", "album" }) |one| {
        const table = one ++ "s";
        _ = try conn.exec("insert into " ++ table ++ " (artist_id, title, title_key) select distinct on (text_key(title)) $1::bigint, title, text_key(title) from (" ++
            "select title from joined_plays where artist_id = $1 and kind = '" ++ table ++ "'" ++
            " union all select title from joined_loves where artist_id = $1 and kind = '" ++ table ++ "') x order by text_key(title) on conflict do nothing", .{id});
        // A user's own rules may have renamed them on arrival.
        const Ruled = struct { user_id: i64, title: []const u8, id: i64 };
        const renamed = try db.all(Ruled, conn, arena, "select distinct s.user_id, j.title, o.id from joined_plays j join scrobbles s on s.id = j.scrobble_id" ++
            " join " ++ table ++ " o on o.artist_id = $2 and o.title_key = text_key(j.title)" ++
            " where j.artist_id = $1 and j.kind = '" ++ table ++ "' and exists(select 1 from corrections where user_id = s.user_id)", .{ id, other.id });
        for (renamed) |play| {
            const now = try corrections.current(conn, arena, play.user_id, @field(catalog.Kind, table), play.id) orelse continue;
            _ = try conn.exec("update scrobbles s set " ++ one ++ "_id = n.id from joined_plays j join " ++ table ++ " n on n.artist_id = $1 and n.title_key = text_key(j.title)" ++
                " where j.artist_id = $1 and j.kind = '" ++ table ++ "' and j.title = $4 and s.id = j.scrobble_id and s.user_id = $2 and s." ++ one ++ "_id = $3", .{ id, play.user_id, now, play.title });
        }
        // Not those that their user has moved elsewhere since.
        _ = try conn.exec("update scrobbles s set " ++ one ++ "_id = n.id from joined_plays j join " ++ table ++ " n on n.artist_id = $1 and n.title_key = text_key(j.title)" ++
            " join " ++ table ++ " o on o.artist_id = $2 and o.title_key = n.title_key" ++
            " where j.artist_id = $1 and j.kind = '" ++ table ++ "' and s.id = j.scrobble_id and s." ++ one ++ "_id = o.id", .{ id, other.id });
        _ = try conn.exec("insert into loves (user_id, kind, item_id, loved_at) select j.user_id, j.kind, n.id, j.loved_at from joined_loves j join " ++ table ++ " n" ++
            " on n.artist_id = $1 and n.title_key = text_key(j.title) where j.artist_id = $1 and j.kind = '" ++ table ++ "' on conflict do nothing", .{id});
    }
    _ = try conn.exec("insert into loves (user_id, kind, item_id, loved_at) select user_id, kind, artist_id, loved_at from joined_loves where artist_id = $1 and kind = 'artists' on conflict do nothing", .{id});
    _ = try conn.exec("delete from joined_plays where artist_id = $1", .{id});
    _ = try conn.exec("delete from joined_loves where artist_id = $1", .{id});
    try conn.commit();
    return true;
}
