package art

import (
	"context"
	"errors"

	"github.com/fmtracker/femme/internal/upstream"
)

// named asks a source again by the other names of the artist when it has nothing by the first one: to
// some, Ye is still Kanye West.
type named struct{ source }

func (s named) Fetch(ctx context.Context, q query) (*Image, error) {
	image, err := s.source.Fetch(ctx, q)
	for _, name := range q.OtherNames {
		if (err == nil && !image.Guess) || (err != nil && !errors.Is(err, upstream.ErrNotFound)) {
			break
		}
		q.Artist = name
		// A guess stays unless this name does better.
		if other, failed := s.source.Fetch(ctx, q); image == nil || (failed == nil && !other.Guess) {
			image, err = other, failed
		}
	}
	return image, err
}
