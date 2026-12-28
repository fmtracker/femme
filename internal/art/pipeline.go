package art

import (
	"context"
	"errors"
	"strings"
	"time"
	"unicode"

	"github.com/fmtracker/femme/internal/upstream"
)

type kind string

const (
	kindAlbum  kind = "album"
	kindArtist kind = "artist"
)

type query struct {
	Kind          kind
	Artist, Album string
	Size          Size
	// Known are the images Spotify has of the album, largest first, if a play brought them.
	Known []spotifyImage
}

type source interface {
	Name() string
	// Fetch fails with upstream.ErrNotFound when the source has nothing, and with errNoAccess when it
	// cannot be asked at all.
	Fetch(ctx context.Context, q query) (*Image, error)
}

// pipeline tries sources in order and returns the first hit, or else the first guess.
type pipeline []source

// Fetch returns the first art found. If none is found, it reports an upstream
// error if any source failed, else upstream.ErrNotFound if any source missed, else
// errNoAccess.
//
// When ctx has a deadline, each source gets a fair share of the remaining
// time, so a slow high-priority source can't starve the fallbacks.
func (p pipeline) Fetch(ctx context.Context, q query) (*Image, error) {
	var failed error
	var guess *Image
	notFound := false
	for i, s := range p {
		a, err := fetchWithShare(ctx, s, q, len(p)-i)
		switch {
		case err == nil && !a.Guess:
			return a, nil
		case err == nil:
			if guess == nil {
				guess = a
			}
		case errors.Is(err, upstream.ErrNotFound):
			notFound = true
		case errors.Is(err, errNoAccess):
		default:
			if failed == nil || errors.Is(failed, errResting) {
				failed = err
			}
		}
	}
	switch {
	case guess != nil:
		return guess, nil
	case failed != nil:
		return nil, failed
	case notFound || len(p) == 0:
		return nil, upstream.ErrNotFound
	default:
		return nil, errNoAccess
	}
}

func fetchWithShare(ctx context.Context, s source, q query, left int) (*Image, error) {
	if deadline, ok := ctx.Deadline(); ok && left > 1 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, time.Until(deadline)/time.Duration(left))
		defer cancel()
	}
	return s.Fetch(ctx, q)
}

// pick returns the first item matching the earliest predicate, else items[0].
func pick[T any](items []T, preds ...func(T) bool) T {
	for _, ok := range preds {
		for _, it := range items {
			if ok(it) {
				return it
			}
		}
	}
	return items[0]
}

func same(a, b string) bool {
	return strings.EqualFold(strings.TrimSpace(a), strings.TrimSpace(b))
}

// alike is same but for punctuation and a " - Single" or " - EP" at the end. What stands in
// brackets counts, as another version often has another cover.
func alike(a, b string) bool {
	a, b = plain(a), plain(b)
	return a != "" && a == b
}

func plain(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	s = strings.TrimSuffix(strings.TrimSuffix(s, " - single"), " - ep")
	return strings.Map(func(r rune) rune {
		if unicode.In(r, unicode.L, unicode.M, unicode.N) {
			return r
		}
		return -1
	}, s)
}
