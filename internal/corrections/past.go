package corrections

import (
	"context"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/fmtracker/femme/internal/catalog"
	"github.com/fmtracker/femme/internal/db"
)

// Moves are ids to replace, each once, and what with.
type Moves struct{ Old, New []int64 }

// MovesOf takes the result of a query for the old and the new id of each.
func MovesOf[T ~struct{ Old, New int64 }](rows []T, err error) (Moves, error) {
	ids := Moves{Old: make([]int64, len(rows)), New: make([]int64, len(rows))}
	for i, row := range rows {
		pair := struct{ Old, New int64 }(row)
		ids.Old[i], ids.New[i] = pair.Old, pair.New
	}
	return ids, err
}

// FixPast moves everything of the user that a rule renames. Nothing is left for a second run.
func FixPast(ctx context.Context, conn *pgxpool.Conn, userID int64) error {
	q := db.New(conn)
	// Catalog rows come first and outside the transaction, as for scrobbles. They are sorted, so two
	// of these at once cannot deadlock.
	for _, create := range []func(context.Context, int64) error{
		q.CorrectionsCreateTrackArtists, q.CorrectionsCreateTracks,
		q.CorrectionsCreateAlbumArtists, q.CorrectionsCreateAlbums,
		q.CorrectionsCreateLovedArtists,
	} {
		if err := create(ctx, userID); err != nil {
			return err
		}
	}

	tx, err := conn.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	q = db.New(tx)
	// Joining artists moves the same plays.
	if err := q.CorrectionsHoldRules(ctx); err != nil {
		return err
	}
	if err := q.CorrectionsTouchTaste(ctx, userID); err != nil {
		return err
	}
	tracks, err := MovesOf(q.CorrectionsTrackMoves(ctx, userID))
	if err != nil {
		return err
	}
	albums, err := MovesOf(q.CorrectionsAlbumMoves(ctx, userID))
	if err != nil {
		return err
	}
	artists, err := MovesOf(q.CorrectionsArtistMoves(ctx, userID))
	if err != nil {
		return err
	}

	if err := moveOwn(ctx, q, userID, catalog.Tracks, tracks); err != nil {
		return err
	}
	if err := moveOwn(ctx, q, userID, catalog.Albums, albums); err != nil {
		return err
	}
	if err := moveOwn(ctx, q, userID, catalog.Artists, artists); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// moveOwn puts the new ids in place of the old ones in what the user has.
func moveOwn(ctx context.Context, q *db.Queries, userID int64, kind catalog.Kind, ids Moves) error {
	if len(ids.Old) == 0 {
		return nil
	}
	switch kind {
	case catalog.Tracks:
		// A play that exists under several of these names counts once, with the album if any has it.
		if err := q.CorrectionsOwnKeepAlbums(ctx, db.CorrectionsOwnKeepAlbumsParams{UserID: userID, Old: ids.Old, New: ids.New}); err != nil {
			return err
		}
		if err := q.CorrectionsOwnDropTwice(ctx, db.CorrectionsOwnDropTwiceParams{UserID: userID, Old: ids.Old, New: ids.New}); err != nil {
			return err
		}
		if err := q.CorrectionsOwnDropCovers(ctx, db.CorrectionsOwnDropCoversParams{UserID: userID, Old: ids.Old, New: ids.New}); err != nil {
			return err
		}
		if err := q.CorrectionsOwnMoveCovers(ctx, db.CorrectionsOwnMoveCoversParams{UserID: userID, Old: ids.Old, New: ids.New}); err != nil {
			return err
		}
		if err := q.CorrectionsOwnMoveTrackPlays(ctx, db.CorrectionsOwnMoveTrackPlaysParams{UserID: userID, Old: ids.Old, New: ids.New}); err != nil {
			return err
		}
		if err := q.CorrectionsOwnMoveTrackPlaying(ctx, db.CorrectionsOwnMoveTrackPlayingParams{UserID: userID, Old: ids.Old, New: ids.New}); err != nil {
			return err
		}
	case catalog.Albums:
		if err := q.CorrectionsOwnMoveAlbumPlays(ctx, db.CorrectionsOwnMoveAlbumPlaysParams{UserID: userID, Old: ids.Old, New: ids.New}); err != nil {
			return err
		}
		if err := q.CorrectionsOwnMoveAlbumPlaying(ctx, db.CorrectionsOwnMoveAlbumPlayingParams{UserID: userID, Old: ids.Old, New: ids.New}); err != nil {
			return err
		}
	}
	if err := movePins(ctx, q, &userID, kind, ids); err != nil {
		return err
	}
	return q.CorrectionsOwnMoveLoves(ctx, db.CorrectionsOwnMoveLovesParams{UserID: userID, Kind: string(kind), Old: ids.Old, New: ids.New})
}

// MoveAll puts the new ids in place of the old ones in what everyone has.
func MoveAll(ctx context.Context, q *db.Queries, kind catalog.Kind, ids Moves) error {
	if len(ids.Old) == 0 {
		return nil
	}
	switch kind {
	case catalog.Tracks:
		// A play that exists under several of these names counts once, with the album if any has it.
		if err := q.CorrectionsAllKeepAlbums(ctx, db.CorrectionsAllKeepAlbumsParams(ids)); err != nil {
			return err
		}
		if err := q.CorrectionsAllDropTwice(ctx, db.CorrectionsAllDropTwiceParams(ids)); err != nil {
			return err
		}
		if err := q.CorrectionsAllDropCovers(ctx, db.CorrectionsAllDropCoversParams(ids)); err != nil {
			return err
		}
		if err := q.CorrectionsAllMoveCovers(ctx, db.CorrectionsAllMoveCoversParams(ids)); err != nil {
			return err
		}
		// A playlist is not one user's history, so only a change for everyone reaches it.
		if err := q.CorrectionsHoldPlaylists(ctx, ids.Old); err != nil {
			return err
		}
		if err := q.CorrectionsDropPlaylistTwice(ctx, db.CorrectionsDropPlaylistTwiceParams(ids)); err != nil {
			return err
		}
		if err := q.CorrectionsMovePlaylistTracks(ctx, db.CorrectionsMovePlaylistTracksParams(ids)); err != nil {
			return err
		}
		if err := q.ProfilesMoveShoutTracks(ctx, db.ProfilesMoveShoutTracksParams(ids)); err != nil {
			return err
		}
		if err := q.CorrectionsAllMoveTrackPlays(ctx, db.CorrectionsAllMoveTrackPlaysParams(ids)); err != nil {
			return err
		}
		if err := q.CorrectionsAllMoveTrackPlaying(ctx, db.CorrectionsAllMoveTrackPlayingParams(ids)); err != nil {
			return err
		}
	case catalog.Albums:
		if err := q.ProfilesMoveShoutAlbums(ctx, db.ProfilesMoveShoutAlbumsParams(ids)); err != nil {
			return err
		}
		if err := q.CorrectionsAllMoveAlbumPlays(ctx, db.CorrectionsAllMoveAlbumPlaysParams(ids)); err != nil {
			return err
		}
		if err := q.CorrectionsAllMoveAlbumPlaying(ctx, db.CorrectionsAllMoveAlbumPlayingParams(ids)); err != nil {
			return err
		}
	}
	if err := movePins(ctx, q, nil, kind, ids); err != nil {
		return err
	}
	return q.CorrectionsAllMoveLoves(ctx, db.CorrectionsAllMoveLovesParams{Kind: string(kind), Old: ids.Old, New: ids.New})
}

// movePins puts the new ids in place of the old ones on the profile of one user, or of everyone.
func movePins(ctx context.Context, q *db.Queries, userID *int64, kind catalog.Kind, ids Moves) error {
	switch kind {
	case catalog.Tracks:
		return q.PinsMoveTracks(ctx, db.PinsMoveTracksParams{Old: ids.Old, New: ids.New, UserID: userID})
	case catalog.Albums:
		if err := q.PinsDropTwice(ctx, db.PinsDropTwiceParams{Old: ids.Old, New: ids.New, UserID: userID}); err != nil {
			return err
		}
		return q.PinsMoveAlbums(ctx, db.PinsMoveAlbumsParams{Old: ids.Old, New: ids.New, UserID: userID})
	}
	return nil
}
