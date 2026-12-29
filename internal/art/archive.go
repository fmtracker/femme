package art

import (
	"context"

	"github.com/fmtracker/femme/internal/upstream"
)

// archive is the Cover Art Archive. It goes by the id of an album at MusicBrainz, not by names.
type archive struct {
	HTTP    *client
	BaseURL string
}

func (archive) Name() string { return "coverartarchive" }

func (s archive) Fetch(ctx context.Context, q query) (*Image, error) {
	if q.Mbid == nil {
		return nil, errNoAccess
	}
	// It often takes longer than the others.
	answer, err := s.HTTP.do(ctx, upstream.Call{URL: s.BaseURL + "/release-group/" + *q.Mbid + "/front-" + q.Size.Pixels(), Timeout: timeout})
	if err != nil {
		return nil, err
	}
	return usable(s.Name(), answer)
}
