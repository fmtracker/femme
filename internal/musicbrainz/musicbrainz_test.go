package musicbrainz

import (
	"errors"
	"net"
	"testing"
	"time"

	"github.com/fmtracker/femme/internal/apptest"
	"github.com/fmtracker/femme/internal/upstream"
)

func newClient(t *testing.T, public string, interval time.Duration) *Client {
	c := &Client{HTTP: upstream.NewClient(), PublicURL: public, MinInterval: interval, Timeout: 10 * time.Second}
	t.Cleanup(c.HTTP.CloseIdleConnections)
	return c
}

func (c *Client) expect(t *testing.T, path, want string, wantErr error) {
	t.Helper()
	body, err := c.Get(t.Context(), path)
	if string(body) != want || !errors.Is(err, wantErr) {
		t.Fatalf("%s: got %q, %v; want %q, %v", path, body, err, want, wantErr)
	}
}

func expectCount(t *testing.T, server *apptest.Upstream, match string, want int) {
	t.Helper()
	if got := server.Count(match); got != want {
		t.Fatalf("%d requests for %q, want %d", got, match, want)
	}
}

func expectSpaced(t *testing.T, server *apptest.Upstream) {
	t.Helper()
	calls := server.Requests()
	// Starts are 150 ms apart; allow the server a little jitter in noticing them.
	if len(calls) != 3 || calls[2].At.Sub(calls[0].At) < 290*time.Millisecond {
		t.Fatalf("calls are not three at the pace: %v", calls)
	}
}

func TestPublicCallsAreSpacedOutAndTheMirrorIsPreferred(t *testing.T) {
	public := apptest.StartUpstream(t, apptest.Route{Match: "/", Body: "public"})
	mirror := apptest.StartUpstream(t,
		apptest.Route{Match: "/broken", Status: 500},
		apptest.Route{Match: "/missing", Status: 404},
		apptest.Route{Match: "/", Body: "mirror"},
	)
	client := newClient(t, public.URL, 150*time.Millisecond)
	for range 3 {
		client.expect(t, "/x", "public", nil)
	}
	expectSpaced(t, public)

	client.MirrorURL = mirror.URL
	client.expect(t, "/x", "mirror", nil)
	expectCount(t, public, "/", 3)
	client.expect(t, "/broken", "public", nil)
	client.expect(t, "/missing", "", upstream.ErrNotFound)
	client.MirrorURL = "http://127.0.0.1:1"
	client.expect(t, "/x", "public", nil)
	expectCount(t, public, "/", 5)
}

func TestBusyPublicServiceIsAskedAgainAtTheSamePaceAFewTimes(t *testing.T) {
	public := apptest.StartUpstream(t,
		apptest.Route{Match: "/short", Status: 503, Times: 2},
		apptest.Route{Match: "/limited", Status: 429, Times: 1},
		apptest.Route{Match: "/long", Status: 503},
		apptest.Route{Match: "/broken", Status: 500},
		apptest.Route{Match: "/", Body: "public"},
	)
	client := newClient(t, public.URL, 150*time.Millisecond)
	client.expect(t, "/short", "public", nil)
	expectSpaced(t, public)
	client.MinInterval = 0
	client.expect(t, "/limited", "public", nil)
	client.expect(t, "/long", "", upstream.ErrBusy)
	expectCount(t, public, "/long", 5)
	client.expect(t, "/broken", "", upstream.ErrUnavailable)
	expectCount(t, public, "/broken", 1)
}

func TestServerThatNeverAnswersIsGivenUpOn(t *testing.T) {
	// Listening without accepting: the connection succeeds and nothing ever comes back.
	silent, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = silent.Close() }()
	client := newClient(t, "http://"+silent.Addr().String(), 0)
	client.Timeout = 200 * time.Millisecond
	started := time.Now()
	client.expect(t, "/x", "", upstream.ErrUnavailable)
	if time.Since(started) > 5*time.Second {
		t.Error("it took too long")
	}
}
