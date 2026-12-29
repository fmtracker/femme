package art

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/fmtracker/femme/internal/upstream"
)

// spotifyWith serves tokens with tokenStatus and searches with searchStatus,
// counting calls to each.
func spotifyWith(t *testing.T, tokenStatus, searchStatus int) (s *spotify, tokenCalls, searchCalls *int) {
	t.Helper()
	tokenCalls, searchCalls = new(int), new(int)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/token" {
			*tokenCalls++
			w.WriteHeader(tokenStatus)
			fmt.Fprint(w, `{"access_token":"tok","expires_in":3600}`)
			return
		}
		*searchCalls++
		w.WriteHeader(searchStatus)
		fmt.Fprint(w, `{"error":{"status":403,"message":"Active premium subscription required for the owner of the app."}}`)
	}))
	t.Cleanup(srv.Close)
	s = spotifyAt(srv.URL, "")
	return s, tokenCalls, searchCalls
}

func TestSpotifyBudget(t *testing.T) {
	s, _, searches := spotifyWith(t, http.StatusOK, http.StatusForbidden)
	for range spotifyBurst {
		_, _ = s.Fetch(t.Context(), albumQ)
	}
	_, err := s.Fetch(t.Context(), albumQ)
	if !errors.Is(err, errResting) {
		t.Fatalf("over budget: got %v, want errResting", err)
	}
	if *searches != spotifyBurst {
		t.Fatalf("search calls=%d, want %d (none once spent)", *searches, spotifyBurst)
	}

	// pipeline moves on to the next source instead of waiting.
	p := pipeline{s, stubSource{name: "deezer", art: &Image{Source: "deezer"}}}
	if a, err := p.Fetch(t.Context(), albumQ); err != nil || a.Source != "deezer" {
		t.Fatalf("fallback: got %v, %v", a, err)
	}
}

func TestSpotifyRemembersAcrossRestarts(t *testing.T) {
	limited := false
	const cover = jpegStart + "cover"
	searches := 0
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/api/token":
			fmt.Fprint(w, `{"access_token":"tok","expires_in":3600}`)
		case r.URL.Path == "/img":
			fmt.Fprint(w, cover)
		case limited:
			searches++
			w.Header().Set("Retry-After", "3600")
			w.WriteHeader(http.StatusTooManyRequests)
		default:
			searches++
			album, _, _ := strings.Cut(strings.TrimPrefix(r.URL.Query().Get("q"), "album:"), " artist:")
			fmt.Fprintf(w, `{"albums":{"items":[{"name":%q,"artists":[{"name":"Radiohead"}],"images":[{"url":"%s/img"}]}]}}`, album, srv.URL)
		}
	}))
	t.Cleanup(srv.Close)
	file := filepath.Join(t.TempDir(), "state.json")
	start := func() *spotify {
		s := spotifyAt(srv.URL, file)
		s.day.max = 3
		return s
	}
	other := func(album string) query { return query{Kind: kindAlbum, Artist: "Radiohead", Album: album} }

	if a, err := start().Fetch(t.Context(), albumQ); err != nil || string(a.Body) != cover {
		t.Fatalf("first: %v, %v", a, err)
	}
	if a, err := start().Fetch(t.Context(), albumQ); err != nil || string(a.Body) != cover || searches != 1 {
		t.Fatalf("after a restart: %v, %v, %d searches; want the cover without another", a, err, searches)
	}

	limited = true
	if _, err := start().Fetch(t.Context(), other("Amnesiac")); !errors.Is(err, errResting) || searches != 2 {
		t.Fatalf("limited: %v, %d searches", err, searches)
	}
	limited = false
	s := start()
	if _, err := s.Fetch(t.Context(), other("Amnesiac")); !errors.Is(err, errResting) || searches != 2 {
		t.Fatalf("restart during the limit: %v, %d searches; want no more", err, searches)
	}

	delete(s.HTTP.rests, s.apiHost()) // the limit is over
	if _, err := s.Fetch(t.Context(), other("Amnesiac")); err != nil || searches != 3 {
		t.Fatalf("after the limit: %v, %d searches", err, searches)
	}
	if _, err := start().Fetch(t.Context(), other("The Bends")); !errors.Is(err, errResting) || searches != 3 {
		t.Fatalf("restart with the day used up: %v, %d searches; want no more", err, searches)
	}
}

func TestSpotifyStartsWithABrokenStateFile(t *testing.T) {
	file := filepath.Join(t.TempDir(), "state.json")
	if err := os.WriteFile(file, []byte(`{"found":`), 0o600); err != nil {
		t.Fatal(err)
	}
	s, _, searches := spotifyWith(t, http.StatusOK, http.StatusForbidden)
	s.load(file)
	if _, err := s.Fetch(t.Context(), albumQ); !errors.Is(err, errNoAccess) || *searches != 1 {
		t.Fatalf("got %v and %d searches, want Spotify's answer", err, *searches)
	}
}

func TestSpotifySearchesAgainWhenAnImageIsGone(t *testing.T) {
	searches := 0
	srv := fakeUpstream(t, map[string]func(string) string{
		"/api/token": func(string) string { return `{"access_token":"tok","expires_in":3600}` },
		"/v1/search": func(b string) string {
			searches++
			return `{"albums":{"items":[{"name":"Kid A","artists":[{"name":"Radiohead"}],"images":[{"url":"` + b + `/gone"}]}]}}`
		},
	})
	s := spotifyAt(srv.URL, "")
	for range 2 {
		if _, err := s.Fetch(t.Context(), albumQ); !errors.Is(err, upstream.ErrNotFound) {
			t.Fatalf("got %v, want upstream.ErrNotFound", err)
		}
	}
	if searches != 2 {
		t.Fatalf("searched %d times, want 2", searches)
	}
}

func TestWindow(t *testing.T) {
	w := window{max: 2, period: 24 * time.Hour}
	now := time.Now()
	if !w.take(now) || !w.take(now.Add(time.Hour)) || w.take(now.Add(23*time.Hour)) {
		t.Fatalf("2 a day not enforced")
	}
	if !w.take(now.Add(24*time.Hour)) || w.take(now.Add(24*time.Hour)) {
		t.Fatalf("want exactly the first one back after a day")
	}
}

func TestBudgetRefills(t *testing.T) {
	b := newBudget(1, 2)
	if !b.take() || !b.take() || b.take() {
		t.Fatalf("burst of 2 not enforced")
	}
	b.last = b.last.Add(-1500 * time.Millisecond) // 1.5s later: one token back
	if !b.take() || b.take() {
		t.Fatalf("refill wrong")
	}
}

func TestSpotifyRetriesTokenAfterPause(t *testing.T) {
	s, tokens, _ := spotifyWith(t, http.StatusBadRequest, http.StatusOK)
	_, _ = s.Fetch(t.Context(), albumQ)
	s.retryAt = time.Now().Add(-time.Second) // pause over
	_, _ = s.Fetch(t.Context(), albumQ)
	if *tokens != 2 {
		t.Fatalf("token calls=%d, want 2 (retry after pause)", *tokens)
	}
}

func TestSpotifyTokenReuse(t *testing.T) {
	cases := []struct {
		name                  string
		tokenStatus, search   int
		wantToken, wantSearch int
	}{
		// 403 means the token is fine but not allowed: keep it.
		{"search 403 keeps token", http.StatusOK, http.StatusForbidden, 1, 10},
		// 401 means the token itself was rejected: drop it, but pause before
		// fetching another so a persistent 401 can't flood either endpoint.
		{"search 401 drops token, then pauses", http.StatusOK, http.StatusUnauthorized, 1, 1},
		// Failing token endpoint is asked once, then held off.
		{"token 400 is throttled", http.StatusBadRequest, http.StatusOK, 1, 0},
		{"token 403 is throttled", http.StatusForbidden, http.StatusOK, 1, 0},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			s, tokens, searches := spotifyWith(t, c.tokenStatus, c.search)
			for range 10 {
				if _, err := s.Fetch(t.Context(), albumQ); err == nil {
					t.Fatalf("expected error")
				}
			}
			if *tokens != c.wantToken || *searches != c.wantSearch {
				t.Fatalf("token calls=%d search calls=%d, want %d/%d", *tokens, *searches, c.wantToken, c.wantSearch)
			}
		})
	}
}
