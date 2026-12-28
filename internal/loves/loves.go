// Package loves is the only writer of loves: the artists, albums and tracks a user marked as
// favourites.
package loves

import (
	"context"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/fmtracker/femme/internal/catalog"
	"github.com/fmtracker/femme/internal/corrections"
	"github.com/fmtracker/femme/internal/db"
)

// Set loves the item, or stops loving it. The user's corrections decide which item that is.
// Repeating either changes nothing and keeps the first date. False when there is no such item to
// love. lovedAt is in Unix seconds, nil for now.
func Set(ctx context.Context, conn *pgxpool.Conn, userID int64, kind catalog.Kind, itemID int64, loved bool, lovedAt *int64) (bool, error) {
	tx, err := conn.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer tx.Rollback(ctx)
	q := db.New(tx)
	// Unconditional and first, as for scrobbles: the row lock orders this write against the taste refresh.
	if err := q.LovesTouchUser(ctx, userID); err != nil {
		return false, err
	}
	id, err := corrections.Current(ctx, q, userID, kind, itemID)
	if err != nil {
		return false, err
	}
	if id == nil {
		return !loved, nil
	}
	if loved {
		err = q.LovesAdd(ctx, db.LovesAddParams{UserID: userID, Kind: string(kind), ItemID: *id, LovedAt: lovedAt})
	} else {
		err = q.LovesRemove(ctx, db.LovesRemoveParams{UserID: userID, Kind: string(kind), ItemID: *id})
	}
	if err != nil {
		return false, err
	}
	return true, tx.Commit(ctx)
}
