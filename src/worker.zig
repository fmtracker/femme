//! `femme worker`: the only process that talks to MusicBrainz. It also stores imports, reads
//! the plays of connected accounts and looks after the bucket.
const std = @import("std");
const App = @import("app.zig").App;
const Enricher = @import("enrich.zig").Enricher;
const connections = @import("connections.zig");
const imports = @import("imports.zig");
const objects = @import("objects.zig");
const taste = @import("taste.zig");

const log = std.log.scoped(.worker);

pub const Options = struct {
    /// Sleep when there is nothing to do.
    idle: std.Io.Duration = .fromSeconds(5),
    /// Between attempts while another worker holds the lock.
    lock_retry: std.Io.Duration = .fromSeconds(30),
};

/// Stores waiting imports for a few seconds, then lets the other work have its turn.
fn storeImports(app: *App) !bool {
    const start = std.Io.Timestamp.now(app.io, .awake);
    var stored = false;
    while (try imports.storeNext(app)) {
        stored = true;
        if (start.untilNow(app.io, .awake).toMilliseconds() > 5000) break;
    }
    return stored;
}

/// Reads connected accounts for a few seconds. Resets the arena after each.
fn readConnections(app: *App, arena: *std.heap.ArenaAllocator) !bool {
    const start = std.Io.Timestamp.now(app.io, .awake);
    var worked = false;
    while (try connections.readNext(app, arena.allocator())) {
        _ = arena.reset(.retain_capacity);
        worked = true;
        if (start.untilNow(app.io, .awake).toMilliseconds() > 5000) break;
    }
    return worked;
}

/// Runs until canceled, or until the connection holding the lock drops.
pub fn run(app: *App, options: Options) !void {
    // Held for the whole run, so only one worker calls MusicBrainz.
    const lock = try app.pool.acquire();
    defer app.pool.release(lock);
    while (true) {
        var row = (try lock.row("select pg_try_advisory_lock(72178)", .{})).?;
        const locked = try row.get(bool, 0);
        try row.deinit();
        if (locked) break;
        try app.io.sleep(options.lock_retry, .awake);
    }
    // The pool keeps the session open, so the lock must be given back explicitly.
    defer _ = lock.exec("select pg_advisory_unlock(72178)", .{}) catch |err| log.warn("unlock failed: {t}", .{err});

    if (app.config.connections_key == null) log.warn("FEMME_CONNECTIONS_KEY is not set, so no plays of connected accounts are read", .{});

    var enricher: Enricher = .init(app);
    var tidier: objects.Tidier = .{};
    var arena: std.heap.ArenaAllocator = .init(app.allocator);
    defer arena.deinit();
    while (true) {
        // Fails once the lock's session is gone, and another worker may have taken over.
        _ = try lock.exec("select 1", .{});
        _ = arena.reset(.retain_capacity);
        app.settings.refresh(app);
        var worked = false;
        // First, as lookups at MusicBrainz are slow.
        if (readConnections(app, &arena)) |read| {
            worked = worked or read;
        } else |err| {
            if (err == error.Canceled) return error.Canceled;
            log.warn("connections: {t}", .{err});
        }
        if (try enricher.tick(arena.allocator())) worked = true;
        if (taste.refreshDue(app, arena.allocator())) |refreshed| {
            worked = worked or refreshed;
        } else |err| {
            if (err == error.Canceled) return error.Canceled;
            log.warn("taste refresh failed: {t}", .{err});
        }
        if (storeImports(app)) |stored| {
            worked = worked or stored;
        } else |err| {
            if (err == error.Canceled) return error.Canceled;
            log.warn("import failed: {t}", .{err});
        }
        if (tidier.tick(app, arena.allocator())) |tidied| {
            worked = worked or tidied;
        } else |err| {
            if (err == error.Canceled) return error.Canceled;
            log.warn("bucket: {t}", .{err});
        }
        if (!worked) try app.io.sleep(options.idle, .awake);
    }
}
