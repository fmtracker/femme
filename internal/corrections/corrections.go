// Package corrections is the only writer of corrections: names a user wants replaced in everything
// they play.
//
// The rules of a user stay in a form where one pass gives the final name: no rule leads to a name
// that another rule replaces, and album and track rules use artist names that no artist rule
// replaces. What is stored for the user is always what that pass gives, for old plays and new ones.
package corrections

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/fmtracker/femme/internal/app"
	"github.com/fmtracker/femme/internal/catalog"
	"github.com/fmtracker/femme/internal/db"
	"github.com/fmtracker/femme/internal/logx"
	"github.com/fmtracker/femme/internal/text"
)

// ErrUserDeleted means that the user is gone, or that a write lost to new rules twice.
var ErrUserDeleted = errors.New("user deleted")

// Name is an artist, or an album or track by its artist. An artist has no title.
type Name struct {
	Artist string `json:"artist"`
	Title  string `json:"title" femme:"optional"`
}

// Clean returns the name as the catalog takes it, or false when it cannot name a kind.
func (n Name) Clean(kind catalog.Kind) (Name, bool) {
	artist, ok := text.Clean(n.Artist)
	if !ok {
		return Name{}, false
	}
	if kind == catalog.Artists {
		return Name{Artist: artist}, n.Title == ""
	}
	title, ok := text.Clean(n.Title)
	return Name{Artist: artist, Title: title}, ok
}

// State is the user's rules at one moment. Names corrected with them may be stored only while Lock
// agrees.
type State struct {
	Version int32
	Any     bool
}

// Load reads the state.
func Load(ctx context.Context, q *db.Queries, userID int64) (State, error) {
	row, err := q.CorrectionsLoad(ctx, userID)
	if errors.Is(err, pgx.ErrNoRows) {
		err = ErrUserDeleted
	}
	return State(row), err
}

// Lock takes the user's row for a write to their history, first in its transaction: this orders it
// against other writes and the taste refresh. The artists are those of what is about to be stored.
// False when the rules changed since Load, or one of the artists became another name of one.
func Lock(ctx context.Context, q *db.Queries, userID int64, state State, artists []int64) (bool, error) {
	return q.CorrectionsLock(ctx, db.CorrectionsLockParams{UserID: userID, Version: state.Version, Artists: artists})
}

// HoldItem keeps the artist of one item from being joined to others until the transaction ends. Comes after
// the user's row. False when it was joined already, so its tracks and albums may be gone, or the item is gone.
func HoldItem(ctx context.Context, q *db.Queries, kind catalog.Kind, id int64) (bool, error) {
	hold, exists := q.CorrectionsHoldTrackArtist, q.CorrectionsTrackExists
	switch kind {
	case catalog.Artists:
		return isTrue(q.CorrectionsHoldArtist(ctx, id))
	case catalog.Albums:
		hold, exists = q.CorrectionsHoldAlbumArtist, q.CorrectionsAlbumExists
	}
	if held, err := isTrue(hold(ctx, id)); err != nil || !held {
		return false, err
	}
	// On its own, to see what a merge that held the artist has committed.
	n, err := exists(ctx, id)
	return n == 1, err
}

// isTrue turns a missing row into false.
func isTrue(value bool, err error) (bool, error) {
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	return value, err
}

// Retry runs attempt, which gives nil when the rules changed under it. New rules then wait for a
// second run, or a steady stream of them could hold up a large batch forever.
func Retry[T any](ctx context.Context, conn *pgxpool.Conn, userID int64, attempt func() (*T, error)) (T, error) {
	var none T
	if result, err := attempt(); err != nil {
		return none, err
	} else if result != nil {
		return *result, nil
	}
	q := db.New(conn)
	// The pool keeps the session open, so the locks must be given back explicitly.
	unlock := func(end func(context.Context) error) {
		if err := end(context.WithoutCancel(ctx)); err != nil {
			logx.Warn("corrections", "unlock failed: %v", err)
		}
	}
	if err := q.CorrectionsShareRules(ctx); err != nil {
		return none, err
	}
	defer unlock(q.CorrectionsUnshareRules)
	if err := q.CorrectionsTakeTurn(ctx, userID); err != nil {
		return none, err
	}
	defer unlock(func(ctx context.Context) error { return q.CorrectionsEndTurn(ctx, userID) })
	result, err := attempt()
	if err != nil {
		return none, err
	}
	if result == nil {
		return none, ErrUserDeleted
	}
	return *result, nil
}

// LockRules keeps everyone's rules as they are while artists are joined or split, and waits for the
// writes having their turn. Other writes go on. First in its transaction.
func LockRules(ctx context.Context, q *db.Queries) error { return q.CorrectionsLockRules(ctx) }

// Current is the item that id stands for under the user's rules, or nil when there is none. Rules
// cannot change while the caller's transaction has the user's row, which it must take first.
func Current(ctx context.Context, q *db.Queries, userID int64, kind catalog.Kind, id int64) (*int64, error) {
	name, err := find(ctx, q, kind, id)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	rules, err := Load(ctx, q, userID)
	if err != nil {
		return nil, err
	}
	item := catalog.Submission{Artist: name.Artist, Title: name.Title}
	if kind == catalog.Albums {
		item.Title, item.Album = "", &name.Title
	}
	out, err := Apply(ctx, q, userID, rules, item)
	if err != nil {
		return nil, err
	}
	artist, title := out.Artist, out.Title
	if kind == catalog.Albums {
		title = *out.Album
		if out.AlbumArtist != nil {
			artist = *out.AlbumArtist
		}
	}
	found := name.ID
	if rules.Any {
		if found, err = catalog.ResolveItem(ctx, q, kind, artist, title); err != nil {
			return nil, err
		}
	}
	for {
		if held, err := HoldItem(ctx, q, kind, found); err != nil {
			return nil, err
		} else if held {
			return &found, nil
		}
		// Its artist was joined to another meanwhile. The same names lead there now.
		if found, err = catalog.ResolveItem(ctx, q, kind, artist, title); err != nil {
			return nil, err
		}
	}
}

func find(ctx context.Context, q *db.Queries, kind catalog.Kind, id int64) (db.CorrectionsTrackRow, error) {
	switch kind {
	case catalog.Artists:
		row, err := q.CorrectionsArtist(ctx, id)
		return db.CorrectionsTrackRow{ID: row.ID, Artist: row.Artist}, err
	case catalog.Albums:
		row, err := q.CorrectionsAlbum(ctx, id)
		return db.CorrectionsTrackRow(row), err
	}
	return q.CorrectionsTrack(ctx, id)
}

// Apply gives the play under the names its user wants. An album keeps its artist when only the
// track changes.
func Apply(ctx context.Context, q *db.Queries, userID int64, state State, item catalog.Submission) (catalog.Submission, error) {
	items := []catalog.Submission{item}
	err := ApplyAll(ctx, q, userID, state, items)
	return items[0], err
}

// ApplyAll is Apply for each of the items, whose names passed text.Clean, in place.
func ApplyAll(ctx context.Context, q *db.Queries, userID int64, state State, items []catalog.Submission) error {
	if !state.Any || len(items) == 0 {
		return nil
	}
	artists, titles, albums, albumArtists := Columns(items)
	corrected, err := q.CorrectionsApply(ctx, db.CorrectionsApplyParams{
		UserID: userID, Artists: artists, Titles: titles, Albums: albums, AlbumArtists: albumArtists,
	})
	if err != nil {
		return err
	}
	for i, to := range corrected {
		item := &items[i]
		// It identified the track by its old name.
		if item.Artist != to.Artist || item.Title != to.Title {
			item.RecordingMbid = nil
		}
		item.Artist, item.Title, item.Album, item.AlbumArtist = to.Artist, to.Title, to.Album, to.AlbumArtist
	}
	return nil
}

// Columns are the names of the items as one query takes them, where an empty text is none.
func Columns(items []catalog.Submission) (artists, titles, albums, albumArtists []string) {
	columns := make([]string, 4*len(items))
	column := func(i int) []string { return columns[i*len(items) : (i+1)*len(items)] }
	artists, titles, albums, albumArtists = column(0), column(1), column(2), column(3)
	for i, item := range items {
		artists[i], titles[i] = item.Artist, item.Title
		if item.Album != nil {
			albums[i] = *item.Album
		}
		if item.AlbumArtist != nil {
			albumArtists[i] = *item.AlbumArtist
		}
	}
	return artists, titles, albums, albumArtists
}

// Outcome is what became of a new rule.
type Outcome string

// The outcomes. The id is only there with OutcomeAdded.
const (
	OutcomeAdded    Outcome = "added"
	OutcomeSameName Outcome = "same_name"
	OutcomeFull     Outcome = "full"
)

// Add replaces from with to in the user's past plays, loves and covers, and in every play to come.
// Both names passed Clean.
func Add(ctx context.Context, a *app.App, userID int64, kind catalog.Kind, from, to Name) (id int64, outcome Outcome, err error) {
	conn, err := a.Acquire(ctx)
	if err != nil {
		return 0, "", err
	}
	defer conn.Release()
	id, outcome, err = store(ctx, conn, userID, kind, from, to, int32(a.Values().CorrectionsPerUser))
	// The rule counts for new plays from here on. This is repeated by the next correction if cut short.
	if err == nil && outcome == OutcomeAdded {
		err = FixPast(ctx, conn, userID)
	}
	return id, outcome, err
}

func store(ctx context.Context, conn *pgxpool.Conn, userID int64, kind catalog.Kind, from, to Name, most int32) (int64, Outcome, error) {
	tx, err := conn.Begin(ctx)
	if err != nil {
		return 0, "", err
	}
	defer tx.Rollback(ctx)
	q := db.New(tx)
	// Joining artists rewrites rules too.
	if err := q.CorrectionsHoldRules(ctx); err != nil {
		return 0, "", err
	}
	// Before the user's row, which a write holding its turn still needs.
	if err := q.CorrectionsAwaitTurns(ctx, userID); err != nil {
		return 0, "", err
	}
	if err := q.CorrectionsTouch(ctx, userID); err != nil {
		return 0, "", err
	}
	right, err := q.CorrectionsRightNames(ctx, db.CorrectionsRightNamesParams{Old: from.Artist, New: to.Artist})
	if err != nil {
		return 0, "", err
	}
	artists, err := ruledArtists(ctx, q, userID, kind, Name{right.Old, from.Title}, Name{right.New, to.Title})
	if err != nil {
		return 0, "", err
	}
	if artists.Same {
		return 0, OutcomeSameName, nil
	}

	// Going back takes the older rule's place. Any other rule for the new name still counts.
	if err := q.CorrectionsGoBack(ctx, db.CorrectionsGoBackParams{
		UserID: userID, Kind: string(kind), FromArtist: artists.New, FromTitle: to.Title, ToArtist: artists.Old, ToTitle: from.Title,
	}); err != nil {
		return 0, "", err
	}
	id, err := q.CorrectionsStore(ctx, db.CorrectionsStoreParams{
		UserID: userID, Kind: string(kind), FromArtist: artists.Old, FromTitle: from.Title, ToArtist: artists.New, ToTitle: to.Title, Most: most,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, OutcomeFull, nil
	}
	if err != nil {
		return 0, "", err
	}
	if kind == catalog.Artists {
		if err := renameInTitles(ctx, q, userID, artists.Old, artists.New); err != nil {
			return 0, "", err
		}
	}
	if err := unchain(ctx, q, userID); err != nil {
		return 0, "", err
	}
	return id, OutcomeAdded, tx.Commit(ctx)
}

// ruledArtists are the artists of a new rule under the older ones, and whether it would change nothing.
func ruledArtists(ctx context.Context, q *db.Queries, userID int64, kind catalog.Kind, from, to Name) (db.CorrectionsNewTitleRow, error) {
	if kind == catalog.Artists {
		row, err := q.CorrectionsNewArtist(ctx, db.CorrectionsNewArtistParams{UserID: userID, Old: from.Artist, New: to.Artist})
		return db.CorrectionsNewTitleRow(row), err
	}
	return q.CorrectionsNewTitle(ctx, db.CorrectionsNewTitleParams{
		UserID: userID, Old: from.Artist, New: to.Artist, OldTitle: from.Title, NewTitle: to.Title,
	})
}

// Remove forgets one rule. What it renamed keeps its name. False when the user has no such rule.
func Remove(ctx context.Context, conn *pgxpool.Conn, userID, id int64) (bool, error) {
	tx, err := conn.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer tx.Rollback(ctx)
	q := db.New(tx)
	// As in store: a play that read this rule already is named again.
	if err := q.CorrectionsAwaitTurns(ctx, userID); err != nil {
		return false, err
	}
	if err := q.CorrectionsTouch(ctx, userID); err != nil {
		return false, err
	}
	if n, err := q.CorrectionsRemove(ctx, db.CorrectionsRemoveParams{ID: id, UserID: userID}); err != nil || n != 1 {
		return false, err
	}
	return true, tx.Commit(ctx)
}

// renameInTitles makes album and track rules use the name that an artist rule gives.
func renameInTitles(ctx context.Context, q *db.Queries, userID int64, from, to string) error {
	if err := q.CorrectionsTitlesDropTwice(ctx, db.CorrectionsTitlesDropTwiceParams{UserID: userID, Old: from, New: to}); err != nil {
		return err
	}
	if err := q.CorrectionsTitlesFrom(ctx, db.CorrectionsTitlesFromParams{UserID: userID, Old: from, New: to}); err != nil {
		return err
	}
	return q.CorrectionsTitlesTo(ctx, db.CorrectionsTitlesToParams{UserID: userID, Old: from, New: to})
}

func unchain(ctx context.Context, q *db.Queries, userID int64) error {
	// Each round halves the longest chain. What is left after ten goes in a circle.
	for range 10 {
		if err := q.CorrectionsDropUnchanged(ctx, userID); err != nil {
			return err
		}
		if n, err := q.CorrectionsShortenChains(ctx, userID); err != nil || n == 0 {
			return err
		}
	}
	return q.CorrectionsDropCircles(ctx, userID)
}

// ArtistJoined brings the user's rules in line after the artist from became another name of to for
// everyone.
func ArtistJoined(ctx context.Context, q *db.Queries, userID int64, from, to string) error {
	if err := q.CorrectionsArtistsDropTwice(ctx, db.CorrectionsArtistsDropTwiceParams{UserID: userID, Old: from, New: to}); err != nil {
		return err
	}
	if err := q.CorrectionsArtistsFrom(ctx, db.CorrectionsArtistsFromParams{UserID: userID, Old: from, New: to}); err != nil {
		return err
	}
	if err := q.CorrectionsArtistsTo(ctx, db.CorrectionsArtistsToParams{UserID: userID, Old: from, New: to}); err != nil {
		return err
	}
	if err := renameInTitles(ctx, q, userID, from, to); err != nil {
		return err
	}
	if err := unchain(ctx, q, userID); err != nil {
		return err
	}
	right, err := q.CorrectionsOfArtist(ctx, db.CorrectionsOfArtistParams{UserID: userID, Artist: to})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if err := renameInTitles(ctx, q, userID, to, right); err != nil {
		return err
	}
	return unchain(ctx, q, userID)
}
