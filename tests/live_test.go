package tests

import (
	"bufio"
	"encoding/json/v2"
	"io"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"
)

// watcher reads a stream as it comes, which the HTTP client of the other tests cannot.
type watcher struct {
	t      *testing.T
	conn   net.Conn
	in     *bufio.Reader
	status int
}

func (s *server) watch(name, token string) *watcher {
	s.t.Helper()
	conn, err := net.Dial("tcp", strings.TrimPrefix(s.base, "http://"))
	if err != nil {
		s.t.Fatal(err)
	}
	s.t.Cleanup(func() { _ = conn.Close() })
	head := "GET /v1/users/" + name + "/now-playing HTTP/1.1\r\nHost: x\r\n"
	if token != "" {
		head += "Authorization: Bearer " + token + "\r\n"
	}
	if _, err := io.WriteString(conn, head+"\r\n"); err != nil {
		s.t.Fatal(err)
	}
	_ = conn.SetReadDeadline(time.Now().Add(10 * time.Second))
	answer, err := http.ReadResponse(bufio.NewReader(conn), nil)
	if err != nil {
		s.t.Fatal(err)
	}
	if answer.StatusCode == http.StatusOK {
		contains(s.t, strings.ToLower(answer.Header.Get("Content-Type")), "text/event-stream")
	}
	return &watcher{s.t, conn, bufio.NewReader(answer.Body), answer.StatusCode}
}

// open is a stream that was accepted and shows this title first.
func (s *server) open(name, token, first string) *watcher {
	s.t.Helper()
	w := s.watch(name, token)
	equal(s.t, 200, w.status)
	w.playing(first)
	return w
}

// next is the next text up to an empty line, and false once the server closed the stream.
func (w *watcher) next() (string, bool) {
	w.t.Helper()
	_ = w.conn.SetReadDeadline(time.Now().Add(10 * time.Second))
	text := ""
	for !strings.HasSuffix(text, "\n\n") {
		line, err := w.in.ReadString('\n')
		if err == io.EOF {
			return "", false
		}
		if err != nil {
			w.t.Fatal(err)
		}
		text += line
	}
	return strings.TrimSuffix(text, "\n\n"), true
}

func (w *watcher) ended() {
	w.t.Helper()
	if text, ok := w.next(); ok {
		w.t.Fatalf("the stream goes on with %q", text)
	}
}

// playing expects the title of the next event, or "nothing".
func (w *watcher) playing(want string) {
	w.t.Helper()
	text, ok := w.next()
	data, isEvent := strings.CutPrefix(text, "event: now_playing\ndata: ")
	if !ok || !isEvent {
		w.t.Fatalf("got %q, want an event", text)
	}
	var now *struct {
		Track struct {
			Title string `json:"title"`
		} `json:"track"`
	}
	if err := json.Unmarshal([]byte(data), &now); err != nil {
		w.t.Fatal(err)
	}
	title := "nothing"
	if now != nil {
		title = now.Track.Title
	}
	equal(w.t, want, title)
}

func (s *server) nowPlaying(user user, title string) {
	s.t.Helper()
	s.want(204, s.json(http.MethodPut, "/v1/now-playing", user.token, object{"artist": "A B", "title": title}))
}

func TestAStreamTellsWhatOneUserPlaysAndEachChangeOnce(t *testing.T) {
	s := start(t, nil)
	ada, ben := s.user("ada"), s.user("ben")
	s.nowPlaying(ben, "Other")
	stream := s.open("ada", "", "nothing")
	other := s.open("BEN", "", "Other")

	s.nowPlaying(ada, "One")
	stream.playing("One")
	s.want(201, s.json(http.MethodPost, "/v1/me/corrections", ada.token, object{
		"kind": "tracks", "from": object{"artist": "A B", "title": "One"}, "to": object{"artist": "A B", "title": "Two"},
	}))
	stream.playing("Two")
	// No request announces that a track ran out.
	s.Exec("update now_playing set expires_at = now() where user_id = $1", ada.id)
	stream.playing("nothing")

	// The other stream had none of it.
	s.want(204, s.json(http.MethodDelete, "/v1/now-playing", ben.token, nil))
	other.playing("nothing")
}

func TestAStreamEndsForEveryoneWhoMayNoLongerSeeTheUser(t *testing.T) {
	s := start(t, nil)
	user, other := s.user("cleo"), s.user("dan")
	public, own := s.open("cleo", other.token, "nothing"), s.open("cleo", user.token, "nothing")
	s.want(200, s.json(http.MethodPatch, "/v1/me", user.token, object{"is_private": true}))
	public.ended()
	for _, token := range []string{"", other.token} {
		equal(t, 404, s.watch("cleo", token).status)
	}

	s.nowPlaying(user, "Secret")
	own.playing("Secret")
	s.want(204, s.json(http.MethodPost, "/v1/auth/logout", user.token, nil))
	own.ended()
}

func TestWhatSomeoneHidesIsSeenByNobodyElseOnAnyWayToReadIt(t *testing.T) {
	s := start(t, nil)
	user, other := s.user("gil"), s.user("hal")
	s.want(204, s.json(http.MethodPut, "/v1/me/following/gil", other.token, nil))
	public, own := s.open("gil", other.token, "nothing"), s.open("gil", user.token, "nothing")
	s.nowPlaying(user, "One")
	public.playing("One")
	own.playing("One")

	s.want(200, s.json(http.MethodPatch, "/v1/me", user.token, object{"widget": object{"visibility": "me"}}))
	public.playing("nothing")
	s.nowPlaying(user, "Secret")
	own.playing("Secret")
	for _, path := range []string{"/v1/users/gil", "/v1/me/following/activity", "/2.0/?method=user.getrecenttracks&user=gil&api_key=x&format=json"} {
		if body := s.want(200, s.json(http.MethodGet, path, other.token, nil)).body; strings.Contains(body, "Secret") {
			t.Errorf("%s tells %s", path, body)
		}
	}
	contains(t, s.want(200, s.json(http.MethodGet, "/v1/users/gil", user.token, nil)).body, "Secret")
	late := s.open("gil", "", "nothing")

	s.want(200, s.json(http.MethodPatch, "/v1/me", user.token, object{"widget": object{"visibility": "everyone"}}))
	public.playing("Secret")
	late.playing("Secret")
}

func TestOneAddressHoldsALimitedNumberOfStreamsAndAClosedOneFreesItsPlace(t *testing.T) {
	s := start(t, nil)
	s.user("eve")
	var last *watcher
	for range 20 {
		last = s.watch("eve", "")
		equal(t, 200, last.status)
	}
	equal(t, 429, s.watch("eve", "").status)
	_ = last.conn.Close()
	for range 50 {
		again := s.watch("eve", "")
		_ = again.conn.Close()
		if again.status == 200 {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatal("the place was not freed")
}
