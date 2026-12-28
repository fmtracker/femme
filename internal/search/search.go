// Package search finds artists, albums and tracks by part of their name.
package search

import (
	"context"

	"github.com/fmtracker/femme/internal/catalog"
	"github.com/fmtracker/femme/internal/db"
)

// Hit is a match. ArtistID and Artist name the item itself for an artist. Total counts the matches
// ranked.
type Hit struct {
	ID       int64
	Name     string
	Mbid     *string
	ArtistID int64
	Artist   string
	Total    int64
}

// Search returns the matches for query: the exact name first, then names that start with it, then
// those that contain it, each group by plays of public users. artist narrows albums and tracks. Both
// passed text.Clean.
//
// shortcut: ranks at most 500 names of each group and counts plays up to 100, so a very common word
// can miss a popular item; keep a play count per item when that starts to matter.
func Search(ctx context.Context, q *db.Queries, kind catalog.Kind, query string, artist *string, limit, offset int64) ([]Hit, error) {
	switch kind {
	case catalog.Artists:
		return hits(q.SearchArtists(ctx, db.SearchArtistsParams{Text: query, Limit: limit, Offset: offset}))
	case catalog.Albums:
		return hits(q.SearchAlbums(ctx, db.SearchAlbumsParams{Text: query, Artist: artist, Limit: limit, Offset: offset}))
	default:
		return hits(q.SearchTracks(ctx, db.SearchTracksParams{Text: query, Artist: artist, Limit: limit, Offset: offset}))
	}
}

func hits[R db.SearchArtistsRow | db.SearchAlbumsRow | db.SearchTracksRow](rows []R, err error) ([]Hit, error) {
	found := make([]Hit, len(rows))
	for i := range rows {
		found[i] = Hit(rows[i])
	}
	return found, err
}
