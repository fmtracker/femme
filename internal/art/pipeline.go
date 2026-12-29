package art

import (
	"context"
	"errors"
	"time"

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
	// OtherNames are of the same artist.
	OtherNames []string
	Size       Size
	// Known are the images Spotify has of the album, largest first, if a play brought them.
	Known []spotifyImage
	// Mbid is the id of the album at MusicBrainz, if it is known.
	Mbid *string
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
