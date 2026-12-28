package tests

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"net/http"
	"net/url"
	"testing"

	"github.com/fmtracker/femme/internal/apptest"
	"github.com/fmtracker/femme/internal/config"
	"github.com/fmtracker/femme/internal/connections"
)

var (
	spotifyTokens  = apptest.Route{Match: "/api/token", Body: `{"access_token":"a1","token_type":"Bearer","expires_in":3600,"refresh_token":"r1"}`}
	spotifyAccount = apptest.Route{Match: "/v1/me", Body: `{"id":"ada-s","display_name":"Ada","external_urls":{"spotify":"https://open.spotify.com/user/ada-s"}}`}
	// spotifyPlays are 200 seconds that ended at 1700000200, and an item without a track.
	spotifyPlays = apptest.Route{Match: "recently-played", Body: `{"items":[{"played_at":"2023-11-14T22:16:40.123Z","track":{"name":"Roads","duration_ms":200000,"artists":[{"name":"Portishead"},{"name":"X"}],"album":{"name":"Dummy","artists":[{"name":"Portishead"}]}}},{"played_at":"2023-11-14T22:10:00Z","track":null}]}`}
)

const (
	ownSpotifyApp   = "0123456789abcdef0123456789abcdef"
	otherSpotifyApp = "ffffffffffffffffffffffffffffffff"
	connectionsDue  = "update connections set next_check_at = now()"
)

// connectable is a server whose users can connect accounts of a stand-in for Spotify.
type connectable struct {
	*server
	spotify *apptest.Upstream
}

func startConnectable(t *testing.T, routes ...apptest.Route) connectable {
	t.Helper()
	spotify := apptest.StartUpstream(t, routes...)
	return connectable{spotify: spotify, server: start(t, func(c *config.Config) {
		c.WebURL, c.ConnectionsKey = "https://fm.test", (*[32]byte)(bytes.Repeat([]byte{7}, 32))
		c.SpotifyAuthURL, c.SpotifyAPIURL = spotify.URL, spotify.URL
	})}
}

// leave returns the parameters the user is sent to the service with.
func (s connectable) leave(token, app string) url.Values {
	s.t.Helper()
	answer := s.want(200, s.json(http.MethodPost, "/v1/me/connections/spotify/authorize", token, object{"client_id": app}))
	to := parse[struct {
		RedirectTo string `json:"redirect_to"`
	}](s.t, answer).RedirectTo
	contains(s.t, to, "redirect_uri=https%3A%2F%2Ffm.test%2Fsettings%2Fconnections%2Fspotify")
	address, err := url.Parse(to)
	if err != nil {
		s.t.Fatal(err)
	}
	return address.Query()
}

func (s connectable) begin(token string) string {
	s.t.Helper()
	return s.leave(token, ownSpotifyApp).Get("state")
}

func (s connectable) finish(status int, token, state string) {
	s.t.Helper()
	s.want(status, s.json(http.MethodPost, "/v1/me/connections/spotify", token, object{"code": "c", "state": state}))
}

func (s connectable) connect(token string) {
	s.t.Helper()
	s.finish(204, token, s.begin(token))
}

// read is the worker, which reads the plays and does not know the website.
func (s connectable) read(want bool) {
	s.t.Helper()
	web := s.Config.WebURL
	s.Config.WebURL = ""
	defer func() { s.Config.WebURL = web }()
	if got, err := connections.ReadNext(s.t.Context(), s.App.App); err != nil || got != want {
		s.t.Fatalf("read = %t, %v; want %t", got, err, want)
	}
}

type connectionShown struct {
	AccountName string `json:"account_name"`
	Shown       bool   `json:"shown"`
	Scrobbles   bool   `json:"scrobbles"`
	Expired     bool   `json:"expired"`
}

func (s connectable) listed(token string) *connectionShown {
	s.t.Helper()
	list := parse[struct {
		Services []struct {
			Service     string           `json:"service"`
			CanScrobble bool             `json:"can_scrobble"`
			Connection  *connectionShown `json:"connection"`
		} `json:"services"`
	}](s.t, s.want(200, s.json(http.MethodGet, "/v1/me/connections", token, nil))).Services
	equal(s.t, 1, len(list))
	return list[0].Connection
}

// made is the connection the user has.
func (s connectable) made(token string) connectionShown {
	s.t.Helper()
	made := s.listed(token)
	if made == nil {
		s.t.Fatal("nothing is connected")
	}
	return *made
}

func (s connectable) change(token string, body object) {
	s.t.Helper()
	s.want(204, s.json(http.MethodPatch, "/v1/me/connections/spotify", token, body))
}

func TestAConnectedAccountScrobblesAndShowsOnTheProfileOnlyWhenAskedTo(t *testing.T) {
	s := startConnectable(t, spotifyTokens, spotifyPlays, spotifyAccount)
	ada := s.user("ada")
	equal(t, nil, s.listed(ada.token))
	s.connect(ada.token)
	equal(t, connectionShown{AccountName: "Ada", Scrobbles: true}, s.made(ada.token))

	s.read(true)
	s.Expect(1_700_000_000, "select extract(epoch from listened_at)::bigint from scrobbles where source = 'connection' and client = 'Spotify'")
	s.read(false)
	s.Exec(connectionsDue)
	s.read(true)
	s.Expect(1, "select count(*) from scrobbles")

	type link struct {
		Service string  `json:"service"`
		Name    string  `json:"name"`
		URL     *string `json:"url"`
	}
	onProfile := func() []link {
		t.Helper()
		return parse[struct {
			Connections []link `json:"connections"`
		}](t, s.want(200, s.json(http.MethodGet, "/v1/users/ada", "", nil))).Connections
	}
	equal(t, 0, len(onProfile()))
	s.change(ada.token, object{"shown": true})
	shown := onProfile()
	if len(shown) != 1 || shown[0].URL == nil || *shown[0].URL != "https://open.spotify.com/user/ada-s" {
		t.Fatalf("the profile shows %+v", shown)
	}

	s.change(ada.token, object{"scrobbles": false})
	s.Exec(connectionsDue)
	s.read(false)
	s.want(204, s.json(http.MethodDelete, "/v1/me/connections/spotify", ada.token, nil))
	equal(t, nil, s.listed(ada.token))
	s.Expect(1, "select count(*) from scrobbles")
	s.want(200, s.json(http.MethodDelete, "/v1/scrobbles?source=connection", ada.token, nil))
	s.Expect(0, "select count(*) from scrobbles")
}

func TestAPlayThatAnotherScrobblerSendsLateIsNotStoredTwiceAndARepeatIs(t *testing.T) {
	s := startConnectable(t, spotifyTokens, spotifyPlays, spotifyAccount)
	ada, bob := s.user("ada"), s.user("bob")
	s.connect(ada.token)
	s.read(true)
	type sent struct {
		Accepted   int64 `json:"accepted"`
		Duplicates int64 `json:"duplicates"`
	}
	at := func(token string, second int64) sent {
		t.Helper()
		return parse[sent](t, s.want(200, s.json(http.MethodPost, "/v1/scrobbles", token, object{"scrobbles": []object{{"artist": "Portishead", "title": "Roads", "listened_at": second}}})))
	}
	// The track is 200 seconds long, and Spotify's play began at 1700000000.
	equal(t, sent{Duplicates: 1}, at(ada.token, 1_700_000_020))
	equal(t, sent{Duplicates: 1}, at(ada.token, 1_699_999_900))
	equal(t, sent{Accepted: 1}, at(ada.token, 1_700_000_200))
	equal(t, sent{Accepted: 1}, at(bob.token, 1_700_000_020))
	s.Expect(3, "select count(*) from scrobbles")
}

func TestAnotherAccountIsNotShownBeforeTheUserSaysSoAndTheSameOneStays(t *testing.T) {
	first := spotifyAccount
	first.Times = 2
	s := startConnectable(t, spotifyTokens, first, apptest.Route{Match: "/v1/me", Body: `{"id":"other","display_name":"Other"}`})
	ada := s.user("ada")
	s.connect(ada.token)
	s.change(ada.token, object{"shown": true})
	s.connect(ada.token)
	equal(t, true, s.made(ada.token).Shown)
	s.connect(ada.token)
	equal(t, connectionShown{AccountName: "Other", Scrobbles: true}, s.made(ada.token))
}

func TestOnlyTheUserWhoLeftForTheServiceCanFinishAndOnce(t *testing.T) {
	s := startConnectable(t, spotifyTokens, spotifyAccount)
	ada, eve := s.user("ada"), s.user("eve")
	state := s.begin(ada.token)
	s.finish(409, eve.token, state)
	s.finish(409, ada.token, "x")
	equal(t, 0, s.spotify.Count("/api/token"))
	s.finish(204, ada.token, state)
	s.finish(409, ada.token, state)
	late := s.begin(ada.token)
	s.Exec("update connection_requests set expires_at = now()")
	s.finish(409, ada.token, late)
	s.want(403, s.json(http.MethodGet, "/v1/me/connections", s.newToken(ada.id, "api"), nil))
}

func TestAnAccountTheServiceRefusesIsToldSoAndAnOutageIsAnotherThing(t *testing.T) {
	s := startConnectable(t, spotifyTokens, apptest.Route{Match: "/v1/me", Status: 403, Times: 1}, apptest.Route{Match: "/v1/me", Status: 500})
	ada := s.user("ada")
	s.finish(403, ada.token, s.begin(ada.token))
	s.finish(503, ada.token, s.begin(ada.token))
	equal(t, nil, s.listed(ada.token))
}

func TestAnOldAccessTokenIsRenewedAndALostGrantAsksTheUserToConnectAgain(t *testing.T) {
	first := spotifyTokens
	first.Times = 1
	s := startConnectable(t,
		first,
		apptest.Route{Match: "/api/token", Body: `{"access_token":"a2","expires_in":3600}`, Times: 1},
		apptest.Route{Match: "/api/token", Status: 400, Body: `{"error":"invalid_grant"}`, Times: 1},
		spotifyTokens,
		apptest.Route{Match: "recently-played", Status: 401, Times: 1},
		spotifyPlays, spotifyAccount)
	ada := s.user("ada")
	s.connect(ada.token)
	s.read(true)
	s.Expect(1, "select count(*) from scrobbles")
	contains(t, s.spotify.Requests()[3].Body, "refresh_token=r1&client_id="+ownSpotifyApp)

	s.Exec("update connections set next_check_at = now(), access_expires_at = now()")
	s.read(true)
	equal(t, true, s.made(ada.token).Expired)
	s.Expect(0, "select count(*) from connections where tokens is not null")
	s.Exec(connectionsDue)
	s.read(false)

	through := s.Count("select read_through from connections")
	s.connect(ada.token)
	equal(t, false, s.made(ada.token).Expired)
	s.Expect(through, "select read_through from connections")
}

func TestALimitStopsAllRequestsOfThatAppForAsLongAsTheServiceAsksAlsoForWhoConnectsMeanwhile(t *testing.T) {
	s := startConnectable(t, spotifyTokens, apptest.Route{Match: "recently-played", Status: 429, RetryAfter: "43200", Times: 1}, spotifyPlays, spotifyAccount)
	ada, bob, eve := s.user("ada"), s.user("bob"), s.user("eve")
	s.connect(ada.token)
	s.connect(bob.token)
	away := s.begin(eve.token)
	s.read(true)
	s.Expect(1, "select count(*) from service_pauses where ends_at > now() + interval '11 hours'")

	before := len(s.spotify.Requests())
	s.finish(503, eve.token, away)
	s.want(503, s.json(http.MethodPost, "/v1/me/connections/spotify/authorize", ada.token, object{"client_id": ownSpotifyApp}))
	s.Exec(connectionsDue)
	s.read(false)
	equal(t, before, len(s.spotify.Requests()))
	equal(t, false, s.made(ada.token).Expired)

	s.finish(204, eve.token, s.leave(eve.token, otherSpotifyApp).Get("state"))
	s.read(true)
	s.Expect(1, "select count(*) from scrobbles")

	s.Exec("update service_pauses set ends_at = now()")
	s.read(true)
	s.Expect(2, "select count(*) from scrobbles")
}

func TestALimitMetWhileConnectingCountsToo(t *testing.T) {
	s := startConnectable(t, spotifyTokens, apptest.Route{Match: "/v1/me", Status: 429, RetryAfter: "43200"})
	ada := s.user("ada")
	s.finish(503, ada.token, s.begin(ada.token))
	s.Expect(1, "select count(*) from service_pauses where ends_at > now() + interval '11 hours'")
}

func TestTheCodeIsExchangedByTheAppThatWasStartedWithAndWithItsVerifier(t *testing.T) {
	s := startConnectable(t, spotifyTokens, spotifyAccount)
	ada := s.user("ada")
	sent := s.leave(ada.token, otherSpotifyApp)
	equal(t, otherSpotifyApp, sent.Get("client_id"))
	s.begin(ada.token)
	s.finish(204, ada.token, sent.Get("state"))

	body, err := url.ParseQuery(s.spotify.Requests()[0].Body)
	if err != nil {
		t.Fatal(err)
	}
	equal(t, otherSpotifyApp, body.Get("client_id"))
	digest := sha256.Sum256([]byte(body.Get("code_verifier")))
	equal(t, base64.RawURLEncoding.EncodeToString(digest[:]), sent.Get("code_challenge"))

	for _, bad := range []string{"", "short", "../../../../../../../../../../../", ownSpotifyApp + "0"} {
		s.want(400, s.json(http.MethodPost, "/v1/me/connections/spotify/authorize", ada.token, object{"client_id": bad}))
	}
}

func TestAnAppThatMayNoLongerReadAsksTheUserToConnectAgain(t *testing.T) {
	s := startConnectable(t, spotifyTokens, apptest.Route{Match: "recently-played", Status: 403}, spotifyAccount)
	ada := s.user("ada")
	s.connect(ada.token)
	s.read(true)
	equal(t, true, s.made(ada.token).Expired)
}

func TestWithoutAKeyForTheTokensThereIsNothingToConnect(t *testing.T) {
	s := start(t, func(c *config.Config) { c.WebURL = "https://fm.test" })
	ada := s.user("ada")
	equal(t, `{"services":[]}`, s.want(200, s.json(http.MethodGet, "/v1/me/connections", ada.token, nil)).body)
	s.want(404, s.json(http.MethodPost, "/v1/me/connections/spotify/authorize", ada.token, object{"client_id": ownSpotifyApp}))
	s.want(404, s.json(http.MethodPost, "/v1/me/connections/nothing/authorize", ada.token, nil))
}
