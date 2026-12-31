// Package taste tells who listens alike, and what to hear next.
//
// A user's taste is two unit vectors over the last 365 days of plays: one over artists and one over
// genres. Loving something counts as ten more plays of it, whenever that was. Shared taste is
// 100 * (0.6 * artist cosine + 0.4 * genre cosine).
package taste

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"

	"github.com/fmtracker/femme/internal/app"
	"github.com/fmtracker/femme/internal/db"
)

const (
	// minPlays is where a percentage starts: below it would be noise.
	minPlays            = 20
	keptNeighbours      = 50
	keptRecommendations = 100
)

// Similarity is the shared taste of two users computed from their scrobbles now, nil under 20 plays
// for either.
func Similarity(ctx context.Context, q *db.Queries, a, b int64) (*float64, error) {
	return q.TasteSimilarity(ctx, db.TasteSimilarityParams{A: a, B: b, MinPlays: minPlays})
}

// Refresh recomputes the user's vectors, neighbours, recommendations and badges in one transaction.
func Refresh(ctx context.Context, a *app.App, userID int64) error {
	conn, err := a.Acquire(ctx)
	if err != nil {
		return err
	}
	defer conn.Release()
	tx, err := conn.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	q := db.New(tx)
	// Held shared by every refresh and exclusively by a privacy change, so no refresh can commit what it
	// read about a user who has since turned private. Taken before any row lock.
	if err := q.TasteSharePrivacyLock(ctx); err != nil {
		return err
	}
	// Before reading any play, so a scrobble arriving meanwhile waits and marks the user dirty again afterwards.
	isPrivate, err := q.TasteBegin(ctx, userID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if err := storeVectors(ctx, q, userID); err != nil {
		return err
	}
	if err := storeNeighbours(ctx, q, userID, isPrivate); err != nil {
		return err
	}
	if err := storeRecommendations(ctx, q, userID); err != nil {
		return err
	}
	if err := q.BadgesClear(ctx, userID); err != nil {
		return err
	}
	if err := q.BadgesStore(ctx, userID); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// RefreshDue refreshes one user whose listening changed and whose last refresh is over an hour old.
// It reports whether there was one.
func RefreshDue(ctx context.Context, a *app.App) (bool, error) {
	due, err := a.Queries().TasteDue(ctx)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if err := Refresh(ctx, a, due); err != nil {
		// First: a failure below would take its place, and the worker would never stop.
		if ctx.Err() != nil {
			return false, ctx.Err()
		}
		// Back to the end of the line, so one failing user cannot hold up the rest.
		if postponed := a.Queries().TastePostpone(ctx, due); postponed != nil {
			return false, postponed
		}
		return false, err
	}
	return true, nil
}

// CountGenres stores what the genre pages would otherwise count from every play: the plays of each
// artist and the genres related to each genre. It reports whether the last count was over ten minutes old.
func CountGenres(ctx context.Context, a *app.App) (bool, error) {
	if fresh, err := a.Queries().TasteCounted(ctx); err != nil || fresh {
		return false, err
	}
	conn, err := a.Acquire(ctx)
	if err != nil {
		return false, err
	}
	defer conn.Release()
	tx, err := conn.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	q := db.New(tx)
	if err := q.TasteRelateGenres(ctx); err != nil {
		return false, err
	}
	if err := q.TasteHoldCounts(ctx); err != nil {
		return false, err
	}
	if err := q.TasteCountArtists(ctx); err != nil {
		return false, err
	}
	return true, tx.Commit(ctx)
}

func storeVectors(ctx context.Context, q *db.Queries, userID int64) error {
	if err := q.TasteClearArtists(ctx, userID); err != nil {
		return err
	}
	if err := q.TasteStoreArtists(ctx, userID); err != nil {
		return err
	}
	if err := q.TasteClearGenres(ctx, userID); err != nil {
		return err
	}
	return q.TasteStoreGenres(ctx, userID)
}

// storeNeighbours keeps the best of the 200 public users closest by artists and the 200 closest by
// the user's top genres.
func storeNeighbours(ctx context.Context, q *db.Queries, userID int64, isPrivate bool) error {
	if err := q.TasteClearNeighbours(ctx, userID); err != nil || isPrivate {
		return err
	}
	return q.TasteStoreNeighbours(ctx, db.TasteStoreNeighboursParams{UserID: userID, MinPlays: minPlays, Kept: keptNeighbours})
}

// storeRecommendations keeps the 100 best artists and tracks the user neither played nor loves. One
// half of a score is the cosine between the user's genres and the item's; the other is how much
// similar users play it, relative to their favourite. A score is their mean, or the genre part alone
// for a user without neighbours.
func storeRecommendations(ctx context.Context, q *db.Queries, userID int64) error {
	if err := q.TasteClearRecommendations(ctx, userID); err != nil {
		return err
	}
	if err := q.TasteRecommendArtists(ctx, db.TasteRecommendArtistsParams{UserID: userID, Kept: keptRecommendations}); err != nil {
		return err
	}
	return q.TasteRecommendTracks(ctx, db.TasteRecommendTracksParams{UserID: userID, Kept: keptRecommendations})
}
