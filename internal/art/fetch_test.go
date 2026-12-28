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
)

const (
	png  = "\x89PNG\r\n\x1a\n-pixels"
	jpeg = "\xff\xd8\xff-pixels"
)

func newApp(liebe, archive string) *app.App {
	c := config.Default()
	c.LiebeURL, c.CAAURL = liebe, archive
	return app.New(c, nil)
}

func TestSourcesAreAskedInOrderAndOnlyRealImagesCount(t *testing.T) {
	archive := apptest.StartUpstream(t, apptest.Route{Match: "/release-group/mbid/front-1200", Body: jpeg, ContentType: "image/jpeg"})
	for name, test := range map[string]struct {
		route  apptest.Route
		source string
	}{
		"liebe has it":             {apptest.Route{Match: "/art/album?artist=A%26B&album=T%20%C3%A9&size=large", Body: png, ContentType: "Image/PNG; x=1"}, "liebe"},
		"liebe has nothing":        {apptest.Route{Match: "nothing"}, "coverartarchive"},
		"liebe is broken":          {apptest.Route{Match: "/art/", Status: 500}, "coverartarchive"},
		"the label says otherwise": {apptest.Route{Match: "/art/", Body: png, ContentType: "text/html"}, "coverartarchive"},
		"the bytes say otherwise":  {apptest.Route{Match: "/art/", Body: "<html>", ContentType: "image/png"}, "coverartarchive"},
	} {
		liebe := apptest.StartUpstream(t, test.route)
		mbid := "mbid"
		image := Album(t.Context(), newApp(liebe.URL, archive.URL), "A&B", "T é", &mbid, Large)
		if image == nil || image.Source != test.source {
			t.Errorf("%s: got %v from %v", name, image, liebe.Requests())
		}
	}
	if image := Album(t.Context(), newApp("http://127.0.0.1:1", archive.URL), "A", "T", nil, Large); image != nil {
		t.Errorf("got %v without an id", image)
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
	a := newApp("http://"+listener.Addr().String(), "http://127.0.0.1:1")
	for range 20 {
		if Artist(t.Context(), a, "A", Medium) == nil {
			t.Fatal("an image was lost")
		}
	}
}
