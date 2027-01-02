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
		{query{Kind: kindAlbum, Artist: "Radiohead", Album: "Kid A (Deluxe)"}, true},
	} {
		if a, err := s.Fetch(t.Context(), c.q); err != nil || a.Guess != c.guess {
			t.Fatalf("%v: got %v, %v; want guess %v", c.q, a, err, c.guess)
		}
	}
}

// Deezer names an image even when it has none, and answers with a gray one there.
func TestDeezersPlaceholderIsAMiss(t *testing.T) {
	for _, hash := range []string{"", "d41d8cd98f00b204e9800998ecf8427e"} {
		srv := fakeUpstream(t, map[string]func(string) string{
			"/search/album": func(b string) string {
				return `{"data":[{"title":"Kid A","artist":{"name":"Radiohead"},"cover_xl":"` + b + `/img/cover/` + hash + `/1000x1000-000000-80-0-0.jpg"}]}`
			},
			"/search/artist": func(b string) string {
				return `{"data":[{"name":"Radiohead","picture_small":"` + b + `/img/artist/` + hash + `/56x56-000000-80-0-0.jpg"}]}`
			},
		})
		for _, q := range []query{albumQ, artistQ} {
			if a, err := newDeezer(newClient(), srv.URL).Fetch(t.Context(), q); !errors.Is(err, upstream.ErrNotFound) {
				t.Errorf("%s with hash %q: got %v, %v; want upstream.ErrNotFound", q.Kind, hash, a, err)
			}
		}
	}
}

// What a search has first is by anyone. "Ye" once got the "Graduation" of Yellopain.
func TestBest(t *testing.T) {
	type item struct{ artist, title string }
	names := func(i item) ([]string, string) { return []string{i.artist}, i.title }
	album := func(artist, title string) query { return query{Kind: kindAlbum, Artist: artist, Album: title} }
	for _, c := range []struct {
		q     query
		items []item
		want  int // -1 is none
		guess bool
	}{
		{album("Ye", "Graduation"), []item{{"Yellopain", "Graduation"}, {"Kanye West", "Graduation"}}, -1, false},
		{album("Radiohead", "Amnesiac"), []item{{"Radiohead", "Kid A"}}, -1, false},
		{album("A", "T"), nil, -1, false},
		{album("Marc Seguí", "Tiroteo"), []item{{"Los Elegantes", "Tiroteo"}, {"Marc Segui", "Tiroteo (Remix)"}, {"Marc Segui", "Tiroteo"}}, 2, false},
		{album("柊マグネタイト", "TETORIS"), []item{{"Hiiragi Magnetite", "Tetoris"}}, 0, true},
		{album("Jesse & Joy", "¿Con Quién? (Deluxe)"), []item{{"Jesse & Joy", "¿Con Quién? (iTunes Exclusive)"}}, 0, true},
		{album("Various Artists", "Radio, Vol. 2"), []item{{"VV.AA.", "Radio, Vol. 2"}}, 0, true},
		// These marks are no accents: they make another letter.
		{album("A", "がが"), []item{{"A", "かか"}}, -1, false},
		{query{Kind: kindArtist, Artist: "Ye"}, []item{{"Yellopain", ""}}, -1, false},
		{query{Kind: kindArtist, Artist: "ヨルシカ"}, []item{{"Yorushika", ""}}, 0, true},
	} {
		found, guess, err := best(c.items, c.q, names)
		if c.want < 0 {
			if !errors.Is(err, upstream.ErrNotFound) {
				t.Errorf("%v: got %v, %v; want none", c.q, found, err)
			}
		} else if err != nil || found != c.items[c.want] || guess != c.guess {
			t.Errorf("%v: got %v, guess %v, %v", c.q, found, guess, err)
		}
	}
}

func TestITunes(t *testing.T) {
	srv := fakeUpstream(t, map[string]func(string) string{
		"/search": func(b string) string {
			return `{"resultCount":2,"results":[
				{"artistName":"Radiohead","collectionName":"KID A MNESIA","artworkUrl100":"` + b + `/img/wrong-100x100bb.jpg"},
				{"artistName":"Radiohead","collectionName":"Kid A","artworkUrl100":"` + b + `/img/100x100bb.jpg"}]}`
		},
	})
	s := newITunes(newClient(), srv.URL)
	if got := fetched(t, s, albumQ); got != "1200x1200bb.jpg" {
		t.Fatalf("album image %q", got)
	}
	if a, err := s.Fetch(t.Context(), query{Kind: kindAlbum, Artist: "Radiohead", Album: "Amnesiac"}); !errors.Is(err, upstream.ErrNotFound) {
		t.Fatalf("another album: got %v, %v; want none", a, err)
	}
	// It is not asked for artists, which it has no pictures of.
	if _, err := s.Fetch(t.Context(), artistQ); !errors.Is(err, errNoAccess) {
		t.Fatalf("artist: %v", err)
	}
	for range itunesBurst {
		_, _ = s.Fetch(t.Context(), albumQ)
	}
	if _, err := s.Fetch(t.Context(), albumQ); !errors.Is(err, errResting) {
		t.Fatalf("over budget: got %v, want errResting", err)
	}
}

// tidalAt has credentials, and asks the server at base.
func tidalAt(base string) *tidal {
	c := config.Default()
	c.TidalAuthURL, c.TidalAPIURL, c.TidalClientID, c.TidalClientSecret = base, base+"/v2", "id", "secret"
	return newTidal(newClient(), c)
}

func TestTidal(t *testing.T) {
	tokens := 0
	srv := fakeUpstream(t, map[string]func(string) string{
		"/v1/oauth2/token": func(string) string {
			tokens++
			return `{"access_token":"tok","expires_in":86400}`
		},
		// What is included has no order. The first album is by someone else, and has the same name.
		"/v2/searchResults": func(b string) string {
			return `{"data":[{"id":"x","type":"searchResults","relationships":{
				"albums":{"data":[{"id":"1","type":"albums"},{"id":"2","type":"albums"}]},
				"artists":{"data":[{"id":"9","type":"artists"},{"id":"8","type":"artists"}]}}}],
			"included":[
				{"id":"b","type":"artworks","attributes":{"mediaType":"IMAGE","files":[
					{"href":"` + b + `/img/1080","meta":{"width":1080,"height":1080}},
					{"href":"` + b + `/img/160","meta":{"width":160,"height":160}},
					{"href":"` + b + `/img/640","meta":{"width":640,"height":640}}]}},
				{"id":"v","type":"artworks","attributes":{"mediaType":"VIDEO","files":[{"href":"` + b + `/img/video","meta":{"width":1080,"height":1080}}]}},
				{"id":"a","type":"artworks","attributes":{"mediaType":"IMAGE","files":[{"href":"` + b + `/img/wrong","meta":{"width":1080,"height":1080}}]}},
				{"id":"2","type":"albums","attributes":{"title":"Kid A"},"relationships":{"artists":{"data":[{"id":"8","type":"artists"}]},"coverArt":{"data":[{"id":"v","type":"artworks"},{"id":"b","type":"artworks"}]}}},
				{"id":"1","type":"albums","attributes":{"title":"Kid A"},"relationships":{"artists":{"data":[{"id":"9","type":"artists"}]},"coverArt":{"data":[{"id":"a","type":"artworks"}]}}},
				{"id":"8","type":"artists","attributes":{"name":"Radiohead"},"relationships":{"profileArt":{"data":[{"id":"b","type":"artworks"}]}}},
				{"id":"9","type":"artists","attributes":{"name":"Someone"},"relationships":{"profileArt":{"data":[{"id":"a","type":"artworks"}]}}}]}`
		},
	})
	if _, err := newTidal(newClient(), config.Default()).Fetch(t.Context(), albumQ); !errors.Is(err, errNoAccess) {
		t.Fatalf("no credentials: %v", err)
	}
	s := tidalAt(srv.URL)
	for size, want := range map[Size]string{Small: "160", Medium: "640", Large: "1080"} {
		sized := albumQ
		sized.Size = size
		if got := fetched(t, s, sized); got != want {
			t.Fatalf("%s album image %q, want %q", size, got, want)
		}
	}
	if got := fetched(t, s, artistQ); got != "160" {
		t.Fatalf("artist image %q", got)
	}
	if a, err := s.Fetch(t.Context(), query{Kind: kindAlbum, Artist: "Ye", Album: "Kid A"}); !errors.Is(err, upstream.ErrNotFound) {
		t.Fatalf("another artist: got %v, %v; want none", a, err)
	}
	if tokens != 1 {
		t.Fatalf("token fetched %d times, want 1", tokens)
	}
}

func TestTidalWithoutAnAnswerIsAMiss(t *testing.T) {
	asked := ""
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/oauth2/token" {
			fmt.Fprint(w, `{"access_token":"tok","expires_in":86400}`)
			return
		}
		asked = r.URL.Query().Get("filter[query]")
		fmt.Fprint(w, `{"data":[{"id":"x","type":"searchResults","relationships":{"albums":{"data":[]}}}]}`)
	}))
	t.Cleanup(srv.Close)
	long := query{Kind: kindAlbum, Artist: "Björk", Album: strings.Repeat("é", 300)}
	if _, err := tidalAt(srv.URL).Fetch(t.Context(), long); !errors.Is(err, upstream.ErrNotFound) {
		t.Fatalf("got %v, want upstream.ErrNotFound", err)
	}
	if want := "Björk " + strings.Repeat("é", 250); asked != want {
		t.Fatalf("asked for %q", asked)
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
