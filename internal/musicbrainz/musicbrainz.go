// Package musicbrainz is a small MusicBrainz web service client: the mirror first, the paced public
// service as fallback.
package musicbrainz

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/fmtracker/femme/internal/app"
	"github.com/fmtracker/femme/internal/logx"
	"github.com/fmtracker/femme/internal/upstream"
)

const (
	maxBody = 8 * 1024 * 1024
	// maxTries is the calls for one answer while the public service is busy, which it often is for
	// everyone at once.
	maxTries = 5
)

// Client asks MusicBrainz. Not safe to use from two goroutines at once.
type Client struct {
	HTTP      *http.Client
	MirrorURL string // empty for none
	PublicURL string
	// MinInterval is between the starts of two calls to the public service.
	MinInterval time.Duration
	Timeout     time.Duration

	lastPublic time.Time
}

// Get returns the body of GET <server><path>. Its errors are those of upstream.
func (c *Client) Get(ctx context.Context, path string) ([]byte, error) {
	if c.MirrorURL != "" {
		body, err := c.timed(ctx, c.MirrorURL, path)
		if !errors.Is(err, upstream.ErrBusy) && !errors.Is(err, upstream.ErrUnavailable) {
			return body, err
		}
		logx.Warn("musicbrainz", "mirror unavailable, using the public service")
	}
	// Only a busy service is worth waiting for: a retried timeout would hold up the worker's other tasks.
	for range maxTries - 1 {
		if body, err := c.public(ctx, path); !errors.Is(err, upstream.ErrBusy) {
			return body, err
		}
	}
	return c.public(ctx, path)
}

// public makes one call to the public service, at least MinInterval after the last one.
func (c *Client) public(ctx context.Context, path string) ([]byte, error) {
	if !c.lastPublic.IsZero() {
		if wait := c.MinInterval - time.Since(c.lastPublic); wait > 0 {
			if err := app.Sleep(ctx, wait); err != nil {
				return nil, err
			}
		}
	}
	c.lastPublic = time.Now()
	return c.timed(ctx, c.PublicURL, path)
}

func (c *Client) timed(ctx context.Context, base, path string) ([]byte, error) {
	answer, err := upstream.Do(ctx, c.HTTP, upstream.Call{URL: base + path, Timeout: c.Timeout, MaxBody: maxBody})
	return answer.Body, err
}
