package art

import (
	"slices"
	"strings"
	"unicode"

	"golang.org/x/text/unicode/norm"

	"github.com/fmtracker/femme/internal/upstream"
)

// best returns the item that fits the query best, or upstream.ErrNotFound: what a search has first can
// be by anyone. names are the artists and title of an item; an artist has one name and no title.
func best[T any](items []T, q query, names func(T) (artists []string, title string)) (found T, guess bool, err error) {
	for _, rule := range []struct {
		guess bool
		fits  func(artist, title string) bool
	}{
		{false, func(artist, title string) bool { return same(artist, q.Artist) && same(title, q.Album) }},
		{false, func(artist, title string) bool {
			return alike(artist, q.Artist) && (q.Kind == kindArtist || alike(title, q.Album))
		}},
		// Another edition, or an artist whose name is written in another script.
		{true, func(artist, title string) bool {
			if q.Kind == kindArtist {
				return latin(artist) != latin(q.Artist)
			}
			return alike(artist, q.Artist) && alike(edition(title), edition(q.Album)) ||
				alike(title, q.Album) && (latin(artist) != latin(q.Artist) || same(q.Artist, "Various Artists"))
		}},
	} {
		for _, item := range items {
			artists, title := names(item)
			if slices.ContainsFunc(artists, func(artist string) bool { return rule.fits(artist, title) }) {
				return item, rule.guess, nil
			}
		}
	}
	return found, false, upstream.ErrNotFound
}

func same(a, b string) bool {
	return strings.EqualFold(strings.TrimSpace(a), strings.TrimSpace(b))
}

// alike is same but for accents, punctuation and a " - Single" or " - EP" at the end. What stands in
// brackets counts, as another version often has another cover.
func alike(a, b string) bool {
	a, b = plain(a), plain(b)
	return a != "" && a == b
}

func plain(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	s = strings.TrimSuffix(strings.TrimSuffix(s, " - single"), " - ep")
	return strings.Map(func(r rune) rune {
		// Of the marks only the accents of Latin letters go: others are part of the letter.
		if unicode.In(r, unicode.L, unicode.M, unicode.N) && (r < 0x300 || r > 0x36f) {
			return r
		}
		return -1
	}, norm.NFD.String(s))
}

// edition is a title without what stands in brackets behind it.
func edition(title string) string {
	if i := strings.IndexAny(title, "(["); i > 0 {
		return title[:i]
	}
	return title
}

// latin is whether all letters are.
func latin(s string) bool {
	return !strings.ContainsFunc(s, func(r rune) bool { return unicode.IsLetter(r) && !unicode.Is(unicode.Latin, r) })
}
