// Package upstream makes one request to another service, with a deadline and a size limit.
package upstream

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/fmtracker/femme/internal/compat"
)

// UserAgent names femme to other services.
const UserAgent = "femme/0.1.0 ( https://github.com/fmtracker/femme )"

// What can go wrong. Busy is a 429 or 503; Unavailable is any other 5xx, a network failure or a
// missed deadline; BadResponse is an answer that makes no sense.
var (
	ErrNotFound    = errors.New("NotFound")
	ErrBusy        = errors.New("Busy")
	ErrUnavailable = errors.New("Unavailable")
	ErrBadResponse = errors.New("BadResponse")
)

// errDropped is a request that got no answer at all.
var errDropped = errors.New("dropped")

// Call is sent again when the first try gets no answer, so it must be fine to repeat.
type Call struct {
	Method        string // GET when empty
	URL           string
	Body          []byte // nil for none
	ContentType   string
	Authorization string
	Headers       map[string]string
	NoRedirects   bool
	// Refusal is filled in when the answer is an error.
	Refusal *Refusal

	Timeout time.Duration
	MaxBody int64
}

// Refusal is what an error answer said. Status is 0 when there was no answer.
type Refusal struct {
	Status     int
	RetryAfter *int32
	Body       []byte
}

// Response is a 200, or a 204 without a body.
type Response struct {
	ContentType string
	Body        []byte
}

var errRedirects = errors.New("too many redirects")

// NewClient returns a client for Do.
func NewClient() *http.Client {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	// The clone offers HTTP/2 to every server, and could not read the answer with HTTP/1 alone.
	transport.TLSClientConfig = nil
	transport.Proxy = nil
	transport.DisableCompression = true
	transport.ForceAttemptHTTP2 = false
	transport.Protocols = new(http.Protocols)
	transport.Protocols.SetHTTP1(true)
	return &http.Client{Transport: transport, CheckRedirect: func(r *http.Request, via []*http.Request) error {
		if via[0].Context().Value(noRedirects{}) != nil {
			return http.ErrUseLastResponse
		}
		if len(via) > 3 {
			return errRedirects
		}
		r.Header.Del("Referer")
		return nil
	}}
}

type noRedirects struct{}

// Do sends the call and returns its answer.
//
// A connection the client kept may have been closed by the other end since, which shows only when
// it is used. A request that gets no answer is therefore sent once more, on connections of its own.
func Do(ctx context.Context, client *http.Client, call Call) (Response, error) {
	parent := ctx
	ctx, cancel := context.WithTimeout(ctx, call.Timeout)
	defer cancel()
	response, err := attempt(ctx, client, call)
	if errors.Is(err, errDropped) && ctx.Err() == nil {
		fresh := NewClient()
		defer fresh.CloseIdleConnections()
		response, err = attempt(ctx, fresh, call)
	}
	if parent.Err() != nil {
		return Response{}, parent.Err()
	}
	if errors.Is(err, errDropped) {
		err = ErrUnavailable
	}
	return response, err
}

func attempt(ctx context.Context, client *http.Client, call Call) (Response, error) {
	if call.NoRedirects {
		ctx = context.WithValue(ctx, noRedirects{}, true)
	}
	var body io.Reader
	if call.Body != nil {
		body = bytes.NewReader(call.Body)
	}
	request, err := http.NewRequestWithContext(ctx, call.Method, call.URL, body)
	if err != nil {
		return Response{}, ErrBadResponse
	}
	request.Header.Set("User-Agent", UserAgent)
	if call.Authorization != "" {
		request.Header.Set("Authorization", call.Authorization)
	}
	if call.ContentType != "" {
		request.Header.Set("Content-Type", call.ContentType)
	}
	for name, value := range call.Headers {
		request.Header.Set(name, value)
	}
	answer, err := client.Do(request)
	if err != nil {
		return Response{}, errDropped
	}
	defer func() { _ = answer.Body.Close() }()

	status := answer.StatusCode
	if call.Refusal != nil && status >= 300 {
		*call.Refusal = Refusal{Status: status}
		if n, ok := compat.ParseInt(answer.Header.Get("Retry-After"), 32); ok {
			call.Refusal.RetryAfter = new(int32(n))
		}
		// Only for the reason, so without it the status has to do.
		if reason, err := read(answer.Body, 16*1024); err == nil {
			call.Refusal.Body = reason
		}
	}
	switch {
	case status == http.StatusNotFound:
		return Response{}, ErrNotFound
	case status == http.StatusTooManyRequests, status == http.StatusServiceUnavailable:
		return Response{}, ErrBusy
	case status >= 500:
		return Response{}, ErrUnavailable
	case status == http.StatusNoContent:
		return Response{}, nil
	case status != http.StatusOK:
		return Response{}, ErrBadResponse
	}
	data, err := read(answer.Body, call.MaxBody)
	if err != nil {
		return Response{}, err
	}
	return Response{ContentType: strings.TrimSpace(answer.Header.Get("Content-Type")), Body: data}, nil
}

func read(body io.Reader, most int64) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(body, most+1))
	if err != nil {
		return nil, ErrUnavailable
	}
	if int64(len(data)) > most {
		return nil, ErrBadResponse
	}
	return data, nil
}
