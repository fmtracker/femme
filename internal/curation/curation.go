// Package curation changes artists, albums and tracks as admins do, for everyone. What an admin has
// set, lookups leave alone. An old name keeps leading to its item, or the next play would create it
// again.
package curation

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/fmtracker/femme/internal/catalog"
	"github.com/fmtracker/femme/internal/corrections"
	"github.com/fmtracker/femme/internal/db"
	"github.com/fmtracker/femme/internal/redirects"
)

// MaxGenres is how many genres an item can have.
const MaxGenres = 10

// Changes to an item. Nil leaves something as it is; empty or 0 is for none. The values are valid.
type Changes struct {
	// Name is that of an artist, or the title of an album or track. Never empty.
	Name        *string
	Country     *string
	Mbid        *string
	ReleaseYear *int32
	DurationMs  *int32
	Genres      *[]string
}

// Outcome is what became of a change.
type Outcome string

// The outcomes. Only Done comes with the id of the item that has it all now; Taken means that
// another item has the name.
const (
	OutcomeDone        Outcome = "done"
	OutcomeMissing     Outcome = "missing"
	OutcomeTaken       Outcome = "taken"
	OutcomeOtherArtist Outcome = "other_artist"
	OutcomeSame        Outcome = "same"
)

// GenresOf are the genres of an artist or a track, the heaviest first.
func GenresOf(ctx context.Context, q *db.Queries, kind catalog.Kind, id int64) ([]string, error) {
	if kind == catalog.Artists {
		return q.CurationArtistGenres(ctx, id)
	}
	return q.CurationTrackGenres(ctx, id)
}

// EditArtist changes an artist.
func EditArtist(ctx context.Context, conn *pgxpool.Conn, askedID int64, changes Changes) (id int64, outcome Outcome, err error) {
	q := db.New(conn)
	if id, err = catalog.FollowArtist(ctx, q, askedID); err != nil {
		return 0, "", err
	}
	artist, err := q.CurationArtist(ctx, db.CurationArtistParams{ID: id, Name: changes.Name})
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, OutcomeMissing, nil
	}
	if err != nil {
		return 0, "", err
	}
	heirs, err := q.CurationHeirs(ctx, id)
	if err != nil {
		return 0, "", err
	}
	if !artist.Same {
		renamed, err := renameArtist(ctx, conn, id, artist, &changes)
		if err != nil {
			return 0, "", err
		}
		if renamed == nil {
			return 0, OutcomeTaken, nil
		}
		id = *renamed
	}

	tx, err := conn.Begin(ctx)
	if err != nil {
		return 0, "", err
	}
	defer tx.Rollback(ctx)
	q = db.New(tx)
	// From here on it cannot become another name of one.
	if err := corrections.LockRules(ctx, q); err != nil {
		return 0, "", err
	}
	if id, err = catalog.FollowArtist(ctx, q, id); err != nil {
		return 0, "", err
	}
	if changes.Genres != nil {
		if err := q.CurationHoldArtistListeners(ctx, id); err != nil {
			return 0, "", err
		}
	}
	if err := q.CurationSetArtist(ctx, db.CurationSetArtistParams{ID: id, Name: changes.Name, Country: changes.Country, Mbid: changes.Mbid}); err != nil {
		return 0, "", err
	}
	if changes.Genres != nil {
		// Some may have become others with the new name.
		tracks, err := q.CurationFreeTracks(ctx, db.CurationFreeTracksParams{Ids: heirs, ArtistID: id})
		if err != nil {
			return 0, "", err
		}
		if err := storeGenres(ctx, q, catalog.Artists, []int64{id}, *changes.Genres); err != nil {
			return 0, "", err
		}
		if err := storeGenres(ctx, q, catalog.Tracks, tracks, *changes.Genres); err != nil {
			return 0, "", err
		}
	}
	return id, OutcomeDone, tx.Commit(ctx)
}

// renameArtist returns the artist that has the new name now, or nil when it is another one's. A new
// name is a new artist that this one becomes another name of. It takes along what was known, which
// is added to changes.
func renameArtist(ctx context.Context, conn *pgxpool.Conn, id int64, artist db.CurationArtistRow, changes *Changes) (*int64, error) {
	q := db.New(conn)
	former, err := q.CurationFormerName(ctx, db.CurationFormerNameParams{Name: *changes.Name, ID: id})
	hasFormer := err == nil
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return nil, err
	}
	if !hasFormer && artist.Taken {
		return nil, nil
	}
	if changes.Mbid == nil {
		changes.Mbid = artist.Mbid
	}
	if changes.Country == nil {
		changes.Country = artist.Country
	}
	if changes.Genres == nil {
		genres, err := GenresOf(ctx, q, catalog.Artists, id)
		if err != nil {
			return nil, err
		}
		changes.Genres = &genres
	}
	if hasFormer {
		// Going back to a name it had: that one gets its own again first, and then takes everything.
		if split, err := redirects.Split(ctx, conn, former); err != nil || !split {
			return nil, err
		}
	}
	return redirects.Merge(ctx, conn, id, *changes.Name)
}

// storeGenres replaces the genres of ids, the first one weighing most.
func storeGenres(ctx context.Context, q *db.Queries, kind catalog.Kind, ids []int64, genres []string) error {
	if err := q.CurationCreateGenres(ctx, genres); err != nil {
		return err
	}
	if kind == catalog.Artists {
		if err := q.CurationDropArtistGenres(ctx, ids); err != nil {
			return err
		}
		return q.CurationAddArtistGenres(ctx, db.CurationAddArtistGenresParams{Ids: ids, Genres: genres})
	}
	if err := q.CurationDropTrackGenres(ctx, ids); err != nil {
		return err
	}
	return q.CurationAddTrackGenres(ctx, db.CurationAddTrackGenresParams{Ids: ids, Genres: genres})
}

// holdListeners takes the users with a play or love that a change of the album or track reaches,
// first in its transaction.
func holdListeners(ctx context.Context, q *db.Queries, kind catalog.Kind, id int64) error {
	if kind == catalog.Albums {
		return q.CurationHoldAlbumListeners(ctx, id)
	}
	return q.CurationHoldTrackListeners(ctx, id)
}

// EditTitle changes an album or a track.
func EditTitle(ctx context.Context, conn *pgxpool.Conn, kind catalog.Kind, id int64, changes Changes) (int64, Outcome, error) {
	tx, err := conn.Begin(ctx)
	if err != nil {
		return 0, "", err
	}
	defer tx.Rollback(ctx)
	q := db.New(tx)
	// Joining artists takes the same rows in another order.
	if err := corrections.LockRules(ctx, q); err != nil {
		return 0, "", err
	}
	if changes.Genres != nil {
		if err := holdListeners(ctx, q, kind, id); err != nil {
			return 0, "", err
		}
	}
	item, err := holdTitle(ctx, q, kind, id, changes.Name)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, OutcomeMissing, nil
	}
	if err != nil {
		return 0, "", err
	}
	if !item.Same {
		taken, err := isTaken(ctx, q, kind, db.CurationTrackTakenParams{ArtistID: item.ArtistID, Title: *changes.Name, ID: id})
		if err != nil {
			return 0, "", err
		}
		if taken {
			return 0, OutcomeTaken, nil
		}
		// Going back to an old title.
		if err := q.CurationDropAlias(ctx, db.CurationDropAliasParams{Kind: string(kind), ArtistID: item.ArtistID, Title: *changes.Name}); err != nil {
			return 0, "", err
		}
		if err := keepTitle(ctx, q, kind, id, id); err != nil {
			return 0, "", err
		}
	}
	if kind == catalog.Albums {
		err = q.CurationSetAlbum(ctx, db.CurationSetAlbumParams{ID: id, Title: changes.Name, Mbid: changes.Mbid, ReleaseYear: changes.ReleaseYear, DurationMs: changes.DurationMs})
	} else {
		err = q.CurationSetTrack(ctx, db.CurationSetTrackParams{ID: id, Title: changes.Name, Mbid: changes.Mbid, ReleaseYear: changes.ReleaseYear, DurationMs: changes.DurationMs})
	}
	if err != nil {
		return 0, "", err
	}
	if kind == catalog.Tracks && changes.Genres != nil {
		if err := storeGenres(ctx, q, catalog.Tracks, []int64{id}, *changes.Genres); err != nil {
			return 0, "", err
		}
	}
	return id, OutcomeDone, tx.Commit(ctx)
}

func holdTitle(ctx context.Context, q *db.Queries, kind catalog.Kind, id int64, title *string) (db.CurationHoldTrackRow, error) {
	if kind == catalog.Albums {
		row, err := q.CurationHoldAlbum(ctx, db.CurationHoldAlbumParams{ID: id, Title: title})
		return db.CurationHoldTrackRow(row), err
	}
	return q.CurationHoldTrack(ctx, db.CurationHoldTrackParams{ID: id, Title: title})
}

func isTaken(ctx context.Context, q *db.Queries, kind catalog.Kind, title db.CurationTrackTakenParams) (bool, error) {
	if kind == catalog.Albums {
		return q.CurationAlbumTaken(ctx, db.CurationAlbumTakenParams(title))
	}
	return q.CurationTrackTaken(ctx, title)
}

// keepTitle makes the title that id has now lead to into from here on.
func keepTitle(ctx context.Context, q *db.Queries, kind catalog.Kind, id, into int64) error {
	if kind == catalog.Albums {
		return q.CurationKeepAlbumTitle(ctx, db.CurationKeepAlbumTitleParams{ID: id, IntoID: into})
	}
	return q.CurationKeepTrackTitle(ctx, db.CurationKeepTrackTitleParams{ID: id, IntoID: into})
}

// MergeArtist makes one artist another name of the other.
func MergeArtist(ctx context.Context, conn *pgxpool.Conn, askedFrom, askedInto int64) (id int64, outcome Outcome, err error) {
	q := db.New(conn)
	from, err := catalog.FollowArtist(ctx, q, askedFrom)
	if err != nil {
		return 0, "", err
	}
	into, err := catalog.FollowArtist(ctx, q, askedInto)
	if err != nil {
		return 0, "", err
	}
	if from == into {
		return 0, OutcomeSame, nil
	}
	right, err := q.CurationArtistName(ctx, into)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, OutcomeMissing, nil
	}
	if err != nil {
		return 0, "", err
	}
	to, err := redirects.Merge(ctx, conn, from, right)
	if err != nil {
		return 0, "", err
	}
	if to == nil {
		return 0, OutcomeMissing, nil
	}
	return *to, OutcomeDone, nil
}

// MergeTitle makes one album or track part of another one of its artist: plays, loves, covers and
// playlists.
func MergeTitle(ctx context.Context, conn *pgxpool.Conn, kind catalog.Kind, from, into int64) (id int64, outcome Outcome, err error) {
	if from == into {
		return 0, OutcomeSame, nil
	}
	tx, err := conn.Begin(ctx)
	if err != nil {
		return 0, "", err
	}
	defer tx.Rollback(ctx)
	q := db.New(tx)
	artistsOf, hold, remove := q.CurationTrackArtists, q.CurationHoldTracks, q.CurationDeleteTrack
	if kind == catalog.Albums {
		artistsOf, hold, remove = q.CurationAlbumArtists, q.CurationHoldAlbums, q.CurationDeleteAlbum
	}
	ids := corrections.Moves{Old: []int64{from}, New: []int64{into}}
	both := []int64{from, into}
	if err := corrections.LockRules(ctx, q); err != nil {
		return 0, "", err
	}
	// The users first, as in every write.
	if err := holdListeners(ctx, q, kind, from); err != nil {
		return 0, "", err
	}
	artists, err := artistsOf(ctx, both)
	if err != nil {
		return 0, "", err
	}
	if len(artists) != 2 {
		return 0, OutcomeMissing, nil
	}
	if artists[0] != artists[1] {
		return 0, OutcomeOtherArtist, nil
	}
	// Then the artist and the titles, in the order in which a play takes them. Nothing else changes a title meanwhile.
	// shortcut: a play that found the old id just before this fails once and is sent again; name it anew if players start to lose plays.
	if err := q.CurationHoldArtist(ctx, artists[0]); err != nil {
		return 0, "", err
	}
	if err := hold(ctx, both); err != nil {
		return 0, "", err
	}
	if err := corrections.MoveAll(ctx, q, kind, ids); err != nil {
		return 0, "", err
	}
	if err := redirects.MoveSet(ctx, q, kind, ids); err != nil {
		return 0, "", err
	}
	if err := keepTitle(ctx, q, kind, from, into); err != nil {
		return 0, "", err
	}
	if err := remove(ctx, from); err != nil {
		return 0, "", err
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, "", err
	}
	if kind == catalog.Tracks {
		if err := redirects.DropRecommendations(ctx, conn, nil, ids.Old); err != nil {
			return 0, "", err
		}
	}
	return into, OutcomeDone, nil
}

// LookUp lets lookups change an artist or a track again, and the next one comes soon. False when
// there is none.
func LookUp(ctx context.Context, q *db.Queries, kind catalog.Kind, askedID int64) (bool, error) {
	if kind != catalog.Artists {
		n, err := q.CurationLookUpTrack(ctx, askedID)
		return n == 1, err
	}
	id, err := catalog.FollowArtist(ctx, q, askedID)
	if err != nil {
		return false, err
	}
	n, err := q.CurationLookUpArtist(ctx, id)
	return n == 1, err
}
