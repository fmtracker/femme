// Package search finds artists, albums and tracks by part of their name.
package search

import (
	"context"
	"slices"
	"strings"

	"golang.org/x/text/unicode/norm"

	"github.com/fmtracker/femme/internal/app"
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

// longest is the most bytes of a query that Everywhere compares by similarity, which takes longer for more.
const longest = 100

// candidates is how many similar names are looked at, so that those with the word itself do not crowd out an accent.
const candidates = 50

// Everywhere returns the matches of SearchBoth for each of kinds. A name that differs only in accents is one too.
// When no kind has a match, it returns the names that are nearly the query, and that they are only similar.
func Everywhere(ctx context.Context, a *app.App, kinds []catalog.Kind, query string, limit int64) (found [][]Hit, similar bool, err error) {
	found = make([][]Hit, len(kinds))
	wanted := unaccented(query)
	none := true
	var missing []int
	begins := func(hit Hit) bool { return strings.HasPrefix(unaccented(hit.Name), wanted) }
	for i, kind := range kinds {
		if found[i], err = SearchBoth(ctx, a.Queries(), kind, query, limit); err != nil {
			return nil, false, err
		}
		none = none && len(found[i]) == 0
		if !slices.ContainsFunc(found[i], begins) {
			missing = append(missing, i)
		}
	}
	if len(missing) == 0 || len(query) > longest {
		return found, false, nil
	}
	near, err := nearlyEverywhere(ctx, a, kinds, missing, query, none)
	if err != nil {
		return nil, false, err
	}
	best := float32(0)
	for _, i := range missing {
		var same []Hit
		for _, one := range near[i] {
			best = max(best, one.Score)
			if unaccented(one.Name) == wanted && !slices.ContainsFunc(found[i], func(hit Hit) bool { return hit.ID == one.ID }) {
				same = append(same, one.hit())
			}
		}
		none = none && len(same) == 0
		found[i] = append(same, found[i]...)
		found[i] = found[i][:min(len(found[i]), int(limit))]
	}
	if !none {
		return found, false, nil
	}
	for i := range near {
		for _, one := range near[i] {
			// What is much further off than the best is noise beside it.
			if one.Score >= best*0.75 && len(found[i]) < int(limit) {
				found[i] = append(found[i], one.hit())
				similar = true
			}
		}
	}
	return found, similar, nil
}

// nearlyEverywhere looks only at the kinds with these indexes, and compares parts of names and of the query only if asked to.
func nearlyEverywhere(ctx context.Context, a *app.App, kinds []catalog.Kind, missing []int, query string, parts bool) ([][]nearly, error) {
	conn, err := a.Acquire(ctx)
	if err != nil {
		return nil, err
	}
	defer conn.Release()
	tx, err := conn.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	// PostgreSQL takes comparing names for cheap and reads whole tables, which is many times slower than the index.
	if _, err := tx.Exec(ctx, "set local enable_seqscan = off"); err != nil {
		return nil, err
	}
	q := db.New(tx)
	artists := []int64{}
	if parts {
		if artists, err = artistsIn(ctx, q, query); err != nil {
			return nil, err
		}
	}
	near := make([][]nearly, len(kinds))
	for _, i := range missing {
		if near[i], err = nearlyNamed(ctx, q, kinds[i], query, parts, artists); err != nil {
			return nil, err
		}
	}
	return near, nil
}

// nearly is a name that is nearly the query. Score is 1 for the closest.
type nearly struct {
	ID       int64
	Name     string
	Mbid     *string
	ArtistID int64
	Artist   string
	Score    float32
}

func (n nearly) hit() Hit {
	return Hit{ID: n.ID, Name: n.Name, Mbid: n.Mbid, ArtistID: n.ArtistID, Artist: n.Artist}
}

// artistsIn returns the artists that a part of the query nearly names. It is not nil.
func artistsIn(ctx context.Context, q *db.Queries, query string) ([]int64, error) {
	artists := []int64{}
	words := strings.Fields(query)
	if len(words) > mostWords {
		return artists, nil
	}
	for _, split := range splits(words) {
		found, err := q.ArtistsNearly(ctx, split[0])
		if err != nil {
			return nil, err
		}
		artists = append(artists, found...)
	}
	return artists, nil
}

func nearlyNamed(ctx context.Context, q *db.Queries, kind catalog.Kind, query string, parts bool, artists []int64) ([]nearly, error) {
	switch kind {
	case catalog.Artists:
		return nearlies(q.SimilarArtists(ctx, db.SimilarArtistsParams{Text: query, Parts: parts, Limit: candidates}))
	case catalog.Albums:
		return nearlies(q.SimilarAlbums(ctx, db.SimilarAlbumsParams{Text: query, Parts: parts, Artists: artists, Limit: candidates}))
	default:
		return nearlies(q.SimilarTracks(ctx, db.SimilarTracksParams{Text: query, Parts: parts, Artists: artists, Limit: candidates}))
	}
}

func nearlies[R db.SimilarArtistsRow | db.SimilarAlbumsRow | db.SimilarTracksRow](rows []R, err error) ([]nearly, error) {
	found := make([]nearly, len(rows))
	for i := range rows {
		found[i] = nearly(rows[i])
	}
	return found, err
}

// unaccented is the lowercase text without the accents of Latin letters.
func unaccented(text string) string {
	return strings.Map(func(r rune) rune {
		if r >= 0x300 && r <= 0x36f {
			return -1
		}
		return r
	}, norm.NFD.String(strings.ToLower(text)))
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
	for _, split := range splits(words) {
		if found, err = Search(ctx, q, kind, split[1], &split[0], limit, 0); err != nil || len(found) > 0 {
			return found, err
		}
	}
	return found, nil
}

// splits returns the ways to read the words as an artist and a title, which may stand in either order.
func splits(words []string) [][2]string {
	var all [][2]string
	for i := 1; i < len(words); i++ {
		left := strings.Trim(strings.Join(words[:i], " "), " -–—")
		right := strings.Trim(strings.TrimPrefix(strings.Join(words[i:], " "), "by "), " -–—")
		if left != "" && right != "" {
			all = append(all, [2]string{left, right}, [2]string{right, left})
		}
	}
	return all
}

func hits[R db.SearchArtistsRow | db.SearchAlbumsRow | db.SearchTracksRow](rows []R, err error) ([]Hit, error) {
	found := make([]Hit, len(rows))
	for i := range rows {
		found[i] = Hit(rows[i])
	}
	return found, err
}
