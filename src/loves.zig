//! The only writer of loves: the artists, albums and tracks a user marked as favourites.
const std = @import("std");
const pg = @import("pg");
const db = @import("db/db.zig");
const Kind = @import("catalog.zig").Kind;

/// Loves the item, or stops loving it. Repeating either changes nothing and keeps the first date.
/// False when there is no such item to love. `loved_at` is in Unix seconds, null for now.
pub fn set(conn: *pg.Conn, user_id: i64, kind: Kind, item_id: i64, loved: bool, loved_at: ?i64) !bool {
    try conn.begin();
    errdefer db.rollback(conn);
    // Unconditional and first, as for scrobbles: the row lock orders this write against the taste refresh.
    _ = try conn.exec("update users set taste_dirty = true where id = $1", .{user_id});
    if (loved) {
        const exists = switch (kind) {
            inline else => |known| try conn.exec("select 1 from " ++ @tagName(known) ++ " where id = $1", .{item_id}),
        };
        if ((exists orelse 0) == 0) {
            try conn.rollback();
            return false;
        }
        _ = try conn.exec("insert into loves (user_id, kind, item_id, loved_at) values ($1, $2, $3, coalesce(to_timestamp($4::bigint), now())) on conflict do nothing", .{ user_id, @tagName(kind), item_id, loved_at });
    } else {
        _ = try conn.exec("delete from loves where user_id = $1 and kind = $2 and item_id = $3", .{ user_id, @tagName(kind), item_id });
    }
    try conn.commit();
    return true;
}
