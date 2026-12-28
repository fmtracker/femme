// Package catalog keeps artists, albums and tracks, keyed by normalised name.
package catalog

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"

	"github.com/fmtracker/femme/internal/db"
)

// Kind is what an item is. The names are the tables.
type Kind string

// The kinds.
const (
	Artists Kind = "artists"
	Albums  Kind = "albums"
	Tracks  Kind = "tracks"
)

// Names are the kinds in the order JSON bodies count them.
func (Kind) Names() []string { return []string{"artists", "albums", "tracks"} }

// Rule says when a play counts.
type Rule string

// RuleDefault applies our length rule; RuleClient means the player already decided it counts.
const (
	RuleDefault Rule = ""
	RuleClient  Rule = "client"
)

// Submission is a play as a player sends it.
type Submission struct {
	Artist        string
	Title         string
	Album         *string
	AlbumArtist   *string
	RecordingMbid *string
	ListenedAt    int64 // Unix seconds, playback start
	DurationMs    *int32
	PlayedMs      *int32
	Client        *string
	Rule          Rule
	// SlackS makes a play of the same track within this many seconds the same play.
	SlackS int32
	// SlackAfterS is the same for one that began later, where that differs.
	SlackAfterS *int32
}

// Resolved are the rows of a submission. Artists are those of the track and of the album.
type Resolved struct {
	TrackID int64
	AlbumID *int64
	Artists [2]int64
}

// ErrRowVanished means that a row was neither there nor could be created.
var ErrRowVanished = errors.New("catalog row vanished")

// Resolve finds or creates the rows for a submission whose names passed text.Clean.
// Runs outside any transaction so concurrent batches cannot deadlock; an unused row is harmless.
func Resolve(ctx context.Context, q *db.Queries, item Submission) (Resolved, error) {
	artistID, err := resolveArtist(ctx, q, item.Artist)
	if err != nil {
		return Resolved{}, err
	}
	var albumID *int64
	owner := artistID
	if item.Album != nil {
		if item.AlbumArtist != nil {
			if owner, err = resolveArtist(ctx, q, *item.AlbumArtist); err != nil {
				return Resolved{}, err
			}
		}
		id, err := resolveAlbum(ctx, q, owner, *item.Album)
		if err != nil {
			return Resolved{}, err
		}
		albumID = &id
	}
	trackID, err := resolveTrack(ctx, q, artistID, item.Title)
	if err != nil {
		return Resolved{}, err
	}
	// A hint, which the lookup checks. The length stays with the play: a wrong one would count for everyone.
	if item.RecordingMbid != nil {
		if err := q.CatalogSetTrackMbid(ctx, db.CatalogSetTrackMbidParams{ID: trackID, Mbid: *item.RecordingMbid}); err != nil {
			return Resolved{}, err
		}
	}
	return Resolved{TrackID: trackID, AlbumID: albumID, Artists: [2]int64{artistID, owner}}, nil
}

// ResolveItem finds or creates one item. The names passed text.Clean; an artist has no title.
func ResolveItem(ctx context.Context, q *db.Queries, kind Kind, artist, title string) (int64, error) {
	artistID, err := resolveArtist(ctx, q, artist)
	if err != nil {
		return 0, err
	}
	switch kind {
	case Albums:
		return resolveAlbum(ctx, q, artistID, title)
	case Tracks:
		return resolveTrack(ctx, q, artistID, title)
	}
	return artistID, nil
}

// FollowArtist is the artist that id stands for: itself, unless it is another name of one.
func FollowArtist(ctx context.Context, q *db.Queries, id int64) (int64, error) {
	other, err := q.CatalogFollowArtist(ctx, id)
	if errors.Is(err, pgx.ErrNoRows) {
		return id, nil
	}
	if err != nil {
		return 0, err
	}
	return *other, nil
}

// FindByMbid is the item with this MusicBrainz id, or nil.
func FindByMbid(ctx context.Context, q *db.Queries, kind Kind, mbid string) (*int64, error) {
	switch kind {
	case Albums:
		return found(q.CatalogFindAlbumByMbid(ctx, mbid))
	case Tracks:
		return found(q.CatalogFindTrackByMbid(ctx, mbid))
	}
	return found(q.CatalogFindArtistByMbid(ctx, mbid))
}

// FindByName is the item with these names, which passed text.Clean, or nil. An artist has no title.
func FindByName(ctx context.Context, q *db.Queries, kind Kind, artist, title string) (*int64, error) {
	var id *int64
	var err error
	switch kind {
	case Artists:
		return found(q.CatalogFindArtist(ctx, artist))
	case Albums:
		id, err = found(q.CatalogFindAlbumByName(ctx, db.CatalogFindAlbumByNameParams{Artist: artist, Title: title}))
	case Tracks:
		id, err = found(q.CatalogFindTrackByName(ctx, db.CatalogFindTrackByNameParams{Artist: artist, Title: title}))
	}
	if id != nil || err != nil {
		return id, err
	}
	return found(q.CatalogFindByOldTitle(ctx, db.CatalogFindByOldTitleParams{Artist: artist, Title: title, Kind: string(kind)}))
}

func resolveArtist(ctx context.Context, q *db.Queries, name string) (int64, error) {
	return findOrInsert(ctx, q.CatalogFindArtist, q.CatalogInsertArtist, name)
}

func resolveAlbum(ctx context.Context, q *db.Queries, artistID int64, title string) (int64, error) {
	insert := func(ctx context.Context, arg db.CatalogFindAlbumParams) (int64, error) {
		return q.CatalogInsertAlbum(ctx, db.CatalogInsertAlbumParams(arg))
	}
	return findOrInsert(ctx, q.CatalogFindAlbum, insert, db.CatalogFindAlbumParams{ArtistID: artistID, Title: title})
}

func resolveTrack(ctx context.Context, q *db.Queries, artistID int64, title string) (int64, error) {
	insert := func(ctx context.Context, arg db.CatalogFindTrackParams) (int64, error) {
		return q.CatalogInsertTrack(ctx, db.CatalogInsertTrackParams(arg))
	}
	return findOrInsert(ctx, q.CatalogFindTrack, insert, db.CatalogFindTrackParams{ArtistID: artistID, Title: title})
}

func findOrInsert[A any](ctx context.Context, find, insert func(context.Context, A) (int64, error), arg A) (int64, error) {
	// The second time around, someone else inserted it between the two statements.
	for _, query := range []func(context.Context, A) (int64, error){find, insert, find} {
		if id, err := query(ctx, arg); !errors.Is(err, pgx.ErrNoRows) {
			return id, err
		}
	}
	return 0, ErrRowVanished
}

// found turns a missing row into nil.
func found(id int64, err error) (*int64, error) {
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &id, nil
}
