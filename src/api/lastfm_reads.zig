//! The Last.fm 2.0 read methods: profile, history, top lists and lookups by name.
//!
//! The shapes follow what Pano Scrobbler, multi-scrobbler and pylast parse: numbers are strings,
//! missing text is empty and a list is an array even with one item. Values we cannot fill
//! (biographies, similar items) are left out rather than faked.
const std = @import("std");
const pg = @import("pg");
const api = @import("common.zig");
const auth = @import("../auth.zig");
const catalog = @import("../catalog.zig");
const db = @import("../db/db.zig");
const lastfm = @import("lastfm.zig");
const scrobbles = @import("../scrobbles.zig");
const searching = @import("../search.zig");
const stats = @import("../stats.zig");
const users = @import("users.zig");

const Allocator = std.mem.Allocator;
const Call = lastfm.Call;

pub const Method = enum {
    @"user.getinfo",
    @"user.getrecenttracks",
    @"user.gettopartists",
    @"user.gettopalbums",
    @"user.gettoptracks",
    @"user.gettoptags",
    @"user.getlovedtracks",
    @"artist.getinfo",
    @"album.getinfo",
    @"track.getinfo",
    @"artist.search",
    @"album.search",
    @"track.search",
};

pub fn handle(call: Call, method: Method) !void {
    call.context.is_read = true;
    const pool = call.context.app.pool;
    const key = try call.param("sk");
    var caller: ?auth.Identity = null;
    if (key) |text| {
        const conn = try pool.acquire();
        defer pool.release(conn);
        caller = try auth.authenticate(conn, call.req.arena, text);
    }
    if (caller == null) {
        const read = try call.context.countRead(call.req, call.res, try call.param("api_key"));
        if (!read.allowed) {
            // multi-scrobbler retries only when the message says "rate limit".
            return call.fail(.rate_limited, "rate limit exceeded, try again in a minute");
        }
        if (key != null) return call.fail(.bad_session, "invalid session key, please re-authenticate");
    }

    const conn = try pool.acquire();
    defer pool.release(conn);
    switch (method) {
        .@"artist.getinfo" => return artistInfo(call, conn, caller),
        .@"album.getinfo" => return albumInfo(call, conn, caller),
        .@"track.getinfo" => return trackInfo(call, conn, caller),
        .@"artist.search" => return search(call, conn, .artist),
        .@"album.search" => return search(call, conn, .album),
        .@"track.search" => return search(call, conn, .track),
        else => {},
    }
    const name = try call.param("user") orelse if (caller) |identity| identity.username else return call.fail(.missing_parameter, "user is required");
    const user = try visibleUser(call, conn, caller, name) orelse return;
    switch (method) {
        .@"user.getinfo" => try userInfo(call, conn, user),
        .@"user.getrecenttracks" => if (std.mem.eql(u8, try call.param("extended") orelse "", "1"))
            try recentTracks(call, conn, user, users.isOwner(user, caller), true)
        else
            try recentTracks(call, conn, user, users.isOwner(user, caller), false),
        .@"user.gettopartists" => try topItems(call, conn, user, .artist),
        .@"user.gettopalbums" => try topItems(call, conn, user, .album),
        .@"user.gettoptracks" => try topItems(call, conn, user, .track),
        .@"user.gettoptags" => try topTags(call, conn, user),
        .@"user.getlovedtracks" => try lovedTracks(call, conn, user),
        .@"artist.getinfo", .@"album.getinfo", .@"track.getinfo", .@"artist.search", .@"album.search", .@"track.search" => unreachable, // answered above
    }
}

fn visibleUser(call: Call, conn: *pg.Conn, caller: ?auth.Identity, name: []const u8) !?users.PublicUser {
    return try users.findVisible(conn, call.req.arena, name, caller) orelse {
        try call.fail(.missing_parameter, "User not found");
        return null;
    };
}

const Kind = enum {
    artist,
    album,
    track,

    fn table(kind: Kind) catalog.Kind {
        return switch (kind) {
            .artist => .artists,
            .album => .albums,
            .track => .tracks,
        };
    }
};
const Text = struct { mbid: []const u8, @"#text": []const u8 };
const Artist = struct { name: []const u8, mbid: []const u8, url: []const u8 };
const Image = struct { size: []const u8, @"#text": []const u8 };
const Date = struct { uts: []const u8, @"#text": []const u8 };
const Tag = struct { name: []const u8, count: ?[]const u8 = null, url: []const u8 };

/// The page of our own API about an item; empty while the server does not know its public address.
fn link(call: Call, comptime kind: []const u8, id: anytype) ![]const u8 {
    const base = call.context.app.config.public_url orelse return "";
    const format = "{s}/v1/" ++ kind ++ "/" ++ (if (@TypeOf(id) == i64) "{d}" else "{s}");
    return std.fmt.allocPrint(call.req.arena, format, .{ base, id });
}

/// Last.fm's sizes and ours.
const sizes = [_][2][]const u8{ .{ "small", "small" }, .{ "medium", "small" }, .{ "large", "medium" }, .{ "extralarge", "large" } };

/// A cover the user supplied has one size.
fn sameImage(call: Call, url: []const u8) ![]const Image {
    const out = try call.req.arena.alloc(Image, sizes.len);
    for (sizes, out) |name, *image| image.* = .{ .size = name[0], .@"#text" = url };
    return out;
}

/// The album cover, or the artist's picture for something without an album.
fn images(call: Call, album_id: ?i64, artist_id: i64) ![]const Image {
    const out = try call.req.arena.alloc(Image, sizes.len);
    const base = if (album_id) |id| try link(call, "art/albums", id) else try link(call, "art/artists", artist_id);
    for (sizes, out) |name, *image| image.* = .{
        .size = name[0],
        .@"#text" = if (base.len == 0) "" else try std.fmt.allocPrint(call.req.arena, "{s}?size={s}", .{ base, name[1] }),
    };
    return out;
}

fn decimal(arena: Allocator, value: anytype) ![]const u8 {
    return std.fmt.allocPrint(arena, "{d}", .{value});
}

const Page = struct {
    number: u32,
    limit: u32,

    /// Last.fm falls back to defaults instead of refusing, and pylast sends `limit=None`.
    fn parse(call: Call, max_limit: u32) !Page {
        return .{ .number = positive(try call.param("page"), 1), .limit = @min(positive(try call.param("limit"), 50), max_limit) };
    }

    fn positive(text: ?[]const u8, default: u32) u32 {
        const value = std.fmt.parseInt(u32, text orelse return default, 10) catch return default;
        return if (value == 0) default else value;
    }

    fn offset(page: Page) i64 {
        return (@as(i64, page.number) - 1) * page.limit;
    }

    const Attributes = struct { user: []const u8, page: []const u8, perPage: []const u8, totalPages: []const u8, total: []const u8 };

    fn attributes(page: Page, arena: Allocator, user: users.PublicUser, total: i64) !Attributes {
        return .{
            .user = user.username,
            .page = try decimal(arena, page.number),
            .perPage = try decimal(arena, page.limit),
            .totalPages = try decimal(arena, @divFloor(total + page.limit - 1, page.limit)),
            .total = try decimal(arena, total),
        };
    }
};

const Count = struct { total: i64 };

fn userInfo(call: Call, conn: *pg.Conn, user: users.PublicUser) !void {
    const arena = call.req.arena;
    const Totals = struct { plays: []const u8, artists: []const u8, albums: []const u8, tracks: []const u8, registered: []const u8 };
    const counts = (try db.one(Totals, conn, arena,
        \\select count(*)::text, count(distinct t.artist_id)::text, count(distinct s.album_id)::text, count(distinct s.track_id)::text,
        \\  to_char(to_timestamp($2::bigint) at time zone 'UTC', 'YYYY-MM-DD HH24:MI')
        \\from scrobbles s join tracks t on t.id = s.track_id where s.user_id = $1
    , .{ user.id, user.created_at })).?;
    try call.ok(.{ .user = .{
        .name = user.username,
        .url = try link(call, "users", user.username),
        .subscriber = "0",
        .playcount = counts.plays,
        .artist_count = counts.artists,
        .album_count = counts.albums,
        .track_count = counts.tracks,
        .registered = .{ .unixtime = try decimal(arena, user.created_at), .@"#text" = counts.registered },
    } });
}

/// The `from` and `to` parameters.
fn timeRange(call: Call) ![2]?i64 {
    var out: [2]?i64 = .{ null, null };
    for ([_][]const u8{ "from", "to" }, &out) |name, *time| {
        const text = try call.param(name) orelse continue;
        const seconds = lastfm.parseSeconds(text) orelse return error.InvalidRequest;
        if (@abs(seconds) > api.max_unix_seconds) return error.InvalidRequest;
        time.* = seconds;
    }
    return out;
}

/// `extended` replaces the artist's text by an object, as Last.fm does.
fn recentTracks(call: Call, conn: *pg.Conn, user: users.PublicUser, own: bool, comptime extended: bool) !void {
    const arena = call.req.arena;
    const page = try Page.parse(call, 200);
    const from, const to = timeRange(call) catch |err| switch (err) {
        error.InvalidRequest => return call.fail(.missing_parameter, "from and to are Unix times in seconds"),
        else => return err,
    };

    const Row = struct {
        artist_id: i64,
        artist: []const u8,
        artist_mbid: []const u8,
        track_id: i64,
        title: []const u8,
        track_mbid: []const u8,
        album_id: ?i64,
        album: []const u8,
        loved: []const u8,
        cover: ?[]const u8,
        uts: ?[]const u8,
        date: ?[]const u8,
    };
    const columns = "select a.id, a.name, coalesce(a.mbid::text, ''), t.id, t.title, coalesce(t.mbid::text, ''), al.id, coalesce(al.title, '')," ++
        " exists(select 1 from loves l where l.user_id = s.user_id and l.kind = 'tracks' and l.item_id = s.track_id)::int::text," ++
        " (select c.key from covers c where c.user_id = s.user_id and c.track_id = s.track_id), ";
    const joins = " join tracks t on t.id = s.track_id join artists a on a.id = t.artist_id left join albums al on al.id = s.album_id";
    // Only on the first page and outside `limit`, where Last.fm has it too.
    const playing: []const Row = if (page.number > 1) &.{} else try db.all(Row, conn, arena, columns ++ "null::text, null::text from now_playing s" ++ joins ++
        " where s.user_id = $1 and s.expires_at > now() and ($2::bigint is null or to_timestamp($2::bigint) > now())" ++
        " and ($3 or not exists(select 1 from users where id = $1 and widget_hidden))", .{ user.id, to, own });
    // The page is cut before the joins, so deep pages stay cheap.
    const played = try db.all(Row, conn, arena, columns ++
        "floor(extract(epoch from s.listened_at))::bigint::text, to_char(s.listened_at at time zone 'UTC', 'DD Mon YYYY, HH24:MI')" ++
        " from (select * from scrobbles s where " ++ stats.in_range ++ " order by s.listened_at desc, s.id desc limit $4 offset $5) s" ++ joins ++
        " order by s.listened_at desc, s.id desc", .{ user.id, from, to, page.limit, page.offset() });
    const total = (try db.one(Count, conn, arena, "select count(*) from scrobbles s where " ++ stats.in_range, .{ user.id, from, to })).?.total;

    const Track = struct {
        // First: pylast takes the first `name` anywhere inside the element.
        name: []const u8,
        artist: if (extended) Artist else Text,
        album: Text,
        mbid: []const u8,
        url: []const u8,
        image: []const Image,
        loved: ?[]const u8,
        date: ?Date,
        @"@attr": ?struct { nowplaying: []const u8 },
    };
    const tracks = try arena.alloc(Track, playing.len + played.len);
    for (tracks, 0..) |*track, i| {
        const row = if (i < playing.len) playing[i] else played[i - playing.len];
        track.* = .{
            .name = row.title,
            .artist = if (extended)
                .{ .name = row.artist, .mbid = row.artist_mbid, .url = try link(call, "artists", row.artist_id) }
            else
                .{ .mbid = row.artist_mbid, .@"#text" = row.artist },
            // Clients read this id as a release; ours names a release group, so it stays empty.
            .album = .{ .mbid = "", .@"#text" = row.album },
            .mbid = row.track_mbid,
            .url = try link(call, "tracks", row.track_id),
            .image = if (row.cover) |key| try sameImage(call, try link(call, "art/covers", key)) else try images(call, row.album_id, row.artist_id),
            .loved = if (extended) row.loved else null,
            .date = if (row.uts) |uts| .{ .uts = uts, .@"#text" = row.date.? } else null,
            .@"@attr" = if (row.uts == null) .{ .nowplaying = "true" } else null,
        };
    }
    try call.ok(.{ .recenttracks = .{ .track = tracks, .@"@attr" = try page.attributes(arena, user, total) } });
}

fn lovedTracks(call: Call, conn: *pg.Conn, user: users.PublicUser) !void {
    const arena = call.req.arena;
    const page = try Page.parse(call, 1000);
    const total = (try db.one(Count, conn, arena, "select count(*) from loves where user_id = $1 and kind = 'tracks'", .{user.id})).?.total;
    const Row = struct { id: i64, title: []const u8, mbid: []const u8, artist_id: i64, artist: []const u8, artist_mbid: []const u8, uts: []const u8, date: []const u8 };
    const rows = try db.all(Row, conn, arena,
        \\select t.id, t.title, coalesce(t.mbid::text, ''), a.id, a.name, coalesce(a.mbid::text, ''),
        \\  floor(extract(epoch from l.loved_at))::bigint::text, to_char(l.loved_at at time zone 'UTC', 'DD Mon YYYY, HH24:MI')
        \\from loves l join tracks t on t.id = l.item_id join artists a on a.id = t.artist_id
        \\where l.user_id = $1 and l.kind = 'tracks' order by l.loved_at desc, l.item_id desc limit $2 offset $3
    , .{ user.id, page.limit, page.offset() });
    const Track = struct { name: []const u8, artist: Artist, mbid: []const u8, url: []const u8, image: []const Image, date: Date };
    const tracks = try arena.alloc(Track, rows.len);
    for (rows, tracks) |row, *track| track.* = .{
        .name = row.title,
        .artist = .{ .name = row.artist, .mbid = row.artist_mbid, .url = try link(call, "artists", row.artist_id) },
        .mbid = row.mbid,
        .url = try link(call, "tracks", row.id),
        .image = try images(call, null, row.artist_id),
        .date = .{ .uts = row.uts, .@"#text" = row.date },
    };
    try call.ok(.{ .lovedtracks = .{ .track = tracks, .@"@attr" = try page.attributes(arena, user, total) } });
}

const Period = enum {
    overall,
    @"7day",
    @"1month",
    @"3month",
    @"6month",
    @"12month",
};

fn topItems(call: Call, conn: *pg.Conn, user: users.PublicUser, comptime kind: Kind) !void {
    const arena = call.req.arena;
    const page = try Page.parse(call, 1000);
    const period = std.meta.stringToEnum(Period, try call.param("period") orelse "overall") orelse
        return call.fail(.missing_parameter, "period is overall, 7day, 1month, 3month, 6month or 12month");
    // The names of the periods are PostgreSQL intervals.
    const since: ?[]const u8 = if (period == .overall) null else @tagName(period);

    const id = switch (kind) {
        .artist => "t.artist_id",
        .album => "s.album_id",
        .track => "s.track_id",
    };
    const counted = "with p as (select " ++ id ++ " as id, count(*) as plays from scrobbles s join tracks t on t.id = s.track_id" ++
        " where s.user_id = $1 and " ++ id ++ " is not null and s.listened_at >= coalesce(now() - $2::text::interval, '-infinity') group by 1) ";
    const total = (try db.one(Count, conn, arena, counted ++ "select count(*) from p", .{ user.id, since })).?.total;
    const Row = struct { id: i64, name: []const u8, mbid: []const u8, plays: []const u8, artist_id: i64, artist: []const u8, artist_mbid: []const u8 };
    const rows = try db.all(Row, conn, arena, counted ++ switch (kind) {
        .artist => "select a.id, a.name, coalesce(a.mbid::text, '')",
        .album => "select x.id, x.title, ''",
        .track => "select x.id, x.title, coalesce(x.mbid::text, '')",
    } ++ ", p.plays::text, a.id, a.name, coalesce(a.mbid::text, '') from p " ++ switch (kind) {
        .artist => "join artists a on a.id = p.id order by p.plays desc, a.name_key",
        .album => "join albums x on x.id = p.id join artists a on a.id = x.artist_id order by p.plays desc, x.title_key, x.id",
        .track => "join tracks x on x.id = p.id join artists a on a.id = x.artist_id order by p.plays desc, x.title_key, x.id",
    } ++ " limit $3 offset $4", .{ user.id, since, page.limit, page.offset() });

    const Item = struct {
        name: []const u8,
        playcount: []const u8,
        mbid: []const u8,
        url: []const u8,
        artist: ?Artist,
        image: []const Image,
        @"@attr": struct { rank: []const u8 },
    };
    const items = try arena.alloc(Item, rows.len);
    for (rows, items, 1..) |row, *item, position| item.* = .{
        .name = row.name,
        .playcount = row.plays,
        .mbid = row.mbid,
        .url = try link(call, @tagName(kind) ++ "s", row.id),
        .artist = if (kind == .artist) null else .{ .name = row.artist, .mbid = row.artist_mbid, .url = try link(call, "artists", row.artist_id) },
        .image = try images(call, if (kind == .album) row.id else null, row.artist_id),
        .@"@attr" = .{ .rank = try decimal(arena, page.offset() + @as(i64, @intCast(position))) }, // at most 1000 rows
    };
    const attributes = try page.attributes(arena, user, total);
    switch (kind) {
        .artist => try call.ok(.{ .topartists = .{ .artist = items, .@"@attr" = attributes } }),
        .album => try call.ok(.{ .topalbums = .{ .album = items, .@"@attr" = attributes } }),
        .track => try call.ok(.{ .toptracks = .{ .track = items, .@"@attr" = attributes } }),
    }
}

/// The genres of what the user plays: nobody tags anything here.
fn topTags(call: Call, conn: *pg.Conn, user: users.PublicUser) !void {
    const page = try Page.parse(call, 1000);
    const rows = try stats.top(conn, call.req.arena, user.id, .{}, .genres, page.limit, 0);
    const tags = try call.req.arena.alloc(Tag, rows.len);
    for (rows, tags) |row, *tag| tag.* = .{
        .name = row.name,
        .count = try decimal(call.req.arena, row.plays),
        .url = try link(call, "genres", row.id.?),
    };
    try call.ok(.{ .toptags = .{ .tag = tags, .@"@attr" = .{ .user = user.username } } });
}

/// The item named by `mbid`, or else by name; answers the request itself when there is none.
fn lookup(call: Call, conn: *pg.Conn, comptime kind: Kind) !?i64 {
    const mbid = scrobbles.validMbid(try call.param("mbid"));
    if (mbid) |text| if (try catalog.findByMbid(conn, comptime kind.table(), text)) |id| return id;
    const artist = catalog.cleanText(try call.param("artist") orelse "");
    const title: ?[]const u8 = if (kind == .artist) "" else catalog.cleanText(try call.param(@tagName(kind)) orelse "");
    if (artist != null and title != null) {
        if (try catalog.findByName(conn, comptime kind.table(), artist.?, title.?)) |id| return id;
    } else if (mbid == null) {
        try call.fail(.missing_parameter, if (kind == .artist) "artist or mbid is required" else "artist and " ++ @tagName(kind) ++ ", or mbid, are required");
        return null;
    }
    try call.fail(.missing_parameter, "The " ++ @tagName(kind) ++ " you supplied could not be found");
    return null;
}

fn search(call: Call, conn: *pg.Conn, comptime kind: Kind) !void {
    const arena = call.req.arena;
    const page = try Page.parse(call, 200);
    const text = catalog.cleanText(try call.param(@tagName(kind)) orelse "") orelse return call.fail(.missing_parameter, @tagName(kind) ++ " is required");
    // Clients send an empty artist when they have none.
    const by = if (kind == .track) catalog.cleanText(try call.param("artist") orelse "") else null;
    const hits = try searching.search(conn, arena, kind.table(), text, by, page.limit, page.offset());

    // A page past the end has no row to carry the total.
    const counted = if (hits.len == 0 and page.number > 1) try searching.search(conn, arena, kind.table(), text, by, 1, 0) else hits;
    const Match = struct { name: []const u8, artist: ?[]const u8, mbid: []const u8, url: []const u8, image: []const Image };
    const matches = try arena.alloc(Match, hits.len);
    for (hits, matches) |hit, *match| match.* = .{
        .name = hit.name,
        .artist = if (kind == .artist) null else hit.artist,
        .mbid = if (kind == .album) "" else hit.mbid orelse "",
        .url = try link(call, @tagName(kind) ++ "s", hit.id),
        .image = try images(call, if (kind == .album) hit.id else null, hit.artist_id),
    };
    const Query = struct { @"#text": []const u8 = "", role: []const u8 = "request", searchTerms: []const u8, startPage: []const u8 };
    const Results = struct {
        // XML readers refuse a prefix that is not declared.
        @"@attr": struct { @"xmlns:opensearch": []const u8 = "http://a9.com/-/spec/opensearch/1.1/" } = .{},
        @"opensearch:Query": Query,
        @"opensearch:totalResults": []const u8,
        @"opensearch:startIndex": []const u8,
        @"opensearch:itemsPerPage": []const u8,
        artistmatches: ?struct { artist: []const Match } = null,
        albummatches: ?struct { album: []const Match } = null,
        trackmatches: ?struct { track: []const Match } = null,
    };
    var results: Results = .{
        .@"opensearch:Query" = .{ .searchTerms = text, .startPage = try decimal(arena, page.number) },
        .@"opensearch:totalResults" = try decimal(arena, if (counted.len > 0) counted[0].total else 0),
        .@"opensearch:startIndex" = try decimal(arena, page.offset()),
        .@"opensearch:itemsPerPage" = try decimal(arena, page.limit),
    };
    switch (kind) {
        .artist => results.artistmatches = .{ .artist = matches },
        .album => results.albummatches = .{ .album = matches },
        .track => results.trackmatches = .{ .track = matches },
    }
    try call.ok(.{ .results = results });
}

const Counts = struct { playcount: []const u8, listeners: []const u8, userplaycount: ?[]const u8 };

/// Plays by every public user, and by `username` when the request names one the caller may see, even
/// a private one. Null when it has answered already.
fn playCounts(call: Call, conn: *pg.Conn, caller: ?auth.Identity, comptime kind: Kind, id: i64) !?Counts {
    const user_id: ?i64 = if (try call.param("username")) |name| (try visibleUser(call, conn, caller, name) orelse return null).id else null;
    return try db.one(Counts, conn, call.req.arena, "select count(*) filter (where not u.is_private)::text, count(distinct s.user_id) filter (where not u.is_private)::text," ++
        " case when $2::bigint is not null then count(*) filter (where s.user_id = $2::bigint) end::text from scrobbles s join users u on u.id = s.user_id " ++ switch (kind) {
        .artist => "join tracks t on t.id = s.track_id where t.artist_id = $1",
        .album => "where s.album_id = $1",
        .track => "where s.track_id = $1",
    }, .{ id, user_id });
}

const Tags = struct { tag: []const Tag };

fn topGenres(call: Call, conn: *pg.Conn, comptime kind: Kind, id: i64) !Tags {
    const Row = struct { id: i64, name: []const u8 };
    const rows = try db.all(Row, conn, call.req.arena, switch (kind) {
        .artist => "select g.id, g.name from artist_genres x join genres g on g.id = x.genre_id where x.artist_id = $1 order by x.votes desc, g.name limit 5",
        .track => "select g.id, g.name from track_genres x join genres g on g.id = x.genre_id where x.track_id = $1 order by x.votes desc, g.name limit 5",
        .album => "select g.id, g.name from track_genres x join genres g on g.id = x.genre_id where x.track_id in (select track_id from scrobbles where album_id = $1)" ++
            " group by g.id order by sum(x.votes) desc, g.name limit 5",
    }, .{id});
    const tags = try call.req.arena.alloc(Tag, rows.len);
    for (rows, tags) |row, *tag| tag.* = .{ .name = row.name, .url = try link(call, "genres", row.id) };
    return .{ .tag = tags };
}

fn artistInfo(call: Call, conn: *pg.Conn, caller: ?auth.Identity) !void {
    const id = try lookup(call, conn, .artist) orelse return;
    const counts = try playCounts(call, conn, caller, .artist, id) orelse return;
    const Row = struct { name: []const u8, mbid: []const u8 };
    const row = (try db.one(Row, conn, call.req.arena, "select name, coalesce(mbid::text, '') from artists where id = $1", .{id})).?;
    try call.ok(.{ .artist = .{
        .name = row.name,
        .mbid = row.mbid,
        .url = try link(call, "artists", id),
        .image = try images(call, null, id),
        .stats = counts,
        .tags = try topGenres(call, conn, .artist, id),
    } });
}

fn albumInfo(call: Call, conn: *pg.Conn, caller: ?auth.Identity) !void {
    const id = try lookup(call, conn, .album) orelse return;
    const counts = try playCounts(call, conn, caller, .album, id) orelse return;
    const Row = struct { title: []const u8, artist_id: i64, artist: []const u8 };
    const row = (try db.one(Row, conn, call.req.arena, "select al.title, a.id, a.name from albums al join artists a on a.id = al.artist_id where al.id = $1", .{id})).?;
    try call.ok(.{ .album = .{
        .name = row.title,
        .artist = row.artist,
        .mbid = "",
        .url = try link(call, "albums", id),
        .image = try images(call, id, row.artist_id),
        .listeners = counts.listeners,
        .playcount = counts.playcount,
        .userplaycount = counts.userplaycount,
        .tags = try topGenres(call, conn, .album, id),
    } });
}

fn trackInfo(call: Call, conn: *pg.Conn, caller: ?auth.Identity) !void {
    const arena = call.req.arena;
    const id = try lookup(call, conn, .track) orelse return;
    const counts = try playCounts(call, conn, caller, .track, id) orelse return;
    const Row = struct { title: []const u8, mbid: []const u8, duration_ms: []const u8, artist_id: i64, artist: []const u8, artist_mbid: []const u8 };
    const row = (try db.one(Row, conn, arena, "select t.title, coalesce(t.mbid::text, ''), coalesce(t.duration_ms, 0)::text, a.id, a.name, coalesce(a.mbid::text, '')" ++
        " from tracks t join artists a on a.id = t.artist_id where t.id = $1", .{id})).?;
    const AlbumRow = struct { id: i64, title: []const u8, artist_id: i64, artist: []const u8 };
    // The one public users play it from most.
    const on = try db.one(AlbumRow, conn, arena,
        \\select al.id, al.title, a.id, a.name
        \\from (select s.album_id from scrobbles s join users u on u.id = s.user_id where s.track_id = $1 and s.album_id is not null
        \\  group by s.album_id order by count(*) filter (where not u.is_private) desc, s.album_id limit 1) s
        \\join albums al on al.id = s.album_id join artists a on a.id = al.artist_id
    , .{id});
    // `playCounts` has checked that the caller may see this user.
    const Loved = struct { loved: []const u8 };
    const loved: ?[]const u8 = if (try call.param("username")) |name| (try db.one(Loved, conn, arena, "select exists(select 1 from loves l join users u on u.id = l.user_id" ++
        " where u.username_key = lower($1) and l.kind = 'tracks' and l.item_id = $2)::int::text", .{ name, id })).?.loved else null;
    const Album = struct { artist: []const u8, title: []const u8, mbid: []const u8, url: []const u8, image: []const Image };
    const album: ?Album = if (on) |found| .{
        .artist = found.artist,
        .title = found.title,
        .mbid = "",
        .url = try link(call, "albums", found.id),
        .image = try images(call, found.id, found.artist_id),
    } else null;
    try call.ok(.{ .track = .{
        .name = row.title,
        .mbid = row.mbid,
        .url = try link(call, "tracks", id),
        .duration = row.duration_ms,
        .listeners = counts.listeners,
        .playcount = counts.playcount,
        .userplaycount = counts.userplaycount,
        .userloved = loved,
        .artist = Artist{ .name = row.artist, .mbid = row.artist_mbid, .url = try link(call, "artists", row.artist_id) },
        .album = album,
        .toptags = try topGenres(call, conn, .track, id),
    } });
}
