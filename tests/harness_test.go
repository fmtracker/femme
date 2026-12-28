// Package tests drives a whole server over HTTP, each test with a database of its own.
// Run them through scripts/with-postgres.sh.
package tests

import (
	"bytes"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"io"
	"net"
	"net/http"
	"os"
	"strings"
	"testing"

	"github.com/fmtracker/femme/internal/api"
	"github.com/fmtracker/femme/internal/apptest"
	"github.com/fmtracker/femme/internal/auth"
	"github.com/fmtracker/femme/internal/catalog"
	"github.com/fmtracker/femme/internal/compat"
	"github.com/fmtracker/femme/internal/config"
	"github.com/fmtracker/femme/internal/scrobbles"
)

// server is a migrated database and a real server on a free port.
type server struct {
	*apptest.App
	t    *testing.T
	base string
}

// start runs a server. change may be nil, or set fields of the configuration. The test runs in
// parallel with others.
func start(t *testing.T, change func(*config.Config)) *server {
	t.Helper()
	t.Parallel()
	a := apptest.Start(t, change)
	listener, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	s := api.New(a.App)
	go func() { _ = s.Serve(listener) }()
	t.Cleanup(func() { _ = s.Close() })
	return &server{App: a, t: t, base: "http://" + listener.Addr().String()}
}

// response is an answer, read to its end.
type response struct {
	status int
	head   http.Header
	body   string
}

// header is the value of a header, and "" when the answer has none.
func (r response) header(name string) string { return r.head.Get(name) }

// Requests do not follow redirects, and each has a connection of its own.
var client = &http.Client{
	Transport:     &http.Transport{DisableKeepAlives: true, DisableCompression: true},
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

// request sends headers written as "Name: value".
func (s *server) request(method, path, body string, headers ...string) response {
	s.t.Helper()
	r, err := http.NewRequestWithContext(s.t.Context(), method, s.base+path, strings.NewReader(body))
	if err != nil {
		s.t.Fatal(err)
	}
	for _, line := range headers {
		name, value, _ := strings.Cut(line, ": ")
		r.Header.Add(name, value)
	}
	answer, err := client.Do(r)
	if err != nil {
		s.t.Fatalf("%s %s: %v", method, path, err)
	}
	defer func() { _ = answer.Body.Close() }()
	data, err := io.ReadAll(answer.Body)
	if err != nil {
		s.t.Fatalf("%s %s: %v", method, path, err)
	}
	return response{status: answer.StatusCode, head: answer.Header, body: string(data)}
}

// object is a JSON object in a request.
type object = map[string]any

// json sends body as JSON unless it is nil, with `Authorization: Bearer <token>` unless that is empty.
func (s *server) json(method, path, token string, body any) response {
	s.t.Helper()
	text := ""
	if body != nil {
		data, err := json.Marshal(body, json.Deterministic(true))
		if err != nil {
			s.t.Fatal(err)
		}
		text = string(data)
	}
	if token == "" {
		return s.request(method, path, text)
	}
	return s.request(method, path, text, "Authorization: Bearer "+token)
}

// want fails the test unless the answer has the status.
func (s *server) want(status int, r response) response {
	s.t.Helper()
	if r.status != status {
		s.t.Fatalf("status %d, want %d: %.500s", r.status, status, r.body)
	}
	return r
}

// parse reads the JSON of an answer. Members T does not have are ignored; one it has must be there.
func parse[T any](t *testing.T, r response) T {
	t.Helper()
	var v T
	if err := compat.Unmarshal([]byte(r.body), &v); err != nil {
		t.Fatalf("%v in %.500s", err, r.body)
	}
	return v
}

// float is a number in an answer; no request has any, so compat does not read them.
type float float64

// DecodeFrom reads the next value of d.
func (f *float) DecodeFrom(d *jsontext.Decoder) error { return json.UnmarshalDecode(d, (*float64)(f)) }

// read is the parsed answer to a GET, which has to be 200. token may be empty.
func read[T any](s *server, path, token string) T {
	s.t.Helper()
	return parse[T](s.t, s.want(http.StatusOK, s.json(http.MethodGet, path, token, nil)))
}

type user struct {
	id    int64
	name  string
	token string
}

// user creates a signed-in user directly, skipping password hashing and the registration limit.
func (s *server) user(name string) user {
	s.t.Helper()
	id := s.User(name)
	return user{id: id, name: name, token: s.newToken(id, auth.TokenSession)}
}

// submit stores plays without HTTP. All have to be accepted.
func (s *server) submit(userID int64, items ...catalog.Submission) {
	s.t.Helper()
	outcomes, err := scrobbles.Submit(s.t.Context(), s.App.App, userID, scrobbles.SourceNative, items)
	if err != nil {
		s.t.Fatal(err)
	}
	for i, outcome := range outcomes {
		if outcome != scrobbles.OutcomeAccepted {
			s.t.Fatalf("play %d is %s", i, outcome)
		}
	}
}

func (s *server) newToken(userID int64, kind auth.TokenKind) string {
	s.t.Helper()
	token, err := auth.CreateToken(s.t.Context(), s.App.Queries(), userID, kind, nil)
	if err != nil {
		s.t.Fatal(err)
	}
	return token.Text
}

// equal fails the test when got is something else.
func equal[T comparable](t *testing.T, want, got T) {
	t.Helper()
	if got != want {
		t.Fatalf("got %v, want %v", got, want)
	}
}

// equalPtr is equal for a value that can be null and here is not.
func equalPtr[T comparable](t *testing.T, want T, got *T) {
	t.Helper()
	if got == nil {
		t.Fatalf("got null, want %v", want)
	}
	equal(t, want, *got)
}

// contains fails the test unless text has the part.
func contains(t *testing.T, text, part string) {
	t.Helper()
	if !strings.Contains(text, part) {
		t.Fatalf("no %q in %.1000s", part, text)
	}
}

func fixture(t *testing.T, name string) string {
	t.Helper()
	data, err := os.ReadFile("fixtures/" + name)
	if err != nil {
		t.Fatal(err)
	}
	return string(bytes.TrimSpace(data))
}
