// Package redirects joins an artist that is here under several names, for everyone.
package redirects

import (
	"context"
	"errors"
	"slices"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/fmtracker/femme/internal/catalog"
	"github.com/fmtracker/femme/internal/corrections"
	"github.com/fmtracker/femme/internal/db"
	"github.com/fmtracker/femme/internal/logx"
	"github.com/fmtracker/femme/internal/text"
)

// Join redirects every artist with this MusicBrainz id to the one called name, the name MusicBrainz
// uses. An id alone is not enough, since it comes from matching one track: the other name must be
// one of aliases or name too, apart from punctuation. Split takes them apart again.
func Join(ctx context.Context, conn *pgxpool.Conn, mbid, name string, aliases []string) error {
	right, ok := text.Clean(name)
	if !ok {
		return nil
	}
	known, err := db.New(conn).RedirectsKnown(ctx, db.RedirectsKnownParams{Mbid: mbid, Name: right, Aliases: aliases})
	if err != nil {
		return err
	}
	if known < 2 {
		return settle(ctx, conn, right)
	}

	tx, err := conn.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	q := db.New(tx)
	if err := corrections.LockRules(ctx, q); err != nil {
		return err
	}
	others, err := q.RedirectsOthers(ctx, db.RedirectsOthersParams{Mbid: mbid, Name: right, Aliases: aliases})
	if err != nil {
		return err
	}
	old, names := make([]int64, len(others)), make([]string, len(others))
	for i, artist := range others {
		old[i], names[i] = artist.ID, artist.Name
	}
	to, err := absorb(ctx, conn, tx, right, &mbid, old, names)
	if err != nil || to == nil {
		return err
	}
	return settle(ctx, conn, right)
}

// absorb makes every artist of old, called names, another name of the one called right, which is
// created when it is missing. Commits the transaction that the caller began with LockRules. Nil, and
// nothing to keep, when the name is itself another name of one, or belongs to another mbid.
func absorb(ctx context.Context, conn *pgxpool.Conn, tx pgx.Tx, right string, mbid *string, old []int64, names []string) (*int64, error) {
	q := db.New(tx)
	// A rule for the right name counts for these plays from now on.
	named := slices.Concat(names, []string{right})

	// The users first, as every write takes them: all who have anything of these artists or a rule
	// for them. A write of theirs that read its rules already starts over, as after a correction.
	if err := q.RedirectsHoldUsers(ctx, db.RedirectsHoldUsersParams{Old: old, Names: named}); err != nil {
		return nil, err
	}
	// It may be here under its other names only.
	if err := q.RedirectsCreateArtist(ctx, db.RedirectsCreateArtistParams{Name: right, Mbid: mbid}); err != nil {
		return nil, err
	}
	to, err := q.RedirectsTarget(ctx, db.RedirectsTargetParams{Name: right, Mbid: mbid, Old: old})
	if errors.Is(err, pgx.ErrNoRows) {
		// Another artist can have the name. Then nothing is joined.
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	// Then the artists: what anyone else plays by them waits, and is named again.
	if err := q.RedirectsHoldArtists(ctx, old); err != nil {
		return nil, err
	}

	// Looked up again if this is cut short after the commit.
	if err := q.RedirectsLookUpAgain(ctx, to.ID); err != nil {
		return nil, err
	}
	// Only an admin, who gives no id, joins what was kept apart.
	if mbid == nil {
		if err := q.RedirectsAllowJoining(ctx, to.ID); err != nil {
			return nil, err
		}
	}
	if err := q.RedirectsPoint(ctx, db.RedirectsPointParams{ID: to.ID, Old: old}); err != nil {
		return nil, err
	}
	goneTracks, err := absorbTitles(ctx, q, catalog.Tracks, to.ID, old)
	if err != nil {
		return nil, err
	}
	if _, err := absorbTitles(ctx, q, catalog.Albums, to.ID, old); err != nil {
		return nil, err
	}
	if err := q.RedirectsRetryTracks(ctx, to.ID); err != nil {
		return nil, err
	}
	if err := q.RedirectsRecordArtistLoves(ctx, old); err != nil {
		return nil, err
	}
	ids := corrections.Moves{Old: old, New: make([]int64, len(old))}
	for i := range ids.New {
		ids.New[i] = to.ID
	}
	if err := corrections.MoveAll(ctx, q, catalog.Artists, ids); err != nil {
		return nil, err
	}
	if err := MoveSet(ctx, q, catalog.Artists, ids); err != nil {
		return nil, err
	}
	if err := q.RedirectsDropTaste(ctx, old); err != nil {
		return nil, err
	}
	if err := q.RedirectsDropGenres(ctx, old); err != nil {
		return nil, err
	}

	users, err := q.RedirectsRuled(ctx, named)
	if err != nil {
		return nil, err
	}
	for _, user := range users {
		for _, from := range names {
			if err := corrections.ArtistJoined(ctx, q, user, from, to.Name); err != nil {
				return nil, err
			}
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	logx.Info("redirects", "joined %d other names of artist %d", len(old), to.ID)
	return &to.ID, DropRecommendations(ctx, conn, old, goneTracks)
}

// absorbTitles gives the albums or tracks of the artists old to the artist id. Returns those that
// became another one, as both artists can have the title.
func absorbTitles(ctx context.Context, q *db.Queries, kind catalog.Kind, id int64, old []int64) ([]int64, error) {
	recordPlays, recordLoves, remove := q.RedirectsRecordTrackPlays, q.RedirectsRecordTrackLoves, q.RedirectsDeleteTracks
	if kind == catalog.Albums {
		recordPlays, recordLoves, remove = q.RedirectsRecordAlbumPlays, q.RedirectsRecordAlbumLoves, q.RedirectsDeleteAlbums
	}
	if err := recordPlays(ctx, old); err != nil {
		return nil, err
	}
	if err := recordLoves(ctx, old); err != nil {
		return nil, err
	}
	twice, err := sameTitles(ctx, q, kind, id, old)
	if err != nil {
		return nil, err
	}
	if err := corrections.MoveAll(ctx, q, kind, twice); err != nil {
		return nil, err
	}
	if err := MoveSet(ctx, q, kind, twice); err != nil {
		return nil, err
	}
	if err := remove(ctx, twice.Old); err != nil {
		return nil, err
	}
	if kind == catalog.Albums {
		err = q.RedirectsMoveAlbums(ctx, db.RedirectsMoveAlbumsParams{ID: id, Old: old})
	} else {
		err = q.RedirectsMoveTracks(ctx, db.RedirectsMoveTracksParams{ID: id, Old: old})
	}
	if err != nil {
		return nil, err
	}
	if err := q.RedirectsMoveAliases(ctx, db.RedirectsMoveAliasesParams{ID: id, Kind: string(kind), Old: old}); err != nil {
		return nil, err
	}
	return twice.Old, q.RedirectsDropAliases(ctx, db.RedirectsDropAliasesParams{Kind: string(kind), Old: old})
}

func sameTitles(ctx context.Context, q *db.Queries, kind catalog.Kind, id int64, old []int64) (corrections.Moves, error) {
	if kind == catalog.Albums {
		return corrections.MovesOf(q.RedirectsSameAlbums(ctx, db.RedirectsSameAlbumsParams{ID: id, Old: old}))
	}
	return corrections.MovesOf(q.RedirectsSameTracks(ctx, db.RedirectsSameTracksParams{ID: id, Old: old}))
}

// Merge is how an admin makes the artist id another name of the one called right, whatever
// MusicBrainz says. Nil when that name leads to another artist already, or to this one.
func Merge(ctx context.Context, conn *pgxpool.Conn, id int64, right string) (*int64, error) {
	tx, err := conn.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	q := db.New(tx)
	if err := corrections.LockRules(ctx, q); err != nil {
		return nil, err
	}
	name, err := q.RedirectsName(ctx, id)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	to, err := absorb(ctx, conn, tx, right, nil, []int64{id}, []string{name})
	if err != nil || to == nil {
		return nil, err
	}
	return to, settle(ctx, conn, right)
}

// MoveSet takes along what admins gave to items that become others: their old titles and their
// pictures.
func MoveSet(ctx context.Context, q *db.Queries, kind catalog.Kind, ids corrections.Moves) error {
	if len(ids.Old) == 0 {
		return nil
	}
	if kind != catalog.Artists {
		if err := q.RedirectsLeadAliases(ctx, db.RedirectsLeadAliasesParams{Kind: string(kind), Old: ids.Old, New: ids.New}); err != nil {
			return err
		}
	}
	if kind == catalog.Tracks {
		return nil
	}
	if err := q.RedirectsMovePictures(ctx, db.RedirectsMovePicturesParams{Kind: string(kind), Old: ids.Old, New: ids.New}); err != nil {
		return err
	}
	return q.RedirectsDropPictures(ctx, db.RedirectsDropPicturesParams{Kind: string(kind), Old: ids.Old})
}

// DropRecommendations is on its own, since these can be anyone's: a user who turns private deletes
// some of the same.
func DropRecommendations(ctx context.Context, conn *pgxpool.Conn, artists, tracks []int64) error {
	tx, err := conn.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	q := db.New(tx)
	if err := q.RedirectsHoldPrivacy(ctx); err != nil {
		return err
	}
	if err := q.RedirectsDropRecommendations(ctx, db.RedirectsDropRecommendationsParams{Artists: artists, Tracks: tracks}); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// settle applies the rules of users to the plays that came to the artist name by joining. Nothing is
// left for a second run.
func settle(ctx context.Context, conn *pgxpool.Conn, name string) error {
	users, err := db.New(conn).RedirectsToSettle(ctx, name)
	if err != nil {
		return err
	}
	for _, user := range users {
		if err := corrections.FixPast(ctx, conn, user); err != nil {
			return err
		}
	}
	return nil
}

// Split takes an artist that was joined by mistake apart again, for good. It gets the plays and
// loves back that it had, under the titles they had. Plays sent since then stay, and so do covers
// and changed corrections. False when id is not another name of an artist.
func Split(ctx context.Context, conn *pgxpool.Conn, id int64) (bool, error) {
	tx, err := conn.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer tx.Rollback(ctx)
	q := db.New(tx)
	if err := corrections.LockRules(ctx, q); err != nil {
		return false, err
	}
	other, err := q.RedirectsOf(ctx, id)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	// Before their plays and loves, as in every write.
	if err := q.RedirectsHoldJoinedUsers(ctx, id); err != nil {
		return false, err
	}
	if err := q.RedirectsUndo(ctx, id); err != nil {
		return false, err
	}
	if err := returnTracks(ctx, q, id, other); err != nil {
		return false, err
	}
	if err := returnAlbums(ctx, q, id, other); err != nil {
		return false, err
	}
	if err := q.RedirectsReturnArtistLoves(ctx, id); err != nil {
		return false, err
	}
	if err := q.RedirectsForgetPlays(ctx, id); err != nil {
		return false, err
	}
	if err := q.RedirectsForgetLoves(ctx, id); err != nil {
		return false, err
	}
	return true, tx.Commit(ctx)
}

func returnTracks(ctx context.Context, q *db.Queries, id, other int64) error {
	if err := q.RedirectsRestoreTracks(ctx, id); err != nil {
		return err
	}
	renamed, err := q.RedirectsRuledTracks(ctx, db.RedirectsRuledTracksParams{ID: id, Other: other})
	if err != nil {
		return err
	}
	for _, play := range renamed {
		now, err := corrections.Current(ctx, q, play.UserID, catalog.Tracks, play.ID)
		if err != nil {
			return err
		}
		if now == nil {
			continue
		}
		if err := q.RedirectsReturnRuledTracks(ctx, db.RedirectsReturnRuledTracksParams{ID: id, UserID: play.UserID, Now: *now, Title: play.Title}); err != nil {
			return err
		}
	}
	if err := q.RedirectsReturnTracks(ctx, db.RedirectsReturnTracksParams{ID: id, Other: other}); err != nil {
		return err
	}
	return q.RedirectsReturnTrackLoves(ctx, id)
}

func returnAlbums(ctx context.Context, q *db.Queries, id, other int64) error {
	if err := q.RedirectsRestoreAlbums(ctx, id); err != nil {
		return err
	}
	renamed, err := q.RedirectsRuledAlbums(ctx, db.RedirectsRuledAlbumsParams{ID: id, Other: other})
	if err != nil {
		return err
	}
	for _, play := range renamed {
		now, err := corrections.Current(ctx, q, play.UserID, catalog.Albums, play.ID)
		if err != nil {
			return err
		}
		if now == nil {
			continue
		}
		if err := q.RedirectsReturnRuledAlbums(ctx, db.RedirectsReturnRuledAlbumsParams{ID: id, UserID: play.UserID, Now: *now, Title: play.Title}); err != nil {
			return err
		}
	}
	if err := q.RedirectsReturnAlbums(ctx, db.RedirectsReturnAlbumsParams{ID: id, Other: other}); err != nil {
		return err
	}
	return q.RedirectsReturnAlbumLoves(ctx, id)
}
