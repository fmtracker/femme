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

// Everywhere returns the matches of searchBoth for each of kinds. A name that differs only in accents is one too.
// When no kind has a match, it returns the names that are nearly the query, and that they are only similar.
func Everywhere(ctx context.Context, a *app.App, kinds []catalog.Kind, query string, limit int64) (found [][]Hit, similar bool, err error) {
	if found, err = searchBoth(ctx, a.Queries(), kinds, query, limit); err != nil {
		return nil, false, err
	}
	wanted := unaccented(query)
	none := true
	var missing []int
	begins := func(hit Hit) bool { return strings.HasPrefix(unaccented(hit.Name), wanted) }
	for i := range kinds {
		none = none && len(found[i]) == 0
		if !slices.ContainsFunc(found[i], begins) {
			missing = append(missing, i)
		}
	}
	if len(missing) == 0 || len(query) > longest {
		return found, false, nil
	}
	for _, i := range missing {
		plain, err := plainlyNamed(ctx, a.Queries(), kinds[i], query)
		if err != nil {
			return nil, false, err
		}
		var same []Hit
		for _, one := range plain {
			if unaccented(one.Name) == wanted && !slices.ContainsFunc(found[i], func(hit Hit) bool { return hit.ID == one.ID }) {
				same = append(same, one)
			}
		}
		none = none && len(same) == 0
		found[i] = append(same, found[i]...)
		found[i] = found[i][:min(len(found[i]), int(limit))]
	}
	if !none {
		return found, false, nil
	}
	near, err := nearlyEverywhere(ctx, a, kinds, query)
	if err != nil {
		return nil, false, err
	}
	for i, kind := range kinds {
		if found[i], err = ranked(ctx, a.Queries(), kind, near[i], limit); err != nil {
			return nil, false, err
		}
		similar = similar || len(found[i]) > 0
	}
	return found, similar, nil
}

// nearly is a name that is nearly the query. Score is 1 for the closest.
type nearly struct {
	ID    int64
	Score float32
}

const (
	// leastNear is the lowest score that counts, and leastPart that of a part of a name.
	leastNear = 0.3
	leastPart = 0.5
	// firstLeast is what is tried before leastNear: far fewer names are that near, and mostly one of them is.
	firstLeast = 0.5
	// noise is how far off a name can be beside the best one.
	noise = 0.75
)

// nearlyEverywhere returns the names that are nearly the query, or have a part that is, without those that are much
// further off than the best of all kinds.
//
// PostgreSQL reads every name that could have the score asked for, so the best one found so far decides what is asked next.
func nearlyEverywhere(ctx context.Context, a *app.App, kinds []catalog.Kind, query string) ([][]nearly, error) {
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
	q := db.New(tx)

	near := make([][]nearly, len(kinds))
	best := float32(0)
	// add asks each kind for names of at least this score.
	add := func(least float32, ask func(catalog.Kind) ([]nearly, error)) error {
		for i, kind := range kinds {
			// PostgreSQL compares with more digits than a score has, so it is asked for a little more.
			least = max(least, best*noise-0.0001)
			if err := nearer(ctx, q, least); err != nil {
				return err
			}
			names, err := ask(kind)
			if err != nil {
				return err
			}
			for _, one := range names {
				best = max(best, one.Score)
			}
			near[i] = append(near[i], names...)
		}
		return nil
	}
	whole := func(kind catalog.Kind) ([]nearly, error) { return nearlyNamed(ctx, q, kind, query) }
	if err := add(firstLeast, whole); err != nil {
		return nil, err
	}
	artists, err := artistsIn(ctx, q, query)
	if err != nil {
		return nil, err
	}
	if err := add(leastPart, func(kind catalog.Kind) ([]nearly, error) { return partlyNamed(ctx, q, kind, query, artists) }); err != nil {
		return nil, err
	}
	if best*noise < firstLeast {
		if err := add(leastNear, whole); err != nil {
			return nil, err
		}
	}
	for i := range near {
		near[i] = slices.DeleteFunc(near[i], func(one nearly) bool { return one.Score < best*noise })
	}
	return near, nil
}

// nearer makes the next queries leave out names with a score below least.
func nearer(ctx context.Context, q *db.Queries, least float32) error {
	return q.SearchNearer(ctx, db.SearchNearerParams{Least: least, LeastPart: max(least, leastPart)})
}

// artistsIn returns the artists that a part of the query nearly names. It is not nil.
func artistsIn(ctx context.Context, q *db.Queries, query string) ([]int64, error) {
	artists := []int64{}
	words := strings.Fields(query)
	if len(words) > mostWords {
		return artists, nil
	}
	parts := artistParts(splits(words))
	for _, least := range []float32{firstLeast, leastNear} {
		if len(parts) == 0 {
			break
		}
		if err := nearer(ctx, q, least); err != nil {
			return nil, err
		}
		rows, err := q.ArtistsNearly(ctx, parts)
		if err != nil {
			return nil, err
		}
		found := map[string]int{}
		for _, row := range rows {
			artists = append(artists, row.ID)
			found[row.Part]++
		}
		// What has as many as are looked for has no closer ones.
		parts = slices.DeleteFunc(parts, func(part string) bool { return found[part] >= nearArtists })
	}
	return artists, nil
}

// nearArtists is the most that ArtistsNearly returns for a part.
const nearArtists = 5

// artistParts are the first parts of the splits, each once.
func artistParts(all [][2]string) []string {
	var parts []string
	for _, split := range all {
		if !slices.Contains(parts, split[0]) {
			parts = append(parts, split[0])
		}
	}
	return parts
}

func plainlyNamed(ctx context.Context, q *db.Queries, kind catalog.Kind, query string) ([]Hit, error) {
	var found []nearly
	var err error
	switch kind {
	case catalog.Artists:
		found, err = nearlies(q.PlainArtists(ctx, query))
	case catalog.Albums:
		found, err = nearlies(q.PlainAlbums(ctx, query))
	default:
		found, err = nearlies(q.PlainTracks(ctx, query))
	}
	if err != nil {
		return nil, err
	}
	return ranked(ctx, q, kind, found, int64(len(found)))
}

func nearlyNamed(ctx context.Context, q *db.Queries, kind catalog.Kind, query string) ([]nearly, error) {
	switch kind {
	case catalog.Artists:
		return nearlies(q.NearArtists(ctx, query))
	case catalog.Albums:
		return nearlies(q.NearAlbums(ctx, query))
	default:
		return nearlies(q.NearTracks(ctx, query))
	}
}

func partlyNamed(ctx context.Context, q *db.Queries, kind catalog.Kind, query string, artists []int64) ([]nearly, error) {
	switch kind {
	case catalog.Artists:
		return nearlies(q.PartArtists(ctx, query))
	case catalog.Albums:
		return nearlies(q.PartAlbums(ctx, db.PartAlbumsParams{Text: query, Artists: artists}))
	default:
		return nearlies(q.PartTracks(ctx, db.PartTracksParams{Text: query, Artists: artists}))
	}
}

func nearlies[R db.PlainArtistsRow | db.PlainAlbumsRow | db.PlainTracksRow | db.NearArtistsRow | db.NearAlbumsRow | db.NearTracksRow |
	db.PartArtistsRow | db.PartAlbumsRow | db.PartTracksRow](rows []R, err error) ([]nearly, error) {
	found := make([]nearly, len(rows))
	for i := range rows {
		found[i] = nearly(rows[i])
	}
	return found, err
}

// ranked returns the closest of the names, each once, and of those as close the most played.
func ranked(ctx context.Context, q *db.Queries, kind catalog.Kind, names []nearly, limit int64) ([]Hit, error) {
	if len(names) == 0 {
		return nil, nil
	}
	scores := map[int64]float32{}
	for _, one := range names {
		scores[one.ID] = max(scores[one.ID], one.Score)
	}
	page := db.RankTracksParams{Limit: limit}
	for id, score := range scores {
		page.Ids, page.Scores = append(page.Ids, id), append(page.Scores, score)
	}
	switch kind {
	case catalog.Artists:
		return hits(q.RankArtists(ctx, db.RankArtistsParams(page)))
	case catalog.Albums:
		return hits(q.RankAlbums(ctx, db.RankAlbumsParams(page)))
	default:
		return hits(q.RankTracks(ctx, page))
	}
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

// mostWords bounds how often searchBoth asks.
const mostWords = 6

// searchBoth is Search for a query that may name the artist too, before or after the title: what no name contains
// as a whole is split in two at each space, until a split finds something.
func searchBoth(ctx context.Context, q *db.Queries, kinds []catalog.Kind, query string, limit int64) ([][]Hit, error) {
	found := make([][]Hit, len(kinds))
	words := strings.Fields(query)
	var both [][2]string
	asked := false
	for i, kind := range kinds {
		var err error
		if found[i], err = Search(ctx, q, kind, query, nil, limit, 0); err != nil {
			return nil, err
		}
		if len(found[i]) > 0 || kind == catalog.Artists || len(words) > mostWords {
			continue
		}
		if !asked {
			asked = true
			if both, err = splitsWithArtist(ctx, q, words); err != nil {
				return nil, err
			}
		}
		for _, split := range both {
			if found[i], err = Search(ctx, q, kind, split[1], &split[0], limit, 0); err != nil {
				return nil, err
			}
			if len(found[i]) > 0 {
				break
			}
		}
	}
	return found, nil
}

// splitsWithArtist returns those of the splits whose first part is in the name of an artist.
func splitsWithArtist(ctx context.Context, q *db.Queries, words []string) ([][2]string, error) {
	all := splits(words)
	if len(all) == 0 {
		return nil, nil
	}
	known, err := q.ArtistParts(ctx, artistParts(all))
	return slices.DeleteFunc(all, func(split [2]string) bool { return !slices.Contains(known, split[0]) }), err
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

func hits[R db.SearchArtistsRow | db.SearchAlbumsRow | db.SearchTracksRow | db.RankArtistsRow | db.RankAlbumsRow | db.RankTracksRow](rows []R, err error) ([]Hit, error) {
	found := make([]Hit, len(rows))
	for i := range rows {
		found[i] = Hit(rows[i])
	}
	return found, err
}
