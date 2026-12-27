//! Importing listening history from a file: our own export, ListenBrainz's, Spotify's, Apple Music's,
//! or what the export tools for Last.fm write.
//!
//! An upload is read at once and stored as parts in one shape. The worker takes the parts one by
//! one, so a large file neither holds a request open nor starts over after a restart.
const std = @import("std");
const App = @import("app.zig").App;
const catalog = @import("catalog.zig");
const corrections = @import("corrections.zig");
const covers = @import("covers.zig");
const db = @import("db/db.zig");
const loves = @import("loves.zig");
const scrobbles = @import("scrobbles.zig");

const log = std.log.scoped(.imports);
const Allocator = std.mem.Allocator;

pub const max_file = 32 * 1024 * 1024;
/// Unfinished imports one user may have.
pub const max_waiting = 5;
const part_entries = 500;
/// Per file. Millions of rows of a few bytes would fill the memory.
const max_entries = 500_000;
const max_attempts = 5;

/// Two services rarely agree on the second a play started. The same track cannot count twice within
/// 30 seconds, so a play this close to another of the same track is the same one.
const slack = 29;

/// Last.fm gives plays without a known date this time, each repeat of a track one second later.
/// They are different plays, so no slack for that day.
const undated = 1_108_290_000;

const Entry = union(enum) {
    play: scrobbles.Submission,
    love: struct { kind: catalog.Kind, name: corrections.Name, loved_at: ?i64 },
    correction: struct { kind: catalog.Kind, from: corrections.Name, to: corrections.Name },
    cover: struct { name: corrections.Name, image: []const u8 },
};

/// A field whose type varies between writers: null when it is not a `T`. What it holds instead is
/// skipped, not built, or a small file could fill the memory. Numbers may be written as `1700000000.0`.
pub fn Loose(comptime T: type) type {
    return struct {
        value: ?T = null,

        pub fn jsonParse(allocator: Allocator, source: anytype, options: std.json.ParseOptions) !@This() {
            const expected: std.json.TokenType = switch (T) {
                i64 => .number,
                []const u8 => .string,
                else => .object_begin,
            };
            if (try source.peekNextTokenType() != expected) {
                try source.skipValue();
                return .{};
            }
            if (T != i64) return .{ .value = try std.json.innerParse(T, allocator, source, options) };
            const number = try std.json.innerParse(f64, allocator, source, options);
            return .{ .value = if (@abs(number) < 1e15) @intFromFloat(number) else null }; // exact, and it fits
        }
    };
}

/// What ListenBrainz clients say about a listen.
const Info = struct {
    recording_mbid: Loose([]const u8) = .{},
    duration_ms: Loose(i64) = .{},
    duration: Loose(i64) = .{},
    submission_client: Loose([]const u8) = .{},
};

/// One object of any format we read.
const Raw = struct {
    // Ours, and the plain form anyone can write.
    type: ?[]const u8 = null,
    artist: ?[]const u8 = null,
    title: ?[]const u8 = null,
    album: ?[]const u8 = null,
    album_artist: ?[]const u8 = null,
    recording_mbid: ?[]const u8 = null,
    listened_at: Loose(i64) = .{},
    duration_ms: Loose(i64) = .{},
    played_ms: Loose(i64) = .{},
    client: ?[]const u8 = null,
    kind: ?[]const u8 = null,
    loved_at: Loose(i64) = .{},
    from: ?corrections.Name = null,
    to: ?corrections.Name = null,
    image: ?[]const u8 = null,
    // ListenBrainz
    track_metadata: ?struct {
        artist_name: []const u8,
        track_name: []const u8,
        release_name: ?[]const u8 = null,
        additional_info: Loose(Info) = .{},
    } = null,
    // Spotify's extended streaming history
    ts: ?[]const u8 = null,
    ms_played: Loose(i64) = .{},
    master_metadata_track_name: ?[]const u8 = null,
    master_metadata_album_artist_name: ?[]const u8 = null,
    master_metadata_album_album_name: ?[]const u8 = null,
    incognito_mode: ?bool = null,

    /// Null for a line that holds nothing to import and is not a mistake either.
    fn entry(raw: Raw) error{Unusable}!?Entry {
        if (raw.type) |label| {
            const known = std.meta.stringToEnum(enum { user, scrobble, love, correction, cover, picture, shout, follow, playlist }, label) orelse return error.Unusable;
            return switch (known) {
                // Who someone is and knows stays with the account.
                .user, .picture, .shout, .follow, .playlist => null,
                .scrobble => try raw.play(),
                .love => .{ .love = .{ .kind = try raw.itemKind(), .name = try raw.name(), .loved_at = raw.loved_at.value } },
                .correction => .{ .correction = .{ .kind = try raw.itemKind(), .from = raw.from orelse return error.Unusable, .to = raw.to orelse return error.Unusable } },
                .cover => .{ .cover = .{ .name = try raw.name(), .image = raw.image orelse return error.Unusable } },
            };
        }
        if (raw.track_metadata != null) return try raw.listenBrainz();
        if (raw.ts != null) return try raw.spotify();
        return try raw.play();
    }

    fn itemKind(raw: Raw) !catalog.Kind {
        return std.meta.stringToEnum(catalog.Kind, raw.kind orelse "") orelse error.Unusable;
    }

    fn name(raw: Raw) !corrections.Name {
        return .{ .artist = raw.artist orelse return error.Unusable, .title = raw.title orelse "" };
    }

    fn play(raw: Raw) !Entry {
        return .{ .play = .{
            .artist = raw.artist orelse return error.Unusable,
            .title = raw.title orelse return error.Unusable,
            .album = raw.album,
            .album_artist = raw.album_artist,
            .recording_mbid = raw.recording_mbid,
            .listened_at = raw.listened_at.value orelse return error.Unusable,
            .duration_ms = scrobbles.validDuration(raw.duration_ms.value),
            .played_ms = scrobbles.validDuration(raw.played_ms.value),
            .client = raw.client,
            .rule = .client,
        } };
    }

    fn listenBrainz(raw: Raw) !Entry {
        const metadata = raw.track_metadata.?;
        const info: Info = metadata.additional_info.value orelse .{};
        return .{ .play = .{
            .artist = metadata.artist_name,
            .title = metadata.track_name,
            .album = metadata.release_name,
            .recording_mbid = info.recording_mbid.value,
            .listened_at = raw.listened_at.value orelse return error.Unusable,
            .duration_ms = scrobbles.validDuration(info.duration_ms.value orelse if (info.duration.value) |seconds| seconds *| 1000 else null),
            .client = info.submission_client.value,
            .rule = .client,
            .slack_s = slack,
        } };
    }

    fn spotify(raw: Raw) !Entry {
        const played_ms = raw.ms_played.value orelse return error.Unusable;
        // Spotify lists every start; it counts a play after 30 seconds. Podcasts have no track name.
        if (played_ms < 30_000) return error.Unusable;
        // A private session was not meant for a public profile.
        if (raw.incognito_mode orelse false) return error.Unusable;
        const ended = utcSeconds(raw.ts.?) orelse return error.Unusable;
        return .{ .play = .{
            .artist = raw.master_metadata_album_artist_name orelse return error.Unusable,
            .title = raw.master_metadata_track_name orelse return error.Unusable,
            .album = raw.master_metadata_album_album_name,
            .listened_at = ended -| @divFloor(played_ms, 1000),
            .played_ms = scrobbles.validDuration(played_ms),
            .client = "Spotify",
            .rule = .client,
            .slack_s = slack,
        } };
    }
};

/// A track in the JSON that lastfm.ghan.nl and mainstream.ghan.nl write.
const LastfmTrack = struct {
    const Artist = struct { @"#text": Loose([]const u8) = .{}, name: Loose([]const u8) = .{} };
    const Album = struct { @"#text": Loose([]const u8) = .{} };
    const Date = struct { uts: Loose([]const u8) = .{} };

    name: Loose([]const u8) = .{},
    artist: Loose(Artist) = .{},
    album: Loose(Album) = .{},
    date: Loose(Date) = .{},

    fn entry(track: LastfmTrack) error{Unusable}!?Entry {
        const by: Artist = track.artist.value orelse return error.Unusable;
        const artist = by.@"#text".value orelse by.name.value orelse return error.Unusable;
        const title = track.name.value orelse return error.Unusable;
        const date: Date = track.date.value orelse .{};
        const at = if (date.uts.value) |uts| std.fmt.parseInt(i64, uts, 10) catch return error.Unusable else null;
        // Only loved tracks come without the field.
        const album: Album = track.album.value orelse
            return .{ .love = .{ .kind = .tracks, .name = .{ .artist = artist, .title = title }, .loved_at = at } };
        // Without a time it is playing right now.
        return lastfmPlay(artist, title, album.@"#text".value, at orelse return null, slack);
    }
};

fn lastfmPlay(artist: []const u8, title: []const u8, album: ?[]const u8, at: i64, slack_s: i32) Entry {
    return .{ .play = .{
        .artist = artist,
        .title = title,
        .album = album,
        .listened_at = at,
        .rule = .client,
        .slack_s = if (at >= undated and at < undated + std.time.s_per_day) 0 else slack_s,
    } };
}

/// Rows as RFC 4180 has them. A name may hold line breaks.
const Csv = struct {
    text: []const u8,
    pos: usize = 0,

    /// Fills `fields` and returns how many the row has, which may be more. Null at the end.
    fn next(csv: *Csv, arena: Allocator, fields: [][]const u8) !?usize {
        if (csv.pos >= csv.text.len) return null;
        var count: usize = 0;
        while (true) {
            const value = try csv.field(arena);
            if (count < fields.len) fields[count] = value;
            count += 1;
            if (!csv.skip(',')) break;
        }
        _ = csv.skip('\r');
        _ = csv.skip('\n');
        return count;
    }

    fn skip(csv: *Csv, char: u8) bool {
        if (csv.pos >= csv.text.len or csv.text[csv.pos] != char) return false;
        csv.pos += 1;
        return true;
    }

    fn field(csv: *Csv, arena: Allocator) ![]const u8 {
        const quoted = csv.skip('"');
        const start = csv.pos;
        if (!quoted) {
            csv.pos = std.mem.findAnyPos(u8, csv.text, start, ",\r\n") orelse csv.text.len;
            return csv.text[start..csv.pos];
        }
        var escaped = false;
        while (std.mem.findScalarPos(u8, csv.text, csv.pos, '"')) |quote| {
            csv.pos = quote + 1;
            if (csv.skip('"')) {
                escaped = true;
                continue;
            }
            csv.pos = std.mem.findAnyPos(u8, csv.text, csv.pos, ",\r\n") orelse csv.text.len;
            const value = csv.text[start..quote];
            return if (escaped) try std.mem.replaceOwned(u8, arena, value, "\"\"", "\"") else value;
        }
        csv.pos = csv.text.len;
        return csv.text[start..];
    }
};

/// Apple Music's days hold no minutes, so its plays get places half a minute apart, which is as close
/// as two plays of a track can be.
const places_per_hour = 120;
/// All 24 hours take 95 characters. The list is read once per round of plays.
const max_hours = 128;

/// One row of Apple Music's "Play History Daily Tracks": a track on one day, with the hours it was
/// played in and how often. `taken` counts the plays of a track in an hour.
///
/// A play's time comes from its own row alone, or a newer export with more days would add everything again.
fn appleDay(arena: Allocator, fields: *const [13][]const u8, taken: *std.AutoHashMapUnmanaged(u64, u32), parsed: *Parsed) !void {
    const Day = struct { artist: []const u8, title: []const u8, start: i64, hours: []const u8, plays: i64, played_ms: i64 };
    const row = @as(?Day, row: {
        const description = fields[12];
        const dash = std.mem.find(u8, description, " - ") orelse break :row null;
        const date = fields[3];
        if (!std.mem.eql(u8, fields[2], "AUDIO") or date.len != 8 or fields[4].len > max_hours) break :row null;
        // Played with "Use Listening History" off, which was not meant for a public profile.
        if (std.ascii.eqlIgnoreCase(fields[10], "true")) break :row null;
        const year = std.fmt.parseInt(u16, date[0..4], 10) catch break :row null;
        const month = std.fmt.parseInt(u8, date[4..6], 10) catch break :row null;
        const day = std.fmt.parseInt(u8, date[6..8], 10) catch break :row null;
        const played_ms = std.fmt.parseInt(i64, fields[5], 10) catch break :row null;
        const count = std.fmt.parseInt(i64, fields[8], 10) catch break :row null;
        // As from Spotify, a play takes 30 seconds. Days with only skips have none.
        const plays = @min(count, @divFloor(played_ms, 30_000));
        if (plays < 1) break :row null;
        break :row .{
            .artist = description[0..dash],
            .title = description[dash + 3 ..],
            .start = dateSeconds(year, month, day, 0) orelse break :row null,
            .hours = fields[4],
            .plays = plays,
            .played_ms = @divFloor(played_ms, plays),
        };
    }) orelse return collect(arena, error.Unusable, parsed);

    var left = row.plays;
    while (left > 0) {
        const before = left;
        var hours = std.mem.tokenizeAny(u8, row.hours, ", ");
        while (left > 0) {
            const hour = std.fmt.parseInt(u8, hours.next() orelse break, 10) catch continue;
            if (hour > 23) continue;
            const start = row.start + @as(i64, hour) * 3600;
            var hash: std.hash.Fnv1a_64 = .init();
            hash.update(fields[12]);
            hash.update(std.mem.asBytes(&std.mem.nativeToLittle(i64, start)));
            const key = hash.final();
            const used = try taken.getOrPutValue(arena, key, 0);
            if (used.value_ptr.* == places_per_hour) continue;
            // 37 shares no factor with the places, so it reaches all of them and keeps repeats apart.
            const place: i64 = @intCast((key % places_per_hour + @as(u64, used.value_ptr.*) * 37) % places_per_hour);
            used.value_ptr.* += 1;
            left -= 1;
            try collect(arena, .{ .play = .{
                .artist = row.artist,
                .title = row.title,
                .listened_at = start + place * 30,
                .played_ms = scrobbles.validDuration(row.played_ms),
                .client = "Apple Music",
                .rule = .client,
                .slack_s = slack,
            } }, parsed);
        }
        // No usable hour, or no place left in any.
        if (left == before) return collect(arena, error.Unusable, parsed);
    }
}

/// Reads the CSV of Apple Music and of the export tools for Last.fm. A part of a split file has no
/// header, so the number of columns tells them apart.
fn parseCsv(arena: Allocator, text: []const u8, parsed: *Parsed) !void {
    var csv: Csv = .{ .text = text };
    var fields: [13][]const u8 = undefined;
    var dated_rows = false;
    var any_album = false;
    var repeats: std.StringHashMapUnmanaged(i64) = .empty;
    var taken: std.AutoHashMapUnmanaged(u64, u32) = .empty;
    while (try csv.next(arena, &fields)) |count| {
        switch (count) {
            13 => if (!std.mem.eql(u8, fields[0], "Country")) try appleDay(arena, &fields, &taken, parsed),
            // The ghan.nl tools: uts, utc_time, artist, artist_mbid, album, album_mbid, track, track_mbid
            8 => {
                if (std.mem.eql(u8, fields[0], "uts")) continue;
                dated_rows = true;
                any_album = any_album or fields[4].len > 0;
                try collect(arena, if (std.fmt.parseInt(i64, fields[0], 10)) |at| lastfmPlay(fields[2], fields[6], fields[4], at, slack) else |_| error.Unusable, parsed);
            },
            // lastfm-to-csv: artist, album, track, time. It drops the seconds.
            4 => {
                if (fields[3].len == 0) continue; // playing right now
                var at = minuteSeconds(fields[3]) orelse {
                    parsed.ignored += 1;
                    continue;
                };
                // Repeats of an undated track are a second apart, which this tool dropped.
                if (at >= undated and at < undated + std.time.s_per_day) {
                    const seen = try repeats.getOrPutValue(arena, try std.mem.join(arena, "\x00", &.{ fields[0], fields[2], fields[3] }), 0);
                    at += seen.value_ptr.*;
                    seen.value_ptr.* += 1;
                }
                try collect(arena, lastfmPlay(fields[0], fields[2], fields[1], at, 59), parsed);
            },
            else => try collect(arena, error.Unusable, parsed),
        }
    }
    // Loved tracks come in the same columns, but never with an album. Taken as plays they would be made up.
    if (dated_rows and !any_album) return error.NotAnImport;
}

/// Unix seconds of `09 Jun 2008, 17:16`.
fn minuteSeconds(text: []const u8) ?i64 {
    var words = std.mem.tokenizeAny(u8, text, " ,:");
    const day = std.fmt.parseInt(u16, words.next() orelse return null, 10) catch return null;
    const name = words.next() orelse return null;
    const month = for ([_][]const u8{ "Jan", "Feb", "Mar", "Apr", "May", "Jun", "Jul", "Aug", "Sep", "Oct", "Nov", "Dec" }, 1..) |known, number| {
        if (std.mem.eql(u8, name, known)) break number;
    } else return null;
    const year = std.fmt.parseInt(u16, words.next() orelse return null, 10) catch return null;
    const hour = std.fmt.parseInt(u16, words.next() orelse return null, 10) catch return null;
    const minute = std.fmt.parseInt(u16, words.next() orelse return null, 10) catch return null;
    if (words.next() != null) return null;
    return dateSeconds(year, @intCast(month), day, @as(i64, hour) * 3600 + @as(i64, minute) * 60); // a month is at most 12
}

/// Unix seconds of `2024-10-03T06:12:48Z`, which may have a fraction.
pub fn utcSeconds(text: []const u8) ?i64 {
    if (text.len < 20 or text[4] != '-' or text[7] != '-' or text[10] != 'T' or text[13] != ':' or text[16] != ':' or text[text.len - 1] != 'Z' or (text.len > 20 and text[19] != '.')) return null;
    const number = struct {
        fn number(digits: []const u8) ?i64 {
            return std.fmt.parseInt(u16, digits, 10) catch null;
        }
    }.number;
    const year = number(text[0..4]) orelse return null;
    const month = number(text[5..7]) orelse return null;
    const day = number(text[8..10]) orelse return null;
    const seconds = (number(text[11..13]) orelse return null) * 3600 + (number(text[14..16]) orelse return null) * 60 + (number(text[17..19]) orelse return null);
    return dateSeconds(year, month, day, seconds);
}

fn dateSeconds(year: i64, month: i64, day: i64, seconds: i64) ?i64 {
    if (year < 1970 or month < 1 or month > 12 or day < 1 or day > 31 or seconds > std.time.s_per_day) return null;
    // Counting years from March puts the leap day last.
    const y = if (month <= 2) year - 1 else year;
    const day_of_year = @divFloor(153 * @mod(month + 9, 12) + 2, 5) + day - 1;
    const days = 365 * y + @divFloor(y, 4) - @divFloor(y, 100) + @divFloor(y, 400) + day_of_year - 719_468;
    return days * std.time.s_per_day + seconds;
}

const Parsed = struct { entries: std.ArrayList(Entry) = .empty, ignored: i32 = 0 };

const parse_options: std.json.ParseOptions = .{ .ignore_unknown_fields = true, .allocate = .alloc_if_needed, .max_value_len = max_file };

/// Reads a JSON array, one JSON object per line, or CSV. Strings point into `file`.
fn parse(arena: Allocator, file: []const u8) error{ OutOfMemory, NotAnImport, TooManyEntries }!Parsed {
    var parsed: Parsed = .{};
    const text = std.mem.trim(u8, if (std.mem.startsWith(u8, file, "\xef\xbb\xbf")) file[3..] else file, " \t\r\n");
    if (std.mem.startsWith(u8, text, "[")) {
        parseArray(arena, text, &parsed) catch |err| {
            if (err == error.OutOfMemory) return error.OutOfMemory;
            if (err == error.TooManyEntries) return error.TooManyEntries;
            parsed = .{};
        };
    } else if (std.mem.startsWith(u8, text, "{")) {
        var lines = std.mem.tokenizeAny(u8, text, "\r\n");
        while (lines.next()) |line| {
            const raw = std.json.parseFromSliceLeaky(Raw, arena, line, parse_options) catch |err| {
                if (err == error.OutOfMemory) return error.OutOfMemory;
                parsed.ignored += 1;
                continue;
            };
            try collect(arena, raw.entry(), &parsed);
        }
    }
    // An artist's name can start with a bracket too, so this comes last.
    if (parsed.entries.items.len == 0) {
        parsed = .{};
        try parseCsv(arena, text, &parsed);
    }
    if (parsed.entries.items.len == 0) return error.NotAnImport;
    return parsed;
}

fn parseArray(arena: Allocator, text: []const u8, parsed: *Parsed) !void {
    const pages = try hasPages(arena, text);
    var scanner: std.json.Scanner = .initCompleteInput(arena, text);
    _ = try scanner.next(); // the opening bracket
    while (try scanner.peekNextTokenType() != .array_end) {
        if (pages) try parsePage(arena, text, &scanner, parsed) else try collect(arena, (try std.json.innerParse(Raw, arena, &scanner, parse_options)).entry(), parsed);
    }
}

/// Whether the array holds pages from Last.fm: lists of tracks, objects around such a list, or the
/// track itself when a page has only one.
fn hasPages(arena: Allocator, text: []const u8) !bool {
    var scanner: std.json.Scanner = .initCompleteInput(arena, text);
    _ = try scanner.next(); // the opening bracket
    switch (try scanner.next()) {
        .array_begin => return true,
        .object_begin => {},
        else => return false,
    }
    while (true) switch (try scanner.nextAlloc(arena, .alloc_if_needed)) {
        .string, .allocated_string => |key| {
            const value = try scanner.peekNextTokenType();
            if (std.mem.eql(u8, key, "track") and (value == .array_begin or value == .object_begin)) return true;
            if (std.mem.eql(u8, key, "artist")) return value == .object_begin;
            try scanner.skipValue();
        },
        else => return false,
    };
}

fn parsePage(arena: Allocator, text: []const u8, scanner: *std.json.Scanner, parsed: *Parsed) !void {
    if (try scanner.peekNextTokenType() == .array_begin) return parseTracks(arena, scanner, parsed);
    const start = scanner.cursor;
    if (try scanner.next() != .object_begin) return error.SyntaxError;
    var is_page = false;
    while (true) switch (try scanner.nextAlloc(arena, .alloc_if_needed)) {
        .string, .allocated_string => |key| if (std.mem.eql(u8, key, "track")) {
            is_page = true;
            try parseTracks(arena, scanner, parsed);
        } else try scanner.skipValue(),
        .object_end => break,
        else => return error.SyntaxError,
    };
    if (!is_page) try collect(arena, (try std.json.parseFromSliceLeaky(LastfmTrack, arena, text[start..scanner.cursor], parse_options)).entry(), parsed);
}

/// Last.fm writes a list of one as the track itself.
fn parseTracks(arena: Allocator, scanner: *std.json.Scanner, parsed: *Parsed) !void {
    const list = try scanner.peekNextTokenType() == .array_begin;
    if (list) _ = try scanner.next();
    while (!list or try scanner.peekNextTokenType() != .array_end) {
        try collect(arena, (try std.json.innerParse(LastfmTrack, arena, scanner, parse_options)).entry(), parsed);
        if (!list) return;
    }
    _ = try scanner.next();
}

fn collect(arena: Allocator, read: error{Unusable}!?Entry, parsed: *Parsed) error{ OutOfMemory, TooManyEntries }!void {
    const entry = read catch {
        parsed.ignored += 1;
        return;
    };
    const found = entry orelse return;
    if (parsed.entries.items.len == max_entries) return error.TooManyEntries;
    try parsed.entries.append(arena, found);
}

pub const Outcome = union(enum) { queued: i64, not_an_import, too_many_entries, too_many };

/// Queues a file for the worker.
pub fn queue(app: *App, arena: Allocator, user_id: i64, file: []const u8) !Outcome {
    const parsed = parse(arena, file) catch |err| switch (err) {
        error.NotAnImport => return .not_an_import,
        error.TooManyEntries => return .too_many_entries,
        error.OutOfMemory => return error.OutOfMemory,
    };
    const entries = parsed.entries.items;
    const conn = try app.pool.acquire();
    defer app.pool.release(conn);
    try conn.begin();
    errdefer db.rollback(conn);
    _ = try conn.exec("select 1 from users where id = $1 for update", .{user_id});
    const Row = struct { id: i64 };
    const total: i32 = @intCast(entries.len + @as(usize, @intCast(parsed.ignored))); // at most the bytes of a file
    const import = try db.one(Row, conn, arena,
        \\insert into imports (user_id, total, ignored)
        \\select $1, $2, $3 where (select count(*) from imports where user_id = $1 and finished_at is null) < $4::int returning id
    , .{ user_id, total, parsed.ignored, @as(i32, max_waiting) }) orelse {
        try conn.rollback();
        return .too_many;
    };
    var seq: i32 = 0;
    var rest: []const Entry = entries;
    while (rest.len > 0) : (seq += 1) {
        const part = rest[0..@min(rest.len, part_entries)];
        rest = rest[part.len..];
        const data = try std.json.Stringify.valueAlloc(app.allocator, part, .{});
        defer app.allocator.free(data);
        _ = try conn.exec("insert into import_parts (import_id, seq, entries, data) values ($1, $2, $3, $4)", .{ import.id, seq, @as(i32, @intCast(part.len)), data }); // at most part_entries
    }
    try conn.commit();
    return .{ .queued = import.id };
}

const Counts = struct { accepted: i32 = 0, duplicates: i32 = 0, ignored: i32 = 0 };

/// Stores one waiting part. False when there is none. The first parts of all files go before any
/// second part, so a large import does not hold up small ones.
pub fn storeNext(app: *App) !bool {
    var arena_state: std.heap.ArenaAllocator = .init(app.allocator);
    defer arena_state.deinit();
    const arena = arena_state.allocator();
    const Part = struct { id: i64, import_id: i64, user_id: i64, entries: i32, attempts: i32, data: []const u8 };
    const part = part: {
        const conn = try app.pool.acquire();
        defer app.pool.release(conn);
        break :part try db.one(Part, conn, arena,
            \\select p.id, p.import_id, i.user_id, p.entries, p.attempts, p.data from import_parts p join imports i on i.id = p.import_id
            \\where p.due_at <= now() order by p.seq, p.id limit 1
        , .{}) orelse return false;
    };
    const counts = storeEntries(app, arena, part.user_id, part.data) catch |err| counts: {
        // First: a failure below would take its place, and the worker would never stop.
        if (err == error.Canceled) return err;
        log.warn("import {d}: {t}", .{ part.import_id, err });
        if (part.attempts + 1 < max_attempts) {
            _ = try app.pool.exec("update import_parts set attempts = attempts + 1, due_at = now() + interval '1 minute' where id = $1", .{part.id});
            return true;
        }
        break :counts Counts{ .ignored = part.entries };
    };
    const conn = try app.pool.acquire();
    defer app.pool.release(conn);
    try conn.begin();
    errdefer db.rollback(conn);
    _ = try conn.exec("delete from import_parts where id = $1", .{part.id});
    _ = try conn.exec(
        \\update imports set accepted = accepted + $2, duplicates = duplicates + $3, ignored = ignored + $4,
        \\  finished_at = case when not exists(select 1 from import_parts where import_id = $1) then now() end where id = $1
    , .{ part.import_id, counts.accepted, counts.duplicates, counts.ignored });
    try conn.commit();
    return true;
}

/// Storing the same entries again changes nothing, so a part cut short is simply taken again.
fn storeEntries(app: *App, arena: Allocator, user_id: i64, data: []const u8) !Counts {
    const entries = try std.json.parseFromSliceLeaky([]const Entry, arena, data, .{});
    var counts: Counts = .{};
    var plays: std.ArrayList(scrobbles.Submission) = .empty;
    for (entries) |entry| if (entry == .play) try plays.append(arena, entry.play);
    if (plays.items.len > 0) for (try scrobbles.submit(app, arena, user_id, .import, plays.items)) |outcome| switch (outcome) {
        .accepted => counts.accepted += 1,
        .duplicate => counts.duplicates += 1,
        else => counts.ignored += 1,
    };
    for (entries) |entry| {
        const stored = switch (entry) {
            .play => continue,
            .love => |love| try storeLove(app, arena, user_id, love.kind, love.name, love.loved_at),
            .correction => |c| stored: {
                const from = c.from.clean(c.kind) orelse break :stored false;
                const to = c.to.clean(c.kind) orelse break :stored false;
                break :stored try corrections.add(app, arena, user_id, c.kind, from, to) == .added;
            },
            .cover => |cover| switch (try covers.setEncoded(app, arena, user_id, cover.name.artist, cover.name.title, cover.image)) {
                .stored => true,
                // The part is tried again later.
                .unavailable => return error.BucketUnavailable,
                else => false,
            },
        };
        if (stored) counts.accepted += 1 else counts.ignored += 1;
    }
    return counts;
}

fn storeLove(app: *App, arena: Allocator, user_id: i64, kind: catalog.Kind, raw: corrections.Name, loved_at: ?i64) !bool {
    const name = raw.clean(kind) orelse return false;
    const now = std.Io.Clock.real.now(app.io).toSeconds();
    const conn = try app.pool.acquire();
    defer app.pool.release(conn);
    const id = try catalog.resolveItem(conn, kind, name.artist, name.title);
    return loves.set(conn, arena, user_id, kind, id, true, if (loved_at) |at| if (at > 0 and at <= now) at else null else null);
}

test "a value of the wrong type is skipped, not built" {
    var buffer: [128 * 1024]u8 = undefined;
    var fixed: std.heap.FixedBufferAllocator = .init(&buffer);
    const nested: [50_000]u8 = @splat('[');
    const closed: [50_000]u8 = @splat(']');
    for ([_][]const u8{ "listened_at", "duration_ms", "additional_info" }) |field| {
        fixed.reset();
        const file = try std.mem.concat(std.testing.allocator, u8, &.{ "{\"artist\":\"A\",\"title\":\"T\",\"", field, "\":", &nested, &closed, "}" });
        defer std.testing.allocator.free(file);
        try std.testing.expectError(error.NotAnImport, parse(fixed.allocator(), file));
    }
}

test "lastfm-to-csv's times are read as UTC" {
    try std.testing.expectEqual(1_213_031_760, minuteSeconds("09 Jun 2008, 17:16"));
    try std.testing.expectEqual(1_213_031_760, minuteSeconds("9 Jun 2008, 17:16"));
    try std.testing.expectEqual(undated, minuteSeconds("13 Feb 2005, 10:20"));
    for ([_][]const u8{ "", "9 Jun 2008", "9 Foo 2008, 17:16", "9 Jun 2008, 17:16:10", "99999 Jun 2008, 17:16" }) |bad| try std.testing.expectEqual(null, minuteSeconds(bad));
}

test "Spotify's times are read as UTC" {
    try std.testing.expectEqual(1_727_935_968, utcSeconds("2024-10-03T06:12:48Z"));
    try std.testing.expectEqual(1_709_164_800, utcSeconds("2024-02-29T00:00:00Z"));
    try std.testing.expectEqual(1_709_251_200, utcSeconds("2024-03-01T00:00:00Z"));
    try std.testing.expectEqual(0, utcSeconds("1970-01-01T00:00:00Z"));
    try std.testing.expectEqual(null, utcSeconds("2024-13-01T00:00:00Z"));
    try std.testing.expectEqual(null, utcSeconds("2024-10-03 06:12"));
}
