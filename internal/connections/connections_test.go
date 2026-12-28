package connections_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/fmtracker/femme/internal/apptest"
	"github.com/fmtracker/femme/internal/catalog"
	"github.com/fmtracker/femme/internal/config"
	"github.com/fmtracker/femme/internal/connections"
	"github.com/fmtracker/femme/internal/db"
	"github.com/fmtracker/femme/internal/scrobbles"
	"github.com/fmtracker/femme/internal/worker"
)

var (
	granted = apptest.Route{Match: "/api/token", Body: `{"access_token":"a1","token_type":"Bearer","expires_in":3600,"refresh_token":"r1"}`}
	account = apptest.Route{Match: "/v1/me", Body: `{"id":"ada-s","display_name":"Ada","external_urls":{"spotify":"https://open.spotify.com/user/ada-s"}}`}
	// plays are 200 seconds that ended at 1700000200, and an item without a track.
	plays = apptest.Route{Match: "recently-played", Body: `{"items":[{"played_at":"2023-11-14T22:16:40.123Z","track":{"name":"Roads","duration_ms":200000,"artists":[{"name":"Portishead"},{"name":"X"}],"album":{"name":"Dummy","artists":[{"name":"Portishead"}]}}},{"played_at":"2023-11-14T22:10:00Z","track":null}]}`}
)

func times(route apptest.Route, n int) apptest.Route {
	route.Times = n
	return route
}

const (
	ownApp   = "0123456789abcdef0123456789abcdef"
	otherApp = "ffffffffffffffffffffffffffffffff"
	due      = "update connections set next_check_at = now()"
)

type service struct {
	*apptest.App
	*testing.T
	fake *apptest.Upstream
}

func key(b byte) *[32]byte { return (*[32]byte)(bytes.Repeat([]byte{b}, 32)) }

func start(t *testing.T, routes ...apptest.Route) service {
	t.Helper()
	fake := apptest.StartUpstream(t, routes...)
	return service{T: t, fake: fake, App: apptest.Start(t, func(c *config.Config) {
		c.WebURL, c.ConnectionsKey = "https://fm.test", key(7)
		c.SpotifyAuthURL, c.SpotifyAPIURL, c.MBPublicURL = fake.URL, fake.URL, fake.URL
	})}
}

// leave returns the parameters the user is sent to the service with.
func (s service) leave(user int64, clientID string) url.Values {
	s.Helper()
	address, err := connections.Start(s.Context(), s.App.App, user, connections.Spotify, clientID)
	if err != nil {
		s.Fatal(err)
	}
	query, ok := strings.CutPrefix(address, s.fake.URL+"/authorize?response_type=code&client_id="+clientID+"&code_challenge_method=S256&code_challenge=")
	if !ok || !strings.Contains(query, "&scope=user-read-recently-played&redirect_uri=https%3A%2F%2Ffm.test%2Fsettings%2Fconnections%2Fspotify&state=") || !strings.HasSuffix(query, "&show_dialog=true") {
		s.Fatalf("sent to %s", address)
	}
	values, err := url.ParseQuery("code_challenge=" + query)
	if err != nil {
		s.Fatal(err)
	}
	return values
}

func (s service) finish(user int64, state string, want connections.Outcome) {
	s.Helper()
	got, err := connections.Finish(s.Context(), s.App.App, user, connections.Spotify, state, "c")
	if err != nil || got != want {
		s.Fatalf("got %s, %v; want %s", got, err, want)
	}
}

func (s service) connect(user int64) {
	s.Helper()
	s.finish(user, s.leave(user, ownApp).Get("state"), connections.Connected)
}

// read is the worker, which does not know the website.
func (s service) read(want bool) {
	s.Helper()
	web := s.Config.WebURL
	s.Config.WebURL = ""
	defer func() { s.Config.WebURL = web }()
	if got, err := connections.ReadNext(s.Context(), s.App.App); err != nil || got != want {
		s.Fatalf("got %t, %v; want %t", got, err, want)
	}
}

func (s service) listed(user int64) db.ConnectionsListRow {
	s.Helper()
	rows, err := s.Queries().ConnectionsList(s.Context(), user)
	if err != nil || len(rows) != 1 {
		s.Fatalf("got %v, %v; want one connection", rows, err)
	}
	return rows[0]
}

func (s service) change(user int64, shown, scrobbles *bool) {
	s.Helper()
	changed, err := s.Queries().ConnectionsChange(s.Context(), db.ConnectionsChangeParams{UserID: user, Service: "spotify", Shown: shown, Scrobbles: scrobbles, Now: time.Now().UnixMilli()})
	if err != nil || changed != 1 {
		s.Fatal(changed, err)
	}
}

func (s service) submit(user int64, item catalog.Submission, want scrobbles.Outcome) {
	s.Helper()
	got, err := scrobbles.Submit(s.Context(), s.App.App, user, scrobbles.SourceNative, []catalog.Submission{item})
	if err != nil || len(got) != 1 || got[0] != want {
		s.Fatalf("got %v, %v; want %s", got, err, want)
	}
}

func TestConnectedAccountScrobbles(t *testing.T) {
	s := start(t, granted, plays, account)
	ada := s.User("ada")
	s.connect(ada)
	made := s.listed(ada)
	if made.AccountName != "Ada" || *made.AccountUrl != "https://open.spotify.com/user/ada-s" || made.ClientID != ownApp || !made.Scrobbles || made.Shown || made.Expired || made.CheckedAt != nil {
		t.Fatalf("made %+v", made)
	}

	s.read(true)
	s.Expect(1_700_000_000, "select extract(epoch from listened_at)::bigint from scrobbles where source = 'connection' and client = 'Spotify'")
	s.Expect(1_700_000_200, "select last_ended from connections")
	s.read(false)
	s.Exec(due)
	s.read(true)
	s.Expect(1, "select count(*) from scrobbles")

	s.change(ada, new(true), nil)
	if made := s.listed(ada); !made.Shown || !made.Scrobbles || made.CheckedAt == nil {
		t.Errorf("shown is %+v", made)
	}
	// What is played while it is off stays out.
	through := s.Count("select read_through from connections")
	s.change(ada, nil, new(false))
	s.Exec(due)
	s.read(false)
	s.Expect(through, "select read_through from connections")
	s.change(ada, nil, new(true))
	if s.Count("select read_through from connections") <= through {
		t.Error("the time it was off would be read")
	}
}

func TestCoversComeWithThePlays(t *testing.T) {
	album := func(ended, title, images string) string {
		return `{"played_at":"2023-11-14T` + ended + `Z","track":{"name":"` + title + `","duration_ms":60000,"artists":[{"name":"X"}],"album":{"name":"` + title + `","artists":[{"name":"Portishead"}],"images":` + images + `}}}`
	}
	s := start(t, granted, apptest.Route{Match: "recently-played", Body: `{"items":[` + strings.Join([]string{
		album("22:16:40", "Dummy", `[{"url":"https://i.scdn.co/640","height":640,"width":640},{"url":"https://i.scdn.co/64","height":64,"width":64}]`),
		album("22:20:40", "Third", `[]`),
		album("22:24:40", "Null", `null`),
		`{"played_at":"2023-11-14T22:28:40Z","track":{"name":"Alone","duration_ms":60000,"artists":[{"name":"X"}],"album":null}}`,
	}, ",") + `]}`}, account)
	s.connect(s.User("ada"))
	s.read(true)
	s.Expect(4, "select count(*) from scrobbles")
	s.Expect(1, "select count(*) from albums where title = 'Dummy' and spotify_images = '{https://i.scdn.co/640,https://i.scdn.co/64}'")
	s.Expect(1, "select count(*) from albums where spotify_images is not null")
}

func TestPlayAnotherScrobblerSentIsNotStoredTwice(t *testing.T) {
	s := start(t, granted, plays, account)
	ada := s.User("ada")
	s.submit(ada, catalog.Submission{Artist: "Portishead", Title: "Roads", ListenedAt: 1_700_000_020}, scrobbles.OutcomeAccepted)
	s.connect(ada)
	s.read(true)
	s.Expect(1, "select count(*) from scrobbles")
}

func TestPlayAnotherScrobblerSendsLateIsNotStoredTwiceAndARepeatIs(t *testing.T) {
	s := start(t, granted, plays, account)
	ada, bob := s.User("ada"), s.User("bob")
	s.connect(ada)
	s.read(true)
	at := func(second int64) catalog.Submission {
		return catalog.Submission{Artist: "Portishead", Title: "Roads", ListenedAt: second}
	}
	// The track is 200 seconds long, and Spotify's play began at 1700000000.
	s.submit(ada, at(1_700_000_020), scrobbles.OutcomeDuplicate)
	s.submit(ada, at(1_699_999_900), scrobbles.OutcomeDuplicate)
	s.submit(ada, at(1_700_000_200), scrobbles.OutcomeAccepted)
	s.submit(bob, at(1_700_000_020), scrobbles.OutcomeAccepted)
	s.Expect(3, "select count(*) from scrobbles")
}

// played is an answer with these tracks: title, seconds and the time of day it ended. 22:13:20 is
// 1700000000.
func played(tracks ...string) apptest.Route {
	items := make([]string, len(tracks))
	for i, track := range tracks {
		var title, ended string
		var seconds int
		if _, err := fmt.Sscan(track, &title, &seconds, &ended); err != nil {
			panic(err)
		}
		items[i] = fmt.Sprintf(`{"played_at":"2023-11-14T%sZ","track":{"name":"%s","duration_ms":%d,"artists":[{"name":"A"}]}}`, ended, title, seconds*1000)
	}
	return apptest.Route{Match: "recently-played", Body: `{"items":[` + strings.Join(items, ",") + `]}`}
}

const startOf = "select extract(epoch from s.listened_at)::bigint - 1700000000 from scrobbles s join tracks x on x.id = s.track_id where x.title = $1"

func TestSkippedTrackBeginsWhenTheOneBeforeItEndedAlsoWhenThatWasReadEarlier(t *testing.T) {
	s := start(t, granted, times(played("Skipped 300 22:17:20", "Whole 200 22:16:40"), 1), played("Later 300 22:18:20"), account)
	ada := s.User("ada")
	s.connect(ada)
	s.read(true)
	s.Expect(0, startOf, "Whole")
	s.Expect(200, startOf, "Skipped")
	s.Exec(due)
	s.read(true)
	s.Expect(240, startOf, "Later")
	// Nobody listened for longer than there was time.
	s.Expect(100_000, "select sum(played_ms)::bigint from scrobbles")
}

func TestTrackThatWasStartedOverIsTwoPlays(t *testing.T) {
	s := start(t, granted, played("Again 200 22:17:20", "Again 200 22:14:00", "Before 200 22:13:20"), account)
	s.connect(s.User("ada"))
	s.read(true)
	s.Expect(2, "select count(*) from scrobbles s join tracks x on x.id = s.track_id where x.title = 'Again'")
	s.Exec(due)
	s.read(true)
	s.Expect(3, "select count(*) from scrobbles")
}

func TestLongTrackThatWasStoppedEarlyIsStoredOnceWhoeverTellsFirst(t *testing.T) {
	// 20 minutes long, and stopped 5 minutes after it began.
	s := start(t, granted, played("Long 1200 22:18:20"), account)
	ada, bob := s.User("ada"), s.User("bob")
	play := catalog.Submission{Artist: "A", Title: "Long", ListenedAt: 1_700_000_000, DurationMs: new(int32(1_200_000)), PlayedMs: new(int32(300_000))}
	s.submit(ada, play, scrobbles.OutcomeAccepted)
	s.connect(ada)
	s.read(true)
	s.Expect(1, "select count(*) from scrobbles")

	s.connect(bob)
	s.read(true)
	s.submit(bob, play, scrobbles.OutcomeDuplicate)
	s.Expect(2, "select count(*) from scrobbles")
}

func TestAnotherAccountIsNotShownBeforeTheUserSaysSoAndTheSameOneStays(t *testing.T) {
	s := start(t, granted, times(account, 2), apptest.Route{Match: "/v1/me", Body: `{"id":"other","external_urls":{"spotify":"javascript:alert()"}}`})
	ada := s.User("ada")
	s.connect(ada)
	s.change(ada, new(true), nil)
	s.connect(ada)
	if !s.listed(ada).Shown {
		t.Error("the same account is no longer shown")
	}
	s.connect(ada)
	if other := s.listed(ada); other.Shown || other.AccountName != "other" || other.AccountUrl != nil {
		t.Errorf("the other account is %+v", other)
	}
}

func TestWorkerReadsEveryoneWhoIsDueBeforeItAsksMusicBrainz(t *testing.T) {
	s := start(t, granted, plays, account)
	for _, name := range []string{"ada", "bob", "eve"} {
		s.connect(s.User(name))
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	done := make(chan error)
	go func() { done <- worker.Run(ctx, s.App.App, worker.Options{Idle: 20 * time.Millisecond}) }()
	for s.fake.Count("/ws/2/") == 0 && ctx.Err() == nil {
		time.Sleep(20 * time.Millisecond)
	}
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Errorf("the worker ended with %v", err)
	}
	first := 0
	for _, seen := range s.fake.Requests() {
		if strings.Contains(seen.Target, "/ws/2/") {
			break
		}
		if strings.Contains(seen.Target, "recently-played") {
			first++
		}
	}
	if first != 3 {
		t.Errorf("%d were read first", first)
	}
}

func TestOnlyTheUserWhoLeftForTheServiceCanFinishAndOnce(t *testing.T) {
	s := start(t, granted, account)
	ada, eve := s.User("ada"), s.User("eve")
	state := s.leave(ada, ownApp).Get("state")
	s.finish(eve, state, connections.Stale)
	s.finish(ada, "x", connections.Stale)
	if s.fake.Count("/api/token") != 0 {
		t.Error("the service was asked")
	}
	s.finish(ada, state, connections.Connected)
	s.finish(ada, state, connections.Stale)
	late := s.leave(ada, ownApp).Get("state")
	s.Exec("update connection_requests set expires_at = now()")
	s.finish(ada, late, connections.Stale)
}

func TestAccountTheServiceRefusesIsToldSoAndAnOutageIsAnotherThing(t *testing.T) {
	s := start(t, granted, apptest.Route{Match: "/v1/me", Status: 403, Times: 1}, apptest.Route{Match: "/v1/me", Status: 500, Times: 1}, apptest.Route{Match: "/v1/me", Body: `{"display_name":"no id"}`})
	ada := s.User("ada")
	for _, want := range []connections.Outcome{connections.NotAllowed, connections.Unavailable, connections.Unavailable} {
		s.finish(ada, s.leave(ada, ownApp).Get("state"), want)
	}
	s.Expect(0, "select count(*) from connections")
}

func TestOldAccessTokenIsRenewedAndALostGrantAsksTheUserToConnectAgain(t *testing.T) {
	s := start(t,
		times(granted, 1),
		apptest.Route{Match: "/api/token", Body: `{"access_token":"a2","expires_in":3600}`, Times: 1},
		apptest.Route{Match: "/api/token", Status: 400, Body: `{"error":"invalid_grant"}`, Times: 1},
		granted,
		apptest.Route{Match: "recently-played", Status: 401, Times: 1},
		plays, account)
	ada := s.User("ada")
	s.connect(ada)
	s.read(true)
	s.Expect(1, "select count(*) from scrobbles")
	if body := s.fake.Requests()[3].Body; body != "grant_type=refresh_token&refresh_token=r1&client_id="+ownApp {
		t.Errorf("renewed with %s", body)
	}

	s.Exec("update connections set next_check_at = now(), access_expires_at = now()")
	s.read(true)
	if !s.listed(ada).Expired {
		t.Error("it has not expired")
	}
	s.Expect(0, "select count(*) from connections where tokens is not null")
	s.Exec(due)
	s.read(false)

	through := s.Count("select read_through from connections")
	s.connect(ada)
	if s.listed(ada).Expired {
		t.Error("it is still expired")
	}
	s.Expect(through, "select read_through from connections")
}

func TestLimitStopsAllRequestsOfThatAppForAsLongAsTheServiceAsks(t *testing.T) {
	s := start(t, granted, apptest.Route{Match: "recently-played", Status: 429, RetryAfter: "43200", Times: 1}, plays, account)
	ada, bob, eve := s.User("ada"), s.User("bob"), s.User("eve")
	s.connect(ada)
	s.connect(bob)
	away := s.leave(eve, ownApp).Get("state")
	s.read(true)
	s.Expect(1, "select count(*) from service_pauses where ends_at > now() + interval '11 hours'")

	before := len(s.fake.Requests())
	s.finish(eve, away, connections.Unavailable)
	if paused, err := connections.Paused(t.Context(), s.App.App, connections.Spotify, ownApp); err != nil || !paused {
		t.Error("not paused", err)
	}
	s.Exec(due)
	s.read(false)
	if after := len(s.fake.Requests()); after != before {
		t.Errorf("%d requests during the pause", after-before)
	}
	if s.listed(ada).Expired {
		t.Error("a limit is no reason to connect again")
	}

	s.finish(eve, s.leave(eve, otherApp).Get("state"), connections.Connected)
	s.read(true)
	s.Expect(1, "select count(*) from scrobbles")

	s.Exec("update service_pauses set ends_at = now()")
	s.read(true)
	s.Expect(2, "select count(*) from scrobbles")
}

func TestLimitMetWhileConnectingCountsToo(t *testing.T) {
	s := start(t, granted, apptest.Route{Match: "/v1/me", Status: 429, RetryAfter: "43200"})
	ada := s.User("ada")
	s.finish(ada, s.leave(ada, ownApp).Get("state"), connections.Unavailable)
	s.Expect(1, "select count(*) from service_pauses where ends_at > now() + interval '11 hours'")
}

func TestCodeIsExchangedByTheAppThatWasStartedWithAndWithItsVerifier(t *testing.T) {
	s := start(t, granted, account)
	ada := s.User("ada")
	sent := s.leave(ada, otherApp)
	s.leave(ada, ownApp)
	s.finish(ada, sent.Get("state"), connections.Connected)
	body, err := url.ParseQuery(s.fake.Requests()[0].Body)
	if err != nil {
		t.Fatal(err)
	}
	digest := sha256.Sum256([]byte(body.Get("code_verifier")))
	if base64.RawURLEncoding.EncodeToString(digest[:]) != sent.Get("code_challenge") {
		t.Error("the verifier is that of another challenge")
	}
	if body.Get("client_id") != otherApp || body.Get("code") != "c" || body.Get("grant_type") != "authorization_code" || body.Get("redirect_uri") != "https://fm.test/settings/connections/spotify" {
		t.Errorf("exchanged with %v", body)
	}
	for _, bad := range []string{"", "short", "../../../../../../../../../../..", ownApp + "0"} {
		if connections.ValidClientID(connections.Spotify, bad) {
			t.Errorf("%q is no client id", bad)
		}
	}
}

func TestStoredTokensAreOfNoUseWithoutTheKeyOrToAnotherUser(t *testing.T) {
	secret := granted
	secret.Body = `{"access_token":"open-sesame","expires_in":3600,"refresh_token":"again-sesame"}`
	s := start(t, secret, plays, account)
	ada, bob := s.User("ada"), s.User("bob")
	s.connect(ada)
	s.Expect(0, "select count(*) from connections where position('sesame'::bytea in tokens) > 0")

	before := len(s.fake.Requests())
	s.Config.ConnectionsKey = key(8)
	s.read(true)
	s.Config.ConnectionsKey = key(7)
	s.Exec("update connections set next_check_at = now(), user_id = $1", bob)
	s.read(true)
	if len(s.fake.Requests()) != before {
		t.Error("the service was asked")
	}

	s.Exec("update connections set next_check_at = now(), user_id = $1", ada)
	s.read(true)
	s.Expect(1, "select count(*) from scrobbles")
}

func TestAppThatMayNoLongerReadAsksTheUserToConnectAgain(t *testing.T) {
	s := start(t, granted, apptest.Route{Match: "recently-played", Status: 403}, account)
	ada := s.User("ada")
	s.connect(ada)
	s.read(true)
	if !s.listed(ada).Expired {
		t.Error("it has not expired")
	}
}
