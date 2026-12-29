package art

import (
	"bufio"
	"fmt"
	"net"
	"net/http"
	"testing"

	"github.com/fmtracker/femme/internal/app"
	"github.com/fmtracker/femme/internal/apptest"
	"github.com/fmtracker/femme/internal/config"
	"github.com/fmtracker/femme/internal/db"
)

const (
	png  = "\x89PNG\r\n\x1a\n-pixels"
	jpeg = "\xff\xd8\xff-pixels"
)

func newFinder(deezer, archive string) *Finder {
	c := config.Default()
	c.DeezerURL, c.ITunesURL, c.CAAURL = deezer, "http://127.0.0.1:1", archive
	return NewFinder(app.New(c, nil))
}

func TestSourcesAreAskedInOrderAndOnlyRealImagesCount(t *testing.T) {
	archive := apptest.StartUpstream(t, apptest.Route{Match: "/release-group/mbid/front-1200", Body: jpeg, ContentType: "image/jpeg"})
	search := apptest.Route{Match: "/search/album?limit=5&q=A%26B+T+%C3%A9", Body: `{"data":[{"title":"T é","artist":{"name":"A&B"},"cover_xl":"{url}/xl"}]}`}
	for name, test := range map[string]struct {
		image  apptest.Route
		source string
	}{
		"deezer has it":            {apptest.Route{Match: "/xl", Body: png, ContentType: "Image/PNG; x=1"}, "deezer"},
		"deezer has nothing":       {apptest.Route{Match: "nothing"}, "coverartarchive"},
		"deezer is broken":         {apptest.Route{Match: "/xl", Status: 500}, "coverartarchive"},
		"the label says otherwise": {apptest.Route{Match: "/xl", Body: png, ContentType: "text/html"}, "coverartarchive"},
		"the bytes say otherwise":  {apptest.Route{Match: "/xl", Body: "<html>", ContentType: "image/png"}, "coverartarchive"},
	} {
		deezer := apptest.StartUpstream(t, search, test.image)
		image := newFinder(deezer.URL, archive.URL).Album(t.Context(), db.ArtAlbumRow{Artist: "A&B", Title: "T é", Mbid: new("mbid")}, Large)
		if image == nil || image.Source != test.source {
			t.Errorf("%s: got %v from %v", name, image, deezer.Requests())
		}
	}
	if image := newFinder("http://127.0.0.1:1", archive.URL).Album(t.Context(), db.ArtAlbumRow{Artist: "A", Title: "T"}, Large); image != nil {
		t.Errorf("got %v without an id", image)
	}
}

func TestCoverThatCameWithAPlayNeedsNoSearch(t *testing.T) {
	fake := apptest.StartUpstream(t,
		apptest.Route{Match: "/300", Body: jpeg, ContentType: "image/jpeg"},
		apptest.Route{Match: "/search/album", Body: `{"data":[{"title":"T","artist":{"name":"A"},"cover_xl":"{url}/xl"}]}`},
		apptest.Route{Match: "/xl", Body: png, ContentType: "image/png"},
	)
	f := newFinder(fake.URL, "http://127.0.0.1:1")
	album := db.ArtAlbumRow{Artist: "A", Title: "T", SpotifyImages: []string{fake.URL + "/gone", fake.URL + "/300", fake.URL + "/64"}}
	if image := f.Album(t.Context(), album, Medium); image == nil || image.Source != "spotify" || fake.Count("/search/") != 0 {
		t.Errorf("got %v from %v", image, fake.Requests())
	}
	// The largest is gone, so the others are asked.
	if image := f.Album(t.Context(), album, Large); image == nil || image.Source != "deezer" {
		t.Errorf("got %v from %v", image, fake.Requests())
	}
}

func TestConnectionTheSourceHasClosedSinceDoesNotLoseTheImage(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = listener.Close() }()
	// Answers one request on each connection, promises to keep it, and hangs up.
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			if _, err := http.ReadRequest(bufio.NewReader(conn)); err == nil {
				_, _ = fmt.Fprintf(conn, "HTTP/1.1 200 OK\r\nContent-Type: image/png\r\nContent-Length: %d\r\nConnection: keep-alive\r\n\r\n%s", len(png), png)
			}
			_ = conn.Close()
		}
	}()
	f := newFinder("http://127.0.0.1:1", "http://"+listener.Addr().String())
	for i := range 20 {
		if f.Album(t.Context(), db.ArtAlbumRow{Artist: "A", Title: fmt.Sprint(i), Mbid: new("mbid")}, Medium) == nil {
			t.Fatal("an image was lost")
		}
	}
}

func TestForgottenImagesAreAskedForAgain(t *testing.T) {
	fake := apptest.StartUpstream(t,
		apptest.Route{Match: "/search/album", Body: `{"data":[{"title":"T","artist":{"name":"A"},"cover_xl":"{url}/xl"}]}`},
		apptest.Route{Match: "/xl", Body: png, ContentType: "image/png"},
	)
	f := newFinder(fake.URL, "http://127.0.0.1:1")
	for range 2 {
		f.Album(t.Context(), db.ArtAlbumRow{Artist: "A", Title: "T"}, Large)
	}
	f.Forget()
	f.Album(t.Context(), db.ArtAlbumRow{Artist: "A", Title: "T"}, Large)
	if n := fake.Count("/search/"); n != 2 {
		t.Errorf("searched %d times, want once before and once after", n)
	}
}
