package art

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"sync"
	"time"

	"github.com/fmtracker/femme/internal/logx"
	"github.com/fmtracker/femme/internal/upstream"
)

var (
	// errNoAccess is a source without credentials, or one that rejects them.
	errNoAccess = errors.New("source unavailable")
	// errUnauthorized is a 401: the credential itself was rejected, such as an expired token, unlike a
	// 403 where it is valid but not allowed.
	errUnauthorized = fmt.Errorf("unauthorized: %w", errNoAccess)
	// errResting is a source that may have the art, but limits requests for now.
	errResting = errors.New("source limits requests")
)

const (
	requestTimeout = 3 * time.Second
	warnEvery      = 10 * time.Minute
)

// client asks the sources, and leaves a host alone for as long as it asks after a 429: asking on would
// only make it wait longer.
type client struct {
	http *http.Client

	mu sync.Mutex
	// Hosts that asked to be left alone, and until when.
	rests map[string]time.Time
	// Hosts we last warned about, and until when to stay quiet.
	warned map[string]time.Time
}

func newClient() *client {
	return &client{http: upstream.NewClient(), rests: map[string]time.Time{}, warned: map[string]time.Time{}}
}

func (c *client) do(ctx context.Context, call upstream.Call) (upstream.Response, error) {
	address, err := url.Parse(call.URL)
	if err != nil {
		return upstream.Response{}, err
	}
	host := address.Host
	if c.resting(host) {
		return upstream.Response{}, fmt.Errorf("%s: %w", host, errResting)
	}
	var refusal upstream.Refusal
	call.Refusal, call.MaxBody = &refusal, maxImage
	if call.Timeout == 0 {
		call.Timeout = requestTimeout
	}
	answer, err := upstream.Do(ctx, c.http, call)
	if err == nil {
		return answer, nil
	}
	switch refusal.Status {
	case http.StatusUnauthorized, http.StatusForbidden:
		c.warn(host, refusal)
		err = errNoAccess
		if refusal.Status == http.StatusUnauthorized {
			err = errUnauthorized
		}
	case http.StatusTooManyRequests:
		c.rest(host, retryAfter(refusal.RetryAfter))
		err = errResting
	}
	return upstream.Response{}, fmt.Errorf("%s: %w %d", host, err, refusal.Status)
}

// warn says at most once per warnEvery that a host rejects us, so a broken credential is visible
// without flooding the log.
func (c *client) warn(host string, refusal upstream.Refusal) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if time.Now().Before(c.warned[host]) {
		return
	}
	c.warned[host] = time.Now().Add(warnEvery)
	logx.Warn("art", "%s rejected us with status %d: %s", host, refusal.Status, refusal.Body[:min(len(refusal.Body), 300)])
}

func (c *client) resting(host string) bool { return time.Now().Before(c.restUntil(host)) }

// restUntil is when host may be asked again; zero or past when it may be now.
func (c *client) restUntil(host string) time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.rests[host]
}

func (c *client) rest(host string, d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := time.Now()
	if !now.Before(c.rests[host]) {
		logx.Warn("art", "%s limits requests, leaving it alone for %s", host, d)
	}
	if until := now.Add(d); until.After(c.rests[host]) {
		c.rests[host] = until
	}
}

// retryAfter is how long the host asked for, or half a minute.
func retryAfter(seconds *int32) time.Duration {
	if seconds != nil && *seconds > 0 {
		return time.Duration(*seconds) * time.Second
	}
	return 30 * time.Second
}

// getJSON decodes the answer into out. bearer is optional.
func (c *client) getJSON(ctx context.Context, url, bearer string, out any) error {
	call := upstream.Call{URL: url}
	if bearer != "" {
		call.Authorization = "Bearer " + bearer
	}
	answer, err := c.do(ctx, call)
	if err != nil {
		return err
	}
	return json.Unmarshal(answer.Body, out)
}

// image fetches the image at url, where a search may have found none.
func (c *client) image(ctx context.Context, source, url string) (*Image, error) {
	if url == "" {
		return nil, upstream.ErrNotFound
	}
	answer, err := c.do(ctx, upstream.Call{URL: url})
	if err != nil {
		return nil, err
	}
	return usable(source, answer)
}
