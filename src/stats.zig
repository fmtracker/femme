//! Listening statistics, computed from the scrobbles on every request.
const std = @import("std");
const pg = @import("pg");
const db = @import("db/db.zig");

const Allocator = std.mem.Allocator;

/// A half-open span of Unix seconds, seen from the calendar of `tz`.
pub const Range = struct { from: ?i64 = null, to: ?i64 = null, tz: []const u8 = "UTC" };

/// Listening time of a play; never guessed when no source knows a duration.
const played = "coalesce(s.played_ms, s.duration_ms, t.duration_ms)";

/// Leaves only the plays `s` of public users. Everything that counts or ranks over everyone needs it:
/// next to the list of public listeners, a larger total tells what a private user plays, and when.
pub const public_plays = " join users u on u.id = s.user_id and not u.is_private ";

/// `$1` user, `$2` from, `$3` to.
pub const in_range =
    \\ s.user_id = $1
    \\ and s.listened_at >= coalesce(to_timestamp($2::bigint), '-infinity')
    \\ and s.listened_at < coalesce(to_timestamp($3::bigint), 'infinity')
;

const plays =
    "with p as (select s.listened_at, s.track_id, s.album_id, t.artist_id, t.release_year, " ++ played ++ " as ms" ++
    " from scrobbles s join tracks t on t.id = s.track_id where " ++ in_range ++ ") ";

const totals_columns = "count(*), coalesce(sum(p.ms), 0)::bigint, count(*) filter (where p.ms is null)";

pub const Totals = struct { plays: i64, listening_ms: i64, unknown_duration_plays: i64 };

pub fn totals(conn: *pg.Conn, arena: Allocator, user_id: i64, range: Range) !Totals {
    return (try db.one(Totals, conn, arena, plays ++ "select " ++ totals_columns ++ " from p", .{ user_id, range.from, range.to })).?;
}

pub const Summary = struct {
    plays: i64,
    listening_ms: i64,
    unknown_duration_plays: i64,
    artists: i64,
    albums: i64,
    tracks: i64,
    first_at: ?i64,
    last_at: ?i64,
    longest_streak_days: i64,
    current_streak_days: i64,
};

pub fn summary(conn: *pg.Conn, arena: Allocator, user_id: i64, range: Range) !Summary {
    const Counts = struct { plays: i64, listening_ms: i64, unknown: i64, artists: i64, albums: i64, tracks: i64, first_at: ?i64, last_at: ?i64 };
    const counts = (try db.one(Counts, conn, arena, plays ++ "select " ++ totals_columns ++
        ", count(distinct p.artist_id), count(distinct p.album_id), count(distinct p.track_id)," ++
        " floor(extract(epoch from min(p.listened_at)))::bigint, floor(extract(epoch from max(p.listened_at)))::bigint from p", .{ user_id, range.from, range.to })).?;
    // Consecutive days share the same date minus row number. A streak is current while it reaches yesterday.
    const Streaks = struct { longest: i64, current: i64 };
    const streaks = (try db.one(Streaks, conn, arena, "with days as (select distinct (s.listened_at at time zone $4)::date as d from scrobbles s where " ++ in_range ++ ")," ++
        \\ runs as (select count(*) as length, max(d) as last from (select d, d - row_number() over (order by d)::int as run from days) numbered group by run)
        \\ select coalesce(max(length), 0), coalesce(max(length) filter (where last >= (now() at time zone $4)::date - 1), 0) from runs
    , .{ user_id, range.from, range.to, range.tz })).?;
    return .{
        .plays = counts.plays,
        .listening_ms = counts.listening_ms,
        .unknown_duration_plays = counts.unknown,
        .artists = counts.artists,
        .albums = counts.albums,
        .tracks = counts.tracks,
        .first_at = counts.first_at,
        .last_at = counts.last_at,
        .longest_streak_days = streaks.longest,
        .current_streak_days = streaks.current,
    };
}

pub const Kind = enum { artists, albums, tracks, genres, countries, years };

pub const Item = struct { id: ?i64, name: []const u8, artist: ?[]const u8, plays: i64, listening_ms: i64, unknown_duration_plays: i64 };

pub fn top(conn: *pg.Conn, arena: Allocator, user_id: i64, range: Range, kind: Kind, limit: u32, offset: u32) ![]Item {
    const sql: []const u8 = switch (kind) {
        .artists => topSql("a.id, a.name, null::text", "join artists a on a.id = p.artist_id", "a.id", "a.name_key, a.id"),
        .albums => topSql("al.id, al.title, a.name", "join albums al on al.id = p.album_id join artists a on a.id = al.artist_id", "al.id, a.id", "al.title_key, al.id"),
        .tracks => topSql("t.id, t.title, a.name", "join tracks t on t.id = p.track_id join artists a on a.id = t.artist_id", "t.id, a.id", "t.title_key, t.id"),
        // A play counts once for each genre of its track.
        .genres => topSql("g.id, g.name, null::text", "join track_genres tg on tg.track_id = p.track_id join genres g on g.id = tg.genre_id", "g.id", "g.name, g.id"),
        .countries => topSql("null::bigint, a.country::text, null::text", "join artists a on a.id = p.artist_id and a.country is not null", "a.country", "a.country"),
        .years => topSql("p.release_year::bigint, p.release_year::text, null::text", "where p.release_year is not null", "p.release_year", "p.release_year"),
    };
    return db.all(Item, conn, arena, sql, .{ user_id, range.from, range.to, limit, offset });
}

fn topSql(comptime columns: []const u8, comptime source: []const u8, comptime group: []const u8, comptime tie: []const u8) []const u8 {
    return plays ++ "select " ++ columns ++ ", " ++ totals_columns ++ " from p " ++ source ++
        " group by " ++ group ++ " order by count(*) desc, " ++ tie ++ " limit $4 offset $5";
}

pub const BucketKind = enum {
    day,
    week,
    month,
    hour_of_day,
    weekday,

    pub fn isNumber(kind: BucketKind) bool {
        return kind == .hour_of_day or kind == .weekday;
    }
};

pub const Bucket = struct { bucket: []const u8, plays: i64, listening_ms: i64, unknown_duration_plays: i64 };

/// Non-empty buckets in calendar order, by local time in `range.tz`. Weeks start on Monday, weekday 1.
pub fn activity(conn: *pg.Conn, arena: Allocator, user_id: i64, range: Range, kind: BucketKind) ![]Bucket {
    const sql: []const u8 = switch (kind) {
        .day => activitySql("to_char(local, 'YYYY-MM-DD')"),
        .week => activitySql("to_char(date_trunc('week', local), 'YYYY-MM-DD')"),
        .month => activitySql("to_char(local, 'YYYY-MM')"),
        .hour_of_day => activitySql("to_char(local, 'HH24')"),
        .weekday => activitySql("to_char(local, 'ID')"),
    };
    return db.all(Bucket, conn, arena, sql, .{ user_id, range.from, range.to, range.tz });
}

fn activitySql(comptime label: []const u8) []const u8 {
    // Labels are zero-padded or single digits, so text order is calendar order.
    return plays ++ "select " ++ label ++ " as bucket, " ++ totals_columns ++
        " from (select p.ms, p.listened_at at time zone $4 as local from p) p group by 1 order by 1";
}
