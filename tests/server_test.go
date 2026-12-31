package tests

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/fmtracker/femme/internal/config"
)

func TestAnUnknownRouteIsAJSON404(t *testing.T) {
	s := start(t, nil)
	r := s.want(404, s.request(http.MethodGet, "/v1/nothing", ""))
	equal(t, `{"error":{"code":"not_found","message":"no such route"}}`, r.body)
}

func TestHealthzReportsWhetherTheDatabaseAnswers(t *testing.T) {
	s := start(t, nil)
	equal(t, `{"status":"ok"}`, s.want(200, s.request(http.MethodGet, "/healthz", "")).body)
	s.Pool.Close()
	equal(t, `{"status":"unavailable"}`, s.want(503, s.request(http.MethodGet, "/healthz", "")).body)
}

func TestCORSHeadersAppearOnlyForTheConfiguredOrigin(t *testing.T) {
	s := start(t, func(c *config.Config) { c.CORSOrigin = "https://site.example" })
	preflight := s.want(204, s.request(http.MethodOptions, "/healthz", "", "Origin: https://site.example", "Sec-Fetch-Mode: cors"))
	equal(t, "https://site.example", preflight.header("Access-Control-Allow-Origin"))
	other := s.request(http.MethodGet, "/healthz", "", "Origin: https://evil.example")
	equal(t, "", other.header("Access-Control-Allow-Origin"))
}

// chunked sends a body without saying how long it is.
func (s *server) chunked(method, path, body, token string) response {
	s.t.Helper()
	r, err := http.NewRequestWithContext(s.t.Context(), method, s.base+path, io.MultiReader(strings.NewReader(body)))
	if err != nil {
		s.t.Fatal(err)
	}
	equal(s.t, 0, r.ContentLength) // unknown, so the client sends chunks
	r.Header.Set("Authorization", "Bearer "+token)
	answer, err := client.Do(r)
	if err != nil {
		s.t.Fatal(err)
	}
	defer func() { _ = answer.Body.Close() }()
	data, err := io.ReadAll(answer.Body)
	if err != nil {
		s.t.Fatal(err)
	}
	return response{status: answer.StatusCode, head: answer.Header, body: string(data)}
}

func TestABodyInChunksHasTheSameLimit(t *testing.T) {
	s := start(t, nil)
	user := s.user("ida")
	const limit = 2 * 1024 * 1024
	play := func(size int, at string) string {
		text := `{"scrobbles":[{"artist":"A","title":"T","listened_at":` + at + `}]}`
		return text + strings.Repeat(" ", size-len(text))
	}
	s.want(200, s.chunked(http.MethodPost, "/v1/scrobbles", play(100, "1700000000"), user.token))
	s.want(200, s.chunked(http.MethodPost, "/v1/scrobbles", play(limit, "1700000300"), user.token))
	s.want(200, s.request(http.MethodPost, "/v1/scrobbles", play(limit, "1700000600"), "Authorization: Bearer "+user.token))
	s.Expect(3, "select count(*) from scrobbles")

	refused := s.want(413, s.chunked(http.MethodPost, "/v1/scrobbles", play(limit+1, "1700000900"), user.token))
	equal(t, "Request body is too big", refused.body)
	// An import can be larger, but only when it says how large.
	s.want(413, s.chunked(http.MethodPost, "/v1/me/imports", play(limit+1, "1700000900"), user.token))
	s.Expect(3, "select count(*) from scrobbles")
	s.Expect(0, "select count(*) from imports")
}

func TestUploadsThatNeverEndDoNotTakeAllTheMemory(t *testing.T) {
	s := start(t, func(c *config.Config) { c.CORSOrigin = "https://site.example" })
	large := strings.Repeat(" ", 100*1024)
	login := func() response { return s.request(http.MethodPost, "/v1/auth/login", large) }
	// Each gives its place back, also one that does not say how large it is.
	for range 40 {
		s.want(400, login())
		s.want(400, s.chunked(http.MethodPost, "/v1/auth/login", large, "none"))
	}
	s.want(413, s.request(http.MethodGet, "/healthz", large))

	half := fmt.Sprintf("POST /v1/auth/login HTTP/1.1\r\nHost: femme\r\nContent-Length: %d\r\n\r\n%s", len(large)+1, large)
	var held []net.Conn
	hold := func() {
		conn, err := net.Dial("tcp", strings.TrimPrefix(s.base, "http://"))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = conn.Close() })
		_, _ = io.WriteString(conn, half) // fails when the server refused it
		held = append(held, conn)
	}
	for range 32 {
		hold()
	}
	refused := login()
	// login takes a place itself, which one of those above may have missed.
	for i := 0; refused.status == 400 && i < 200; i++ {
		hold()
		refused = login()
	}
	s.want(503, refused)
	equal(t, "10", refused.header("Retry-After"))
	equal(t, "https://site.example", refused.header("Access-Control-Allow-Origin"))
	s.want(400, s.request(http.MethodPost, "/v1/auth/login", large[:64*1024]))

	for _, conn := range held {
		_ = conn.Close()
	}
	// The server takes a moment to notice that they left.
	freed := login()
	for i := 0; freed.status == 503 && i < 500; i++ {
		time.Sleep(10 * time.Millisecond)
		freed = login()
	}
	s.want(400, freed)
}

func TestAClientThatStillSendsARefusedBodyGetsTheAnswer(t *testing.T) {
	s := start(t, nil)
	conn, err := net.Dial("tcp", strings.TrimPrefix(s.base, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	half := strings.Repeat(" ", 50*1024)
	if _, err := fmt.Fprintf(conn, "GET /healthz HTTP/1.1\r\nHost: femme\r\nConnection: close\r\nContent-Length: %d\r\n\r\n%s", 2*len(half), half); err != nil {
		t.Fatal(err)
	}
	// Time for a server that does not wait to close the connection.
	time.Sleep(200 * time.Millisecond)
	if _, err := io.WriteString(conn, half); err != nil {
		t.Fatal(err)
	}
	answer, err := io.ReadAll(conn)
	if err != nil {
		t.Fatal(err)
	}
	contains(t, string(answer), "HTTP/1.1 413 ")
}

func TestCountedReadsSayWhatIsLeftOfTheLimit(t *testing.T) {
	s := start(t, func(c *config.Config) { c.AnonRate, c.CORSOrigin = 2, "*" })
	user := s.user("gil")
	for i, want := range []struct {
		path, left string
		status     int
	}{{"/v1/users/gil", "1", 200}, {"/2.0/?method=user.getinfo&user=gil&api_key=x&format=json", "0", 200}, {"/v1/users/gil", "0", 429}} {
		r := s.want(want.status, s.request(http.MethodGet, want.path, ""))
		equal(t, "2", r.header("X-RateLimit-Limit"))
		equal(t, want.left, r.header("X-RateLimit-Remaining"))
		if n, err := strconv.Atoi(r.header("X-RateLimit-Reset-In")); err != nil || n <= 50 || n > 60 {
			t.Errorf("reset in %q", r.header("X-RateLimit-Reset-In"))
		}
		equal(t, i == 2, r.header("Retry-After") != "")
		contains(t, r.header("Access-Control-Expose-Headers"), "X-RateLimit-Remaining")
	}
	// The wait is what is left of the minute, not always a whole one.
	s.Exec("update rate_limits set window_start = now() - interval '40 seconds'")
	if n, err := strconv.Atoi(s.request(http.MethodGet, "/v1/users/gil", "").header("Retry-After")); err != nil || n <= 10 || n > 20 {
		t.Errorf("wait %d, %v", n, err)
	}
	// As when another request started the window a moment later than this one began.
	s.Exec("update rate_limits set window_start = now() + interval '5 seconds'")
	equal(t, "60", s.request(http.MethodGet, "/v1/users/gil", "").header("Retry-After"))

	own := s.want(200, s.json(http.MethodGet, "/v1/users/gil", user.token, nil))
	equal(t, "", own.header("X-RateLimit-Limit"))
}

func TestAReadThatDidNotChangeIsAnsweredWithoutItsBody(t *testing.T) {
	s := start(t, nil)
	user := s.user("hal")
	for _, path := range []string{"/v1/users/hal", "/2.0/?method=user.getrecenttracks&user=hal&api_key=x&format=json", "/2.0/?method=user.getrecenttracks&user=hal&api_key=x"} {
		s.Exec("delete from now_playing")
		first := s.want(200, s.request(http.MethodGet, path, ""))
		equal(t, "private, no-cache", first.header("Cache-Control"))
		tag := first.header("ETag")
		for _, known := range []string{tag, strings.TrimPrefix(tag, "W/"), `"other", ` + tag, "*"} {
			again := s.want(304, s.request(http.MethodGet, path, "", "If-None-Match: "+known))
			equal(t, tag, again.header("ETag"))
			// It would have to be the length of the body that was left out.
			equal(t, "", again.header("Content-Length"))
		}
		s.want(204, s.json(http.MethodPut, "/v1/now-playing", user.token, object{"artist": "A", "title": "B"}))
		changed := s.want(200, s.request(http.MethodGet, path, "", "If-None-Match: "+tag))
		equal(t, true, changed.body != "")
	}
	// An error and a token are nothing to keep.
	for _, path := range []string{"/v1/users/nobody", "/2.0/?method=auth.gettoken&api_key=x&format=json"} {
		other := s.request(http.MethodGet, path, "", "If-None-Match: *")
		equal(t, true, other.status != 304)
		equal(t, "", other.header("ETag"))
	}
}

func TestAReadEndsWhenItsClientLeaves(t *testing.T) {
	s := start(t, nil)
	ada := s.user("ada")
	tx, err := s.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(t.Context()) }()
	if _, err := tx.Exec(t.Context(), "lock table scrobbles"); err != nil {
		t.Fatal(err)
	}
	waiting := func(want int64) {
		t.Helper()
		for range 100 {
			if s.Count("select count(*) from pg_stat_activity where datname = current_database() and wait_event_type = 'Lock'") == want {
				return
			}
			time.Sleep(50 * time.Millisecond)
		}
		t.Fatalf("never had %d queries that wait", want)
	}
	ctx, leave := context.WithCancel(t.Context())
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, s.base+"/v1/users/ada/stats/summary", nil)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Authorization", "Bearer "+ada.token)
	go func() {
		if answer, err := client.Do(request); err == nil {
			_ = answer.Body.Close()
		}
	}()
	waiting(1)
	leave()
	waiting(0)
}
