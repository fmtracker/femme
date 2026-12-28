package tests

import (
	"net/http"
	"strconv"
	"strings"
	"testing"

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
