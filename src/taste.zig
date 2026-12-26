//! Who listens alike, and what to hear next.
//!
//! A user's taste is two unit vectors over the last 365 days of plays: one over artists and one
//! over genres. Loving something counts as ten more plays of it, whenever that was. Shared taste is
//! `100 * (0.6 * artist cosine + 0.4 * genre cosine)`.
const std = @import("std");
const pg = @import("pg");
const App = @import("app.zig").App;
const db = @import("db/db.zig");

const Allocator = std.mem.Allocator;

/// Below this many plays a percentage would be noise.
pub const min_plays = 20;
const kept_neighbours = 50;
const kept_recommendations = 100;

inline fn window(comptime user: []const u8) []const u8 {
    return "s.user_id = " ++ user ++ " and s.listened_at > now() - interval '365 days'";
}

const love_plays = "10";

/// `(kind, artist_id)` of everything the user loves; an album or track stands for its artist.
pub inline fn lovedArtists(comptime user: []const u8) []const u8 {
    return "select l.kind, coalesce(al.artist_id, t.artist_id, l.item_id) as artist_id from loves l" ++
        " left join albums al on l.kind = 'albums' and al.id = l.item_id" ++
        " left join tracks t on l.kind = 'tracks' and t.id = l.item_id where l.user_id = " ++ user;
}

/// `(artist_id, weight)`: `ln(1 + plays)` of the 200 most played artists, scaled to length 1.
inline fn artistVector(comptime user: []const u8) []const u8 {
    return "select artist_id, (w / sqrt(sum(w * w) over ()))::real as weight from (" ++
        "select artist_id, ln(1 + sum(n)::float8) as w from (" ++
        "select t.artist_id, count(*) as n from scrobbles s join tracks t on t.id = s.track_id where " ++ window(user) ++ " group by t.artist_id" ++
        " union all select artist_id, " ++ love_plays ++ " from (" ++ lovedArtists(user) ++ ") loved" ++
        ") counted group by artist_id order by sum(n) desc, artist_id limit 200) top";
}

/// `(genre_id, weight)`: each play split over its track's genres by their votes, scaled to length 1.
inline fn genreVector(comptime user: []const u8) []const u8 {
    return "select genre_id, (w / sqrt(sum(w * w) over ()))::real as weight from (select genre_id, sum(part) as w from (" ++
        "select tg.genre_id, p.n * tg.votes::float8 / tg.total as part from" ++
        " (select s.track_id, count(*) as n from scrobbles s where " ++ window(user) ++ " group by s.track_id" ++
        " union all select item_id, " ++ love_plays ++ " from loves where kind = 'tracks' and user_id = " ++ user ++ ") p" ++
        " join (select track_id, genre_id, votes, sum(votes) over (partition by track_id) as total from track_genres) tg" ++
        " on tg.track_id = p.track_id" ++
        // Albums have no genres of their own, so a loved one counts for its artist's.
        " union all select ag.genre_id, " ++ love_plays ++ " * ag.votes::float8 / (select sum(votes) from artist_genres where artist_id = ag.artist_id)" ++
        " from (" ++ lovedArtists(user) ++ ") loved join artist_genres ag on ag.artist_id = loved.artist_id where loved.kind <> 'tracks'" ++
        ") parts group by genre_id) sums";
}

/// `(user_id, weight)`-independent percentage from two cosines and whether both have genres.
const shared = "round((100 * least(1, case when both_have_genres then 0.6 * artist + 0.4 * genre else artist end))::numeric, 1)::float8";

/// The shared taste of two users computed from their scrobbles now; null under `min_plays` for either.
pub fn similarity(conn: *pg.Conn, arena: Allocator, a: i64, b: i64) !?f64 {
    const Row = struct { shared: ?f64 };
    const row = try db.one(Row, conn, arena, "with aa as (" ++ artistVector("$1") ++ "), ab as (" ++ artistVector("$2") ++
        "), ga as (" ++ genreVector("$1") ++ "), gb as (" ++ genreVector("$2") ++ "), parts as (select" ++
        " coalesce((select sum(aa.weight::float8 * ab.weight) from aa join ab using (artist_id)), 0) as artist," ++
        " coalesce((select sum(ga.weight::float8 * gb.weight) from ga join gb using (genre_id)), 0) as genre," ++
        " exists(select 1 from ga) and exists(select 1 from gb) as both_have_genres)" ++
        " select case when (select count(*) from scrobbles s where " ++ window("$1") ++ ") >= $3::int" ++
        " and (select count(*) from scrobbles s where " ++ window("$2") ++ ") >= $3::int" ++
        " then " ++ shared ++ " end from parts", .{ a, b, @as(i32, min_plays) });
    return row.?.shared;
}

/// Held shared by every refresh and exclusively by a privacy change, so no refresh can commit
/// what it read about a user who has since turned private. Taken before any row lock.
pub const privacy_lock = "72179";

/// Starts a statement that changes several users: `held` has the ids that `who` gives. They are
/// locked in order, so two of these at once cannot deadlock.
pub inline fn holding(comptime who: []const u8) []const u8 {
    return "with held as (select id from users where id in (" ++ who ++ ") order by id for no key update) ";
}

/// Recomputes the user's vectors, neighbours and recommendations in one transaction.
pub fn refresh(app: *App, arena: Allocator, user_id: i64) !void {
    const conn = try app.pool.acquire();
    defer app.pool.release(conn);
    try conn.begin();
    errdefer db.rollback(conn);
    _ = try conn.exec("select pg_advisory_xact_lock_shared(" ++ privacy_lock ++ ")", .{});
    // Before reading any play, so a scrobble arriving meanwhile waits and marks the user dirty again afterwards.
    const User = struct { is_private: bool };
    const user = try db.one(User, conn, arena, "update users set taste_dirty = false, taste_refreshed_at = now() where id = $1 returning is_private", .{user_id}) orelse {
        try conn.rollback();
        return;
    };
    try storeVectors(conn, user_id);
    try storeNeighbours(conn, user_id, user.is_private);
    try storeRecommendations(conn, user_id);
    try conn.commit();
}

/// Refreshes one user whose listening changed and whose last refresh is over an hour old.
pub fn refreshDue(app: *App, arena: Allocator) !bool {
    const Due = struct { id: i64 };
    const due = blk: {
        const conn = try app.pool.acquire();
        defer app.pool.release(conn);
        break :blk try db.one(Due, conn, arena,
            \\select id from users
            \\where taste_dirty and (taste_refreshed_at is null or taste_refreshed_at < now() - interval '1 hour')
            \\order by taste_refreshed_at nulls first limit 1
        , .{}) orelse return false;
    };
    refresh(app, arena, due.id) catch |err| {
        // First: a failure below would take its place, and the worker would never stop.
        if (err == error.Canceled) return err;
        // Back to the end of the line, so one failing user cannot hold up the rest.
        _ = try app.pool.exec("update users set taste_refreshed_at = now() where id = $1", .{due.id});
        return err;
    };
    return true;
}

fn storeVectors(conn: *pg.Conn, user_id: i64) !void {
    _ = try conn.exec("delete from user_artist_taste where user_id = $1", .{user_id});
    _ = try conn.exec("insert into user_artist_taste (user_id, artist_id, weight) select $1, v.artist_id, v.weight from (" ++ artistVector("$1") ++ ") v", .{user_id});
    _ = try conn.exec("delete from user_genre_taste where user_id = $1", .{user_id});
    _ = try conn.exec("insert into user_genre_taste (user_id, genre_id, weight) select $1, v.genre_id, v.weight from (" ++ genreVector("$1") ++ ") v", .{user_id});
}

/// The best of the 200 public users closest by artists and the 200 closest by the user's top genres.
fn storeNeighbours(conn: *pg.Conn, user_id: i64, is_private: bool) !void {
    _ = try conn.exec("delete from user_neighbours where user_id = $1", .{user_id});
    if (is_private) return;
    _ = try conn.exec(
        \\with by_artist as (
        \\  select o.user_id from user_artist_taste m
        \\  join user_artist_taste o on o.artist_id = m.artist_id and o.user_id <> $1
        \\  join users u on u.id = o.user_id and not u.is_private
        \\  where m.user_id = $1
        \\  group by o.user_id order by sum(m.weight * o.weight) desc, o.user_id limit 200),
        \\top_genres as (
        \\  select genre_id, weight from user_genre_taste where user_id = $1 order by weight desc, genre_id limit 5),
        \\by_genre as (
        \\  select o.user_id from top_genres m
        \\  join user_genre_taste o on o.genre_id = m.genre_id and o.user_id <> $1
        \\  join users u on u.id = o.user_id and not u.is_private
        \\  group by o.user_id order by sum(m.weight * o.weight) desc, o.user_id limit 200),
        \\candidates as (select user_id from by_artist union select user_id from by_genre),
        \\parts as (
        \\  select c.user_id,
        \\    coalesce((select sum(m.weight::float8 * o.weight) from user_artist_taste m join user_artist_taste o using (artist_id)
        \\      where m.user_id = $1 and o.user_id = c.user_id), 0) as artist,
        \\    coalesce((select sum(m.weight::float8 * o.weight) from user_genre_taste m join user_genre_taste o using (genre_id)
        \\      where m.user_id = $1 and o.user_id = c.user_id), 0) as genre,
        \\    exists(select 1 from user_genre_taste where user_id = $1)
        \\      and exists(select 1 from user_genre_taste where user_id = c.user_id) as both_have_genres
        \\  from candidates c
        \\  where (select count(*) from (select 1 from scrobbles s where s.user_id = $1 and s.listened_at > now() - interval '365 days' limit $2::int) p) >= $2::int
        \\    and (select count(*) from (select 1 from scrobbles s where s.user_id = c.user_id and s.listened_at > now() - interval '365 days' limit $2::int) p) >= $2::int)
        \\insert into user_neighbours (user_id, neighbour_id, score)
        \\select $1, user_id,
    ++ " " ++ shared ++
        \\ from parts order by 3 desc, user_id limit $3::int
    , .{ user_id, @as(i32, min_plays), @as(i32, kept_neighbours) });
}

/// The 100 best artists and tracks the user neither played nor loves. `genre` is the cosine between
/// the user's genres and the item's; `neighbour` is how much similar users play it, relative to their
/// favourite. A score is their mean, or the genre part alone for a user without neighbours.
fn storeRecommendations(conn: *pg.Conn, user_id: i64) !void {
    _ = try conn.exec("delete from recommendations where user_id = $1", .{user_id});
    // `storeNeighbours` has just left private users out.
    const neighbours = "n as (select neighbour_id, score from user_neighbours where user_id = $1)";
    _ = try conn.exec("with " ++ neighbours ++
        ", heard as (select t.artist_id as id from scrobbles s join tracks t on t.id = s.track_id where s.user_id = $1" ++
        " union select artist_id from (" ++ lovedArtists("$1") ++ ") loved)" ++
        ", played as (select n.neighbour_id as user_id, v.artist_id as id, v.weight::float8 as weight from n join user_artist_taste v on v.user_id = n.neighbour_id)" ++
        ", item_genres as (select artist_id as id, genre_id, votes from artist_genres)" ++
        score("artists"), .{ user_id, @as(i32, kept_recommendations) });
    _ = try conn.exec("with " ++ neighbours ++
        ", heard as (select track_id as id from scrobbles where user_id = $1 union select item_id from loves where user_id = $1 and kind = 'tracks')" ++
        ", played as (select n.neighbour_id as user_id, s.track_id as id, ln(1 + count(*))::float8 as weight from n join scrobbles s on s.user_id = n.neighbour_id" ++
        " and s.listened_at > now() - interval '365 days' group by n.neighbour_id, s.track_id)" ++
        ", item_genres as (select track_id as id, genre_id, votes from track_genres)" ++
        score("tracks"), .{ user_id, @as(i32, kept_recommendations) });
}

/// Ranks the unheard items. Expects the CTEs `n`, `heard`, `played` and `item_genres`;
/// `$1` is the user and `$2` how many to keep.
inline fn score(comptime kind: []const u8) []const u8 {
    return
    \\, matching as (
    \\  select ig.id from item_genres ig join user_genre_taste g on g.genre_id = ig.genre_id and g.user_id = $1
    \\  union select id from played),
    \\norms as (
    \\  select id, sqrt(sum(votes::float8 * votes)) as length from item_genres where id in (select id from matching) group by id),
    \\by_genre as (
    \\  select ig.id, sum(g.weight * ig.votes / norms.length) as score,
    \\    (array_agg(ig.genre_id order by g.weight * ig.votes desc, ig.genre_id))[1:3] as genre_ids
    \\  from item_genres ig
    \\  join norms on norms.id = ig.id
    \\  join user_genre_taste g on g.genre_id = ig.genre_id and g.user_id = $1
    \\  group by ig.id),
    \\sums as (
    \\  select p.id, sum(n.score / 100 * p.weight) as total from played p join n on n.neighbour_id = p.user_id
    \\  where p.id not in (select id from heard) group by p.id),
    \\by_neighbour as (select id, total / nullif(max(total) over (), 0) as score from sums),
    \\ranked as (
    \\  select m.id,
    \\    case when exists(select 1 from n)
    \\      then (coalesce(g.score, 0) + coalesce(b.score, 0)) / 2
    \\      else coalesce(g.score, 0) end as score,
    \\    coalesce(g.genre_ids, '{}') as genre_ids
    \\  from matching m
    \\  left join by_genre g on g.id = m.id
    \\  left join by_neighbour b on b.id = m.id
    \\  where m.id not in (select id from heard))
    \\insert into recommendations (user_id, kind, item_id, score, genre_ids)
    ++ " select $1, '" ++ kind ++ "', id, least(1, score)::real, genre_ids from ranked where score > 0 order by score desc, id limit $2::int";
}
