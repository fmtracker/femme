package tests

import (
	"bufio"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/fmtracker/femme/internal/apptest"
	"github.com/fmtracker/femme/internal/catalog"
	"github.com/fmtracker/femme/internal/config"
)

const (
	webpPixels   = "RIFF\x04\x00\x00\x00WEBP"
	releaseGroup = "48140466-cff6-3222-bd55-63c27e43190d"
)

// startArt runs a server that asks deezer, and returns the paths of the images of an album and artist
// whose names need escaping in a query string.
func startArt(t *testing.T, deezer string, change func(*config.Config)) (s *server, album, artist string) {
	t.Helper()
	s = start(t, func(c *config.Config) {
		if deezer != "" {
			c.DeezerURL = deezer
		}
		if change != nil {
			change(c)
		}
	})
	if _, err := catalog.Resolve(t.Context(), s.Queries(), catalog.Submission{Artist: "Björk", Title: "T", Album: new("Me & You")}); err != nil {
		t.Fatal(err)
	}
	s.Exec("update albums set mbid = $1", releaseGroup)
	return s, fmt.Sprintf("/v1/art/albums/%d", s.Count("select id from albums")), fmt.Sprintf("/v1/art/artists/%d", s.Count("select id from artists"))
}

func (s *server) art(path string, headers ...string) response {
	s.t.Helper()
	r := s.want(200, s.request(http.MethodGet, path, "", headers...))
	equal(s.t, "nosniff", r.header("X-Content-Type-Options"))
	return r
}

func (s *server) expectPlaceholder(path string) {
	s.t.Helper()
	r := s.art(path)
	equal(s.t, "placeholder", r.header("X-Art-Source"))
	equal(s.t, "image/svg+xml", r.header("Content-Type"))
	equal(s.t, "public, max-age=300", r.header("Cache-Control"))
	equal(s.t, true, strings.HasPrefix(r.body, "<svg"))
}

func TestDeezerAnswersForAlbumsAndArtists(t *testing.T) {
	deezer := apptest.StartUpstream(t,
		apptest.Route{Match: "/search/album?limit=5&q=Bj%C3%B6rk+Me+%26+You", Body: `{"data":[{"title":"Me & You","artist":{"name":"Björk"},"cover_medium":"{url}/cover"}]}`},
		apptest.Route{Match: "/search/artist?limit=5&q=Bj%C3%B6rk", Body: `{"data":[{"name":"Björk","picture_small":"{url}/picture"}]}`},
		apptest.Route{Match: "/cover", Body: pngPixels, ContentType: "image/png"},
		apptest.Route{Match: "/picture", Body: webpPixels, ContentType: "image/webp"},
	)
	s, albumPath, artistPath := startArt(t, deezer.URL, nil)
	album := s.art(albumPath)
	equal(t, "deezer", album.header("X-Art-Source"))
	equal(t, "image/png", album.header("Content-Type"))
	equal(t, "public, max-age=86400", album.header("Cache-Control"))
	equal(t, pngPixels, album.body)
	equal(t, webpPixels, s.art(artistPath+"?size=small").body)
}

func TestACoverIsFoundByAnotherNameOfTheArtist(t *testing.T) {
	deezer := apptest.StartUpstream(t,
		apptest.Route{Match: "/search/album?limit=5&q=Bjork+Gu%C3%B0mundsd%C3%B3ttir+Me+%26+You", Body: `{"data":[{"title":"Me & You","artist":{"name":"Bjork Guðmundsdóttir"},"cover_medium":"{url}/cover"}]}`},
		apptest.Route{Match: "/search/artist?limit=5&q=Bjork+Gu%C3%B0mundsd%C3%B3ttir", Body: `{"data":[{"name":"Bjork Guðmundsdóttir","picture_medium":"{url}/cover"}]}`},
		apptest.Route{Match: "/search/", Body: `{"data":[{"title":"Me & You","name":"Someone","artist":{"name":"Someone"},"cover_medium":"{url}/wrong","picture_medium":"{url}/wrong"}]}`},
		apptest.Route{Match: "/cover", Body: pngPixels, ContentType: "image/png"},
		apptest.Route{Match: "/wrong", Body: webpPixels, ContentType: "image/webp"},
	)
	s, album, artist := startArt(t, deezer.URL, nil)
	s.expectPlaceholder(artist)
	s.Exec("insert into artists (name, name_key, redirect_id) select $1, text_key($1), id from artists", "Bjork Guðmundsdóttir")
	equal(t, pngPixels, s.art(album).body)
	equal(t, pngPixels, s.art(artist+"?size=large").body)
}

func TestTheCoverArtArchiveIsAskedWhenDeezerHasNothing(t *testing.T) {
	deezer := apptest.StartUpstream(t)
	archive := apptest.StartUpstream(t, apptest.Route{Match: "/release-group/" + releaseGroup + "/front-1200", Body: jpegPixels, ContentType: "image/jpeg"})
	s, album, artist := startArt(t, deezer.URL, func(c *config.Config) { c.CAAURL = archive.URL })
	r := s.art(album + "?size=large")
	equal(t, "coverartarchive", r.header("X-Art-Source"))
	equal(t, jpegPixels, r.body)
	equal(t, 1, deezer.Count("/search/album"))
	// The archive has no artist images.
	s.expectPlaceholder(artist)
	equal(t, 1, len(archive.Requests()))
}

func TestWithEverySourceDownThereIsStillAnImage(t *testing.T) {
	s, album, artist := startArt(t, "", nil)
	s.expectPlaceholder(album)
	s.expectPlaceholder(artist)
}

// startHolding runs a deezer that has an image of everything, and answers searches once release is
// closed. arrived gets one value for each search.
func startHolding(t *testing.T, release <-chan struct{}) (url string, arrived <-chan struct{}) {
	asked := make(chan struct{}, 100)
	source := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/image" {
			w.Header().Set("Content-Type", "image/png")
			_, _ = io.WriteString(w, pngPixels)
			return
		}
		asked <- struct{}{}
		select {
		case <-release:
		case <-r.Context().Done():
		}
		image := "http://" + r.Host + "/image"
		_, _ = fmt.Fprintf(w, `{"data":[{"name":"Björk","picture":%q,"title":"Me & You","artist":{"name":"Björk"},"cover":%q}]}`, image, image)
	}))
	t.Cleanup(source.Close)
	return source.URL, asked
}

func TestASlowSourceIsAbandoned(t *testing.T) {
	release := make(chan struct{})
	deezer, arrived := startHolding(t, release)
	t.Cleanup(func() { close(release) })
	s, _, artist := startArt(t, deezer, nil)
	started := time.Now()
	s.expectPlaceholder(artist)
	<-arrived
	if waited := time.Since(started); waited > 9*time.Second {
		t.Errorf("it took %v", waited)
	}
}

func TestOnlyRealImagesArePassedOn(t *testing.T) {
	deezer := apptest.StartUpstream(t,
		apptest.Route{Match: "/search/artist", Body: `{"data":[{"name":"Björk","picture":"{url}/picture"}]}`},
		apptest.Route{Match: "/picture", Body: "<html><script>alert(1)</script>", ContentType: "image/jpeg", Times: 1},
		apptest.Route{Match: "/picture", Body: "<svg/>", ContentType: "image/svg+xml", Times: 1},
		apptest.Route{Match: "/picture", Body: pngPixels, ContentType: "text/html", Times: 1},
	)
	s, _, artist := startArt(t, deezer.URL, nil)
	for range 3 {
		s.expectPlaceholder(artist)
	}
	equal(t, 3, deezer.Count("/picture"))
}

func TestAFullHouseAnswersAtOnceUnknownThingsAre404(t *testing.T) {
	release := make(chan struct{})
	deezer, arrived := startHolding(t, release)
	s, album, artist := startArt(t, deezer, func(c *config.Config) { c.TrustProxy = true })

	const places = 16
	sources := make(chan string, places)
	for i := range places {
		// One address may not have all places.
		request, err := http.NewRequestWithContext(t.Context(), http.MethodGet, s.base+artist, nil)
		if err != nil {
			t.Fatal(err)
		}
		request.Header.Set("X-Forwarded-For", fmt.Sprintf("192.0.2.%d", i%4))
		go func() {
			answer, err := client.Do(request)
			if err != nil {
				sources <- err.Error()
				return
			}
			_ = answer.Body.Close()
			sources <- answer.Header.Get("X-Art-Source")
		}()
	}
	for range places {
		<-arrived
	}
	for _, path := range []string{artist, album} {
		full := s.art(path)
		equal(t, "placeholder", full.header("X-Art-Source"))
		// A browser that kept it would go on showing it instead of the real image.
		equal(t, "no-store", full.header("Cache-Control"))
	}
	equal(t, 0, len(arrived))
	close(release)
	for range places {
		equal(t, "deezer", <-sources)
	}
	// Each gives its place back.
	for range places {
		for _, path := range []string{artist, album} {
			equal(t, "deezer", s.art(path).header("X-Art-Source"))
		}
	}

	for _, path := range []string{"/v1/art/albums/999999", "/v1/art/artists/x"} {
		s.want(404, s.request(http.MethodGet, path, ""))
	}
	s.want(400, s.request(http.MethodGet, artist+"?size=huge", ""))
}

func TestAConnectionTheSourceHasClosedSinceDoesNotLoseTheImage(t *testing.T) {
	listener, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	// Answers one request on each connection and then closes it, though it said it would keep it. The
	// first one it closes without an answer, which net/http does not send again by itself.
	go func() {
		for i := 0; ; i++ {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			if _, err := http.ReadRequest(bufio.NewReader(conn)); err == nil && i > 0 {
				_, _ = fmt.Fprintf(conn, "HTTP/1.1 200 OK\r\nContent-Type: image/png\r\nContent-Length: %d\r\n\r\n%s", len(pngPixels), pngPixels)
			}
			_ = conn.Close()
		}
	}()
	// Each size is another image, so each is asked for.
	s, album, _ := startArt(t, "", func(c *config.Config) { c.CAAURL = "http://" + listener.Addr().String() })
	for _, size := range []string{"small", "medium", "large"} {
		equal(t, "coverartarchive", s.art(album+"?size="+size).header("X-Art-Source"))
	}
}
