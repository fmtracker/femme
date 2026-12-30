// Package search finds artists, albums and tracks by part of their name.
package search

import (
	"context"
	"strings"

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

// mostWords bounds how often SearchBoth asks.
const mostWords = 6

// SearchBoth is Search for a query that may name the artist too, before or after the title: what no name contains
// as a whole is split in two at each space, until a split finds something.
func SearchBoth(ctx context.Context, q *db.Queries, kind catalog.Kind, query string, limit int64) ([]Hit, error) {
	found, err := Search(ctx, q, kind, query, nil, limit, 0)
	words := strings.Fields(query)
	if err != nil || len(found) > 0 || kind == catalog.Artists || len(words) > mostWords {
		return found, err
	}
	for i := 1; i < len(words); i++ {
		left := strings.Trim(strings.Join(words[:i], " "), " -–—")
		right := strings.Trim(strings.TrimPrefix(strings.Join(words[i:], " "), "by "), " -–—")
		if left == "" || right == "" {
			continue
		}
		for _, split := range [][2]string{{left, right}, {right, left}} {
			if found, err = Search(ctx, q, kind, split[1], &split[0], limit, 0); err != nil || len(found) > 0 {
				return found, err
			}
		}
	}
	return found, nil
}

func hits[R db.SearchArtistsRow | db.SearchAlbumsRow | db.SearchTracksRow](rows []R, err error) ([]Hit, error) {
	found := make([]Hit, len(rows))
	for i := range rows {
		found[i] = Hit(rows[i])
	}
	return found, err
}
