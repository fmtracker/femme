// Package live tells what users are playing: once, or as a stream of server-sent events.
//
// One goroutine per process asks the database every second about everyone being watched and tells the
// listeners what changed. That also covers what no request announces: a track that ran out, a
// correction, a profile that became private, and changes made through another process.
package live

import (
	"cmp"
	"context"
	"encoding/json/v2"
	"net"
	"sync"
	"syscall"
	"time"

	"github.com/fmtracker/femme/internal/app"
	"github.com/fmtracker/femme/internal/db"
	"github.com/fmtracker/femme/internal/logx"
)

// NowPlaying is a track a user plays, or played last.
type NowPlaying struct {
	Artist    Artist  `json:"artist"`
	Track     Titled  `json:"track"`
	Album     *Titled `json:"album"`
	Client    *string `json:"client"`
	StartedAt int64   `json:"started_at"`
	Cover     *string `json:"cover"`
}

// Artist is the artist of a track being played.
type Artist struct {
	ID   int64  `json:"id"`
	Name string `json:"name"`
}

// Titled is a track or an album.
type Titled struct {
	ID    int64  `json:"id"`
	Title string `json:"title"`
}

// User is someone and what they play.
type User struct {
	UserID    int64
	IsPrivate bool
	// IsHidden is whether only the user sees it.
	IsHidden   bool
	NowPlaying *NowPlaying
}

// SeenBy returns what the user themselves or anyone else may see.
func (u User) SeenBy(owner bool) *NowPlaying {
	if u.IsHidden && !owner {
		return nil
	}
	return u.NowPlaying
}

// Current returns what each of these users plays, leaving out users that are gone.
func Current(ctx context.Context, q *db.Queries, userIDs []int64) ([]User, error) {
	return users(q.LiveCurrent(ctx, userIDs))
}

// Last returns the newest play in the history of each, in place of what plays now.
func Last(ctx context.Context, q *db.Queries, userIDs []int64) ([]User, error) {
	return users(q.LiveLast(ctx, userIDs))
}

func users[R db.LiveCurrentRow | db.LiveLastRow](rows []R, err error) ([]User, error) {
	found := make([]User, len(rows))
	for i := range rows {
		row := db.LiveCurrentRow(rows[i])
		found[i] = User{UserID: row.UserID, IsPrivate: row.IsPrivate, IsHidden: row.WidgetHidden}
		if row.TrackID == nil {
			continue
		}
		now := &NowPlaying{
			Artist:    Artist{*row.ArtistID, *row.Artist},
			Track:     Titled{*row.TrackID, *row.Title},
			Client:    row.Client,
			StartedAt: *row.StartedAt,
			Cover:     row.Cover,
		}
		if row.AlbumID != nil {
			now.Album = &Titled{*row.AlbumID, *row.Album}
		}
		found[i].NowPlaying = now
	}
	return found, err
}

const (
	maxListeners = 4000
	// reservedFiles are open files kept for everything else: requests, the database and art.
	reservedFiles = 700
	// silence is a comment, which a client skips.
	silence = ":\n\n"
)

type listener struct {
	Viewer
	conn *net.TCPConn
	raw  syscall.RawConn
	// sent is the last event.
	sent string
}

// send is false when the client is gone or does not keep up. An event is far smaller than the send
// buffer, so one that does not fit at once means that many went unread.
func (l *listener) send(text string) bool {
	sent := 0
	var failed error
	err := l.raw.Write(func(fd uintptr) bool {
		sent, failed = syscall.SendmsgN(int(fd), []byte(text), nil, nil, syscall.MSG_DONTWAIT|syscall.MSG_NOSIGNAL)
		return true
	})
	return err == nil && failed == nil && sent == len(text)
}

func (l *listener) hungUp() bool {
	var one [1]byte
	read := 0
	var failed error
	err := l.raw.Read(func(fd uintptr) bool {
		read, _, failed = syscall.Recvfrom(int(fd), one[:], syscall.MSG_DONTWAIT|syscall.MSG_PEEK)
		return true
	})
	return err == nil && failed == nil && read == 0
}

// serve sends what changed. False when the stream has to end.
func (l *listener) serve(known answer, unknown error, beat bool) bool {
	// Without the database nothing is known to have changed, but the stream must not fall silent.
	if unknown != nil {
		return !beat || l.send(silence)
	}
	user, exists := known.seen[l.UserID]
	owner := l.OwnerToken != nil && known.valid[*l.OwnerToken]
	if !exists || user.isPrivate && !owner {
		return false
	}
	text := user.public
	if owner {
		text = user.own
	}
	if text == l.sent {
		return !beat || l.send(silence)
	}
	l.sent = text
	return l.send(text)
}

// Live holds the open streams. Its zero value is ready to use.
type Live struct {
	// Beat is how often a silent stream gets a comment, since proxies close one that stays silent. Zero
	// means 15 seconds.
	Beat time.Duration

	mu sync.Mutex
	// Joining only appends. Only the polling goroutine removes.
	listeners []listener
	// places counts the streams of each address, with those that are being opened, and taken all of them.
	places map[string]int
	taken  int
	// polling is whether the goroutine runs, which ends with the last stream.
	polling bool
}

// Viewer is who opens a stream, and on whom.
type Viewer struct {
	UserID int64
	// OwnerToken is the token that may see this user even when private.
	OwnerToken *int64
	Address    string
}

// Join opens a stream that starts with now. False when there are too many. open answers the request
// and gives the connection away, which Join closes when it cannot keep it.
func (l *Live) Join(a *app.App, viewer Viewer, now *NowPlaying, open func() (*net.TCPConn, error)) (bool, error) {
	first, err := event(now)
	if err != nil {
		return false, err
	}
	if reserved, err := l.reserve(a, viewer.Address); err != nil || !reserved {
		return false, err
	}
	// A client that does not read can hold this up, so the lock is free meanwhile.
	conn, err := open()

	l.mu.Lock()
	defer l.mu.Unlock()
	if err != nil {
		l.leave(viewer.Address)
		return false, err
	}
	raw, err := conn.SyscallConn()
	one := listener{Viewer: viewer, conn: conn, raw: raw, sent: first}
	if err != nil || !one.send(first) {
		l.leave(viewer.Address)
		_ = conn.Close()
		return true, nil
	}
	l.listeners = append(l.listeners, one)
	return true, nil
}

// reserve takes a place for one more stream, if there is one.
func (l *Live) reserve(a *app.App, address string) (bool, error) {
	var files syscall.Rlimit
	if err := syscall.Getrlimit(syscall.RLIMIT_NOFILE, &files); err != nil {
		return false, err
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if uint64(l.taken) >= min(maxListeners, max(files.Cur, reservedFiles)-reservedFiles) {
		return false, nil
	}
	if l.places[address] >= int(a.Values().StreamsPerAddress) {
		return false, nil
	}
	if l.places == nil {
		l.places = map[string]int{}
	}
	l.places[address]++
	l.taken++
	if !l.polling {
		l.polling = true
		go l.poll(a)
	}
	return true, nil
}

// leave gives a place back. The caller holds the lock.
func (l *Live) leave(address string) {
	l.taken--
	if l.places[address]--; l.places[address] == 0 {
		delete(l.places, address)
	}
}

func (l *Live) poll(a *app.App) {
	failing := false
	lastBeat := time.Now()
	for {
		time.Sleep(time.Second)
		beat := time.Since(lastBeat) >= cmp.Or(l.Beat, 15*time.Second)
		if beat {
			lastBeat = time.Now()
		}
		more, err := l.update(a, beat)
		if !more {
			return
		}
		if err != nil && !failing {
			logx.Warn("live", "updates stopped: %v", err)
		}
		failing = err != nil
	}
}

// update tells every listener what changed. False when there is none left to tell.
func (l *Live) update(a *app.App, beat bool) (bool, error) {
	l.mu.Lock()
	if l.taken == 0 {
		l.polling = false
		l.mu.Unlock()
		return false, nil
	}
	userIDs := make([]int64, len(l.listeners))
	var tokens []int64
	for i, one := range l.listeners {
		userIDs[i] = one.UserID
		if one.OwnerToken != nil {
			tokens = append(tokens, *one.OwnerToken)
		}
	}
	l.mu.Unlock()
	if len(userIDs) == 0 {
		return true, nil
	}

	known, err := ask(context.Background(), a, userIDs, tokens)

	l.mu.Lock()
	defer l.mu.Unlock()
	// Later ones joined after the question was asked. Going down, a removal moves only listeners already served.
	for i := len(userIDs) - 1; i >= 0; i-- {
		one := &l.listeners[i]
		if !one.hungUp() && one.serve(known, err, beat) {
			continue
		}
		_ = one.conn.Close()
		l.leave(one.Address)
		last := len(l.listeners) - 1
		l.listeners[i] = l.listeners[last]
		l.listeners[last] = listener{}
		l.listeners = l.listeners[:last]
	}
	return true, err
}

// answer is what the database says about everyone being watched.
type answer struct {
	seen map[int64]seen
	// valid has the tokens that still work.
	valid map[int64]bool
}

// seen has the events for the user and for everyone else.
type seen struct {
	isPrivate   bool
	own, public string
}

func ask(ctx context.Context, a *app.App, userIDs, tokens []int64) (answer, error) {
	known := answer{map[int64]seen{}, map[int64]bool{}}
	q := a.Queries()
	playing, err := Current(ctx, q, userIDs)
	if err != nil {
		return known, err
	}
	for _, user := range playing {
		own, err := event(user.NowPlaying)
		if err != nil {
			return known, err
		}
		public := own
		if user.IsHidden {
			if public, err = event(nil); err != nil {
				return known, err
			}
		}
		known.seen[user.UserID] = seen{user.IsPrivate, own, public}
	}
	if len(tokens) == 0 {
		return known, nil
	}
	valid, err := q.LiveValidTokens(ctx, tokens)
	for _, token := range valid {
		known.valid[token] = true
	}
	return known, err
}

func event(now *NowPlaying) (string, error) {
	data, err := json.Marshal(now)
	return "event: now_playing\ndata: " + string(data) + "\n\n", err
}
