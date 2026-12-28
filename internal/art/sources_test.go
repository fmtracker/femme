package art

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/fmtracker/femme/internal/config"
	"github.com/fmtracker/femme/internal/upstream"
)

const jpegStart = "\xff\xd8\xff"

// spotifyAt has credentials, and asks the server at base. file may be empty.
func spotifyAt(base, file string) *spotify {
	c := config.Default()
	c.SpotifyAPIURL, c.SpotifyAuthURL = base, base
	c.SpotifyClientID, c.SpotifyClientSecret, c.SpotifyState = "id", "secret", file
	return newSpotify(newClient(), c)
}

// fakeUpstream serves canned JSON per path and "/img/<name>" images.
func fakeUpstream(t *testing.T, routes map[string]func(base string) string) *httptest.Server {
	t.Helper()
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if len(r.URL.Path) > 5 && r.URL.Path[:5] == "/img/" {
			w.Header().Set("Content-Type", "image/jpeg")
			fmt.Fprint(w, jpegStart+r.URL.Path[5:])
			return
		}
		body, ok := routes[r.URL.Path]
		if !ok {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, body(srv.URL))
	}))
	t.Cleanup(srv.Close)
	return srv
}

func fetched(t *testing.T, s source, q query) string {
	t.Helper()
	a, err := s.Fetch(t.Context(), q)
	if err != nil {
		t.Fatalf("%s: %v", s.Name(), err)
	}
	if a.Source != s.Name() || a.ContentType != "image/jpeg" {
		t.Fatalf("%s: source=%q ct=%q", s.Name(), a.Source, a.ContentType)
	}
	return strings.TrimPrefix(string(a.Body), jpegStart)
}

var (
	albumQ  = query{Kind: kindAlbum, Artist: "Radiohead", Album: "Kid A", Size: Large}
	artistQ = query{Kind: kindArtist, Artist: "Radiohead", Size: Small}
)

func TestDeezer(t *testing.T) {
	srv := fakeUpstream(t, map[string]func(string) string{
		"/search/album": func(b string) string {
			return `{"data":[
				{"title":"Other","artist":{"name":"Someone"},"cover_xl":"` + b + `/img/wrong"},
				{"title":"kid a","artist":{"name":"radiohead"},"cover_xl":"` + b + `/img/kida-xl","cover_big":"` + b + `/img/kida-big"}]}`
		},
		"/search/artist": func(b string) string {
			return `{"data":[{"name":"Radiohead","picture_small":"` + b + `/img/rh-small"}]}`
		},
	})
	s := newDeezer(newClient(), srv.URL)
	if got := fetched(t, s, albumQ); got != "kida-xl" {
		t.Fatalf("album image %q", got)
	}
	if got := fetched(t, s, artistQ); got != "rh-small" {
		t.Fatalf("artist image %q", got)
	}
	for _, c := range []struct {
		q     query
		guess bool
	}{
		{albumQ, false},
		{artistQ, false},
		{query{Kind: kindAlbum, Artist: "Radiohead", Album: "Amnesiac"}, true},
		{query{Kind: kindAlbum, Artist: "Ye", Album: "Kid A"}, true},
		{query{Kind: kindArtist, Artist: "Ye"}, true},
	} {
		if a, err := s.Fetch(t.Context(), c.q); err != nil || a.Guess != c.guess {
			t.Fatalf("%v: got %v, %v; want guess %v", c.q, a, err, c.guess)
		}
	}
}

func TestAppleMusic(t *testing.T) {
	srv := fakeUpstream(t, map[string]func(string) string{
		"/v1/catalog/us/search": func(b string) string {
			return `{"results":{"albums":{"data":[
				{"attributes":{"name":"Kid A","artistName":"Radiohead","artwork":{"url":"` + b + `/img/{w}x{h}"}}}]}}}`
		},
	})
	if _, err := newAppleMusic(newClient(), srv.URL, "").Fetch(t.Context(), albumQ); !errors.Is(err, errNoAccess) {
		t.Fatalf("no token: %v", err)
	}
	s := newAppleMusic(newClient(), srv.URL, "tok")
	if got := fetched(t, s, albumQ); got != "1200x1200" {
		t.Fatalf("album image %q", got)
	}
	if _, err := s.Fetch(t.Context(), artistQ); !errors.Is(err, upstream.ErrNotFound) {
		t.Fatalf("empty artists: %v", err)
	}
}

func TestSpotify(t *testing.T) {
	tokenCalls, searches := 0, 0
	srv := fakeUpstream(t, map[string]func(string) string{
		"/api/token": func(string) string {
			tokenCalls++
			return `{"access_token":"tok","expires_in":3600}`
		},
		"/v1/search": func(b string) string {
			searches++
			return `{"artists":{"items":[]},"albums":{"items":[{"name":"Kid A","artists":[{"name":"Radiohead"}],
				"images":[{"url":"` + b + `/img/640"},{"url":"` + b + `/img/300"},{"url":"` + b + `/img/64"}]}]}}`
		},
	})
	if _, err := newSpotify(newClient(), config.Default()).Fetch(t.Context(), albumQ); !errors.Is(err, errNoAccess) {
		t.Fatalf("no creds: %v", err)
	}
	s := spotifyAt(srv.URL, "")
	if got := fetched(t, s, albumQ); got != "640" {
		t.Fatalf("large image %q", got)
	}
	small := albumQ
	small.Size = Small
	if got := fetched(t, s, small); got != "64" {
		t.Fatalf("small image %q", got)
	}
	for range 2 {
		if _, err := s.Fetch(t.Context(), artistQ); !errors.Is(err, upstream.ErrNotFound) {
			t.Fatalf("no artist: got %v, want upstream.ErrNotFound", err)
		}
	}
	if searches != 2 {
		t.Fatalf("searched %d times, want once for the album and once for the artist", searches)
	}
	if tokenCalls != 1 {
		t.Fatalf("token fetched %d times, want 1", tokenCalls)
	}
}

func TestUpstreamStatusMapping(t *testing.T) {
	cases := map[int]error{http.StatusNotFound: upstream.ErrNotFound, http.StatusForbidden: errNoAccess}
	for code, want := range cases {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(code) }))
		s := newDeezer(newClient(), srv.URL)
		_, err := s.Fetch(t.Context(), albumQ)
		srv.Close()
		if !errors.Is(err, want) {
			t.Fatalf("status %d: got %v, want %v", code, err, want)
		}
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusInternalServerError) }))
	defer srv.Close()
	s := newDeezer(newClient(), srv.URL)
	_, err := s.Fetch(t.Context(), albumQ)
	if err == nil || errors.Is(err, upstream.ErrNotFound) || errors.Is(err, errNoAccess) {
		t.Fatalf("500: got %v, want upstream error", err)
	}
}

func TestLimitedSourceIsLeftAlone(t *testing.T) {
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls++
		w.Header().Set("Retry-After", "3600")
		w.WriteHeader(http.StatusTooManyRequests)
	}))
	defer srv.Close()
	limited := newDeezer(newClient(), srv.URL)
	p := pipeline{limited, stubSource{name: "next", art: &Image{Source: "next"}}}
	for range 3 {
		if got, err := p.Fetch(t.Context(), albumQ); err != nil || got.Source != "next" {
			t.Fatalf("got %v, %v; want the next source", got, err)
		}
	}
	if calls != 1 {
		t.Fatalf("asked %d times, want 1", calls)
	}
	// The limited source may have it, so this is no miss.
	p[1] = stubSource{name: "next", err: upstream.ErrNotFound}
	if _, err := p.Fetch(t.Context(), albumQ); !errors.Is(err, errResting) {
		t.Fatalf("got %v, want errResting", err)
	}
}

func TestDeezerQuotaIsNoMiss(t *testing.T) {
	srv := fakeUpstream(t, map[string]func(string) string{
		"/search/album":  func(string) string { return `{"error":{"type":"Exception","message":"Quota limit exceeded","code":4}}` },
		"/search/artist": func(string) string { return `{"data":[]}` },
	})
	s := newDeezer(newClient(), srv.URL)
	if _, err := s.Fetch(t.Context(), artistQ); !errors.Is(err, upstream.ErrNotFound) {
		t.Fatalf("empty: got %v, want upstream.ErrNotFound", err)
	}
	for _, q := range []query{albumQ, artistQ} {
		if _, err := s.Fetch(t.Context(), q); !errors.Is(err, errResting) {
			t.Fatalf("%s: got %v, want errResting", q.Kind, err)
		}
	}
}

func TestRetryAfter(t *testing.T) {
	for _, c := range []struct {
		seconds *int32
		want    time.Duration
	}{{new(int32(7)), 7 * time.Second}, {nil, 30 * time.Second}, {new(int32(-1)), 30 * time.Second}} {
		if got := retryAfter(c.seconds); got != c.want {
			t.Fatalf("got %s, want %s", got, c.want)
		}
	}
}
