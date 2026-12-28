package live

import (
	"bufio"
	"io"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/fmtracker/femme/internal/app"
	"github.com/fmtracker/femme/internal/apptest"
	"github.com/fmtracker/femme/internal/auth"
	"github.com/fmtracker/femme/internal/catalog"
)

// watcher is the client's end of a stream.
type watcher struct {
	t    *testing.T
	conn net.Conn
	in   *bufio.Reader
}

// connect returns both ends of a connection.
func connect(t *testing.T) (*watcher, *net.TCPConn) {
	t.Helper()
	server, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = server.Close() }()
	client, err := net.Dial("tcp", server.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.Close() })
	conn, err := server.Accept()
	if err != nil {
		t.Fatal(err)
	}
	return &watcher{t, client, bufio.NewReader(client)}, conn.(*net.TCPConn)
}

func watch(t *testing.T, l *Live, a *app.App, viewer Viewer) *watcher {
	t.Helper()
	w, conn := connect(t)
	if joined, err := l.Join(a, viewer, nil, func() (*net.TCPConn, error) { return conn, nil }); err != nil || !joined {
		t.Fatalf("joined = %t, %v", joined, err)
	}
	return w
}

// next is the next text up to an empty line, or "end" once the server closed the stream.
func (w *watcher) next() string {
	w.t.Helper()
	_ = w.conn.SetReadDeadline(time.Now().Add(10 * time.Second))
	text := ""
	for !strings.HasSuffix(text, "\n\n") {
		line, err := w.in.ReadString('\n')
		if err == io.EOF {
			return "end"
		}
		if err != nil {
			w.t.Fatal(err)
		}
		text += line
	}
	return strings.TrimSuffix(text, "\n\n")
}

func (w *watcher) expect(want string) {
	w.t.Helper()
	if got := w.next(); got != want && !(strings.HasPrefix(want, "{") && strings.Contains(got, want[1:])) {
		w.t.Fatalf("got %q, want %q", got, want)
	}
}

const nothing = "event: now_playing\ndata: null"

func playing(title string) string { return `{"title":"` + title + `"` }

func play(t *testing.T, a *apptest.App, user int64, title string) {
	t.Helper()
	found, err := catalog.Resolve(t.Context(), a.Queries(), catalog.Submission{Artist: "A B", Title: title})
	if err != nil {
		t.Fatal(err)
	}
	a.Exec(`insert into now_playing (user_id, track_id, started_at, expires_at) values ($1, $2, to_timestamp(5), now() + interval '1 hour')
		on conflict (user_id) do update set track_id = excluded.track_id`, user, found.TrackID)
}

// awaitEmpty waits until no stream, place or goroutine is left.
func awaitEmpty(t *testing.T, l *Live) {
	t.Helper()
	for range 50 {
		l.mu.Lock()
		empty := len(l.listeners) == 0 && len(l.places) == 0 && l.taken == 0 && !l.polling
		l.mu.Unlock()
		if empty {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("left behind: %d streams, places %v, %d taken, polling %t", len(l.listeners), l.places, l.taken, l.polling)
}

func TestEventsShowWhatChanged(t *testing.T) {
	a := apptest.Start(t, nil)
	ada, ben := a.User("ada"), a.User("ben")
	var l Live
	one, other := watch(t, &l, a.App, Viewer{UserID: ada, Address: "a"}), watch(t, &l, a.App, Viewer{UserID: ben, Address: "a"})
	one.expect(nothing)
	other.expect(nothing)
	play(t, a, ada, "One")
	track := a.Count("select id from tracks")
	artist := a.Count("select id from artists")
	if track != 1 || artist != 1 {
		t.Fatalf("track %d, artist %d", track, artist)
	}
	one.expect("event: now_playing\ndata: " +
		`{"artist":{"id":1,"name":"A B"},"track":{"id":1,"title":"One"},"album":null,"client":null,"started_at":5,"cover":null}`)
	// Nothing announces that a track ran out.
	a.Exec("update now_playing set expires_at = now()")
	one.expect(nothing)
	// The other stream had none of it.
	play(t, a, ben, "Two")
	other.expect(playing("Two"))

	a.Exec("delete from users where username = 'ada'")
	one.expect("end")
	_ = other.conn.Close()
	awaitEmpty(t, &l)
}

func TestAStreamEndsForEveryoneWhoMayNoLongerSeeTheUser(t *testing.T) {
	a := apptest.Start(t, nil)
	user, stranger := a.User("cleo"), a.User("dan")
	tokenOf := func(id int64) *int64 {
		token, err := auth.CreateToken(t.Context(), a.Queries(), id, auth.TokenSession, nil)
		if err != nil {
			t.Fatal(err)
		}
		return &token.ID
	}
	_ = tokenOf(stranger)
	own := tokenOf(user)
	var l Live
	public, private := watch(t, &l, a.App, Viewer{UserID: user, Address: "a"}), watch(t, &l, a.App, Viewer{UserID: user, OwnerToken: own, Address: "b"})
	public.expect(nothing)
	private.expect(nothing)

	a.Exec("update users set widget_hidden = true where id = $1", user)
	play(t, a, user, "Secret")
	private.expect(playing("Secret"))
	a.Exec("update users set widget_hidden = false where id = $1", user)
	public.expect(playing("Secret"))
	a.Exec("update users set is_private = true where id = $1", user)
	public.expect("end")
	play(t, a, user, "Later")
	private.expect(playing("Later"))
	a.Exec("delete from tokens where id = $1", *own)
	private.expect("end")
	awaitEmpty(t, &l)
}

func TestAStreamStaysOpenWhileTheDatabaseFails(t *testing.T) {
	a := apptest.Start(t, nil)
	user := a.User("fay")
	l := Live{Beat: time.Second}
	w := watch(t, &l, a.App, Viewer{UserID: user, Address: "a"})
	w.expect(nothing)

	a.Exec("alter table now_playing rename to gone")
	for range 3 {
		w.expect(":")
	}
	a.Exec("alter table gone rename to now_playing")
	play(t, a, user, "Two")
	for {
		if text := w.next(); text != ":" {
			if !strings.Contains(text, `"Two"`) {
				t.Fatalf("got %q", text)
			}
			break
		}
	}
	// Half closed is closed.
	if err := w.conn.(*net.TCPConn).CloseWrite(); err != nil {
		t.Fatal(err)
	}
	for w.next() != "end" {
	}
	awaitEmpty(t, &l)
}

func TestOneAddressHoldsALimitedNumberOfStreams(t *testing.T) {
	a := apptest.Start(t, nil)
	user := a.User("eve")
	most := int(a.Values().StreamsPerAddress)
	var l Live
	var wg sync.WaitGroup
	open := make([]*watcher, most+5)
	joined := make([]bool, len(open))
	for i := range open {
		w, conn := connect(t)
		open[i] = w
		wg.Go(func() {
			var err error
			joined[i], err = l.Join(a.App, Viewer{UserID: user, Address: "a"}, nil, func() (*net.TCPConn, error) { return conn, nil })
			if err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	held := 0
	for _, ok := range joined {
		if ok {
			held++
		}
	}
	if held != most {
		t.Fatalf("%d streams, want %d", held, most)
	}
	watch(t, &l, a.App, Viewer{UserID: user, Address: "b"}).expect(nothing)

	// A place is given back when the request cannot be answered, and when the client leaves.
	failed := func() (*net.TCPConn, error) { return nil, io.ErrClosedPipe }
	if ok, err := l.Join(a.App, Viewer{UserID: user, Address: "c"}, nil, failed); ok || err != io.ErrClosedPipe {
		t.Fatalf("joined = %t, %v", ok, err)
	}
	for i, w := range open {
		if joined[i] {
			_ = w.conn.Close()
			break
		}
	}
	again := false
	for range 50 {
		_, conn := connect(t)
		if again, _ = l.Join(a.App, Viewer{UserID: user, Address: "a"}, nil, func() (*net.TCPConn, error) { return conn, nil }); again {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if !again {
		t.Fatal("the place was not freed")
	}
}

func TestAClientThatDoesNotReadIsLetGo(t *testing.T) {
	_, conn := connect(t)
	raw, err := conn.SyscallConn()
	if err != nil {
		t.Fatal(err)
	}
	one := listener{Viewer: Viewer{UserID: 1}, conn: conn, raw: raw}
	event := strings.Repeat("x", 64*1024)
	known := func(text string) answer { return answer{seen: map[int64]seen{1: {public: text}}} }
	for i := range 1000 {
		if !one.serve(known(event[i:]), nil, false) {
			return
		}
	}
	t.Fatal("still open")
}
