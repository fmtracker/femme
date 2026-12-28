// Third-party apps: registration, both OAuth flows, what a scope allows, and read limits.

package tests

import (
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/fmtracker/femme/internal/auth"
	"github.com/fmtracker/femme/internal/config"
)

const (
	// The example pair of RFC 7636, appendix B.
	pkceVerifier  = "dBjftJeZ4CVP-mB92K27uhbUJU1p1r_wW1gFWFOEjXk"
	pkceChallenge = "E9Melhoa2OwvFrEMTJguCHaoeK1t8URWbuGJSstw-cM"

	loopback = "http://127.0.0.1:9000/cb"
)

var roadsPlay = object{"scrobbles": []object{{"artist": "Portishead", "title": "Roads", "listened_at": 1700000000}}}

// registerApp returns the client id.
func registerApp(s *server, owner user) string {
	s.t.Helper()
	r := s.want(201, s.json(http.MethodPost, "/v1/me/apps", owner.token, object{"name": "Bot", "redirect_uris": []string{loopback, "https://bot.example/cb"}}))
	return parse[struct {
		ClientID string `json:"client_id"`
	}](s.t, r).ClientID
}

func postForm(s *server, path, format string, args ...any) response {
	s.t.Helper()
	return s.request(http.MethodPost, path, fmt.Sprintf(format, args...), formType)
}

func oauthFails(s *server, r response, code string) {
	s.t.Helper()
	equal(s.t, code, parse[oauthError](s.t, s.want(400, r)).Error)
}

type oauthError struct {
	Error string `json:"error"`
}

// approveApp has the user approve on the website; returns the code the app receives.
func approveApp(s *server, user user, app, scope string) string {
	s.t.Helper()
	r := s.want(200, s.json(http.MethodPost, "/v1/me/oauth/authorize", user.token, object{
		"client_id":      app,
		"redirect_uri":   loopback,
		"scope":          scope,
		"state":          "a b",
		"code_challenge": pkceChallenge,
		"approve":        true,
	}))
	redirect := parse[redirectTo](s.t, r).RedirectTo
	rest, started := strings.CutPrefix(redirect, loopback+"?code=")
	if !started || !strings.HasSuffix(redirect, "&state=a%20b") {
		s.t.Fatalf("redirect to %q", redirect)
	}
	return rest[:32]
}

func exchangeCode(s *server, app, code, proof string) response {
	s.t.Helper()
	return postForm(s, "/oauth/token", "grant_type=authorization_code&code=%s&client_id=%s&redirect_uri=%s&code_verifier=%s", code, app, loopback, proof)
}

type accessToken struct {
	AccessToken string `json:"access_token"`
}

func grantApp(s *server, user user, app, scope string) string {
	s.t.Helper()
	r := s.want(200, exchangeCode(s, app, approveApp(s, user, app, scope), pkceVerifier))
	return parse[accessToken](s.t, r).AccessToken
}

type deviceCodes struct {
	DeviceCode string `json:"device_code"`
	UserCode   string `json:"user_code"`
}

const pollDevice = "grant_type=urn:ietf:params:oauth:grant-type:device_code&device_code=%s&client_id=%s"

func TestAnAppSignsAUserInWithAPublicKeyAndPKCENeverASecret(t *testing.T) {
	s := start(t, func(c *config.Config) { c.WebURL = "http://web.invalid" })
	owner := s.user("dev")
	user := s.user("ann")
	app := registerApp(s, owner)
	equal(t, 32, len(app))

	begun := s.want(302, s.request(http.MethodGet, fmt.Sprintf("/oauth/authorize?response_type=code&client_id=%s&redirect_uri=%s&scope=scrobble&state=xyz&code_challenge=%s&code_challenge_method=S256", app, loopback, pkceChallenge), ""))
	equal(t, true, strings.HasPrefix(begun.header("Location"), "http://web.invalid/oauth/authorize?client_id="))

	about := parse[struct {
		Name  string `json:"name"`
		Owner string `json:"owner"`
	}](t, s.json(http.MethodGet, "/v1/apps/"+app, "", nil))
	equal(t, "Bot", about.Name)
	equal(t, "dev", about.Owner)

	code := approveApp(s, user, app, "scrobble")
	oauthFails(s, exchangeCode(s, app, code, "wrong-wrong-wrong-wrong-wrong-wrong-wrong-w"), "invalid_grant")
	// A failed attempt spends the code.
	oauthFails(s, exchangeCode(s, app, code, pkceVerifier), "invalid_grant")

	second := approveApp(s, user, app, "scrobble")
	granted := s.want(200, exchangeCode(s, app, second, pkceVerifier))
	equal(t, "no-store", granted.header("Cache-Control"))
	token := parse[struct {
		AccessToken string `json:"access_token"`
		TokenType   string `json:"token_type"`
		Scope       string `json:"scope"`
	}](t, granted)
	equal(t, "Bearer", token.TokenType)
	equal(t, "scrobble", token.Scope)
	oauthFails(s, exchangeCode(s, app, second, pkceVerifier), "invalid_grant")

	me := parse[struct {
		Username string `json:"username"`
	}](t, s.json(http.MethodGet, "/v1/me", token.AccessToken, nil))
	equal(t, "ann", me.Username)
}

func TestAuthorizationRequestsNeverRedirectToAnAddressTheAppDidNotRegister(t *testing.T) {
	s := start(t, func(c *config.Config) { c.WebURL = "http://web.invalid" })
	owner := s.user("dev")
	app := registerApp(s, owner)

	s.want(400, s.request(http.MethodGet, fmt.Sprintf("/oauth/authorize?response_type=code&client_id=%s&redirect_uri=https://evil.example/cb&code_challenge=%s&code_challenge_method=S256", app, pkceChallenge), ""))
	// Loopback ports are picked at run time, so only the port may differ.
	s.want(302, s.request(http.MethodGet, fmt.Sprintf("/oauth/authorize?response_type=code&client_id=%s&redirect_uri=http://127.0.0.1:51000/cb&code_challenge=%s&code_challenge_method=S256", app, pkceChallenge), ""))
	// Without PKCE the app is told, at its own address.
	noPKCE := s.want(302, s.request(http.MethodGet, "/oauth/authorize?response_type=code&client_id="+app+"&redirect_uri=https://bot.example/cb&state=s", ""))
	equal(t, "https://bot.example/cb?error=invalid_request&state=s", noPKCE.header("Location"))

	for _, uri := range []string{"http://bot.example/cb", "javascript:alert(1)", "https://bot.example/cb#x", "https://bot.example/a b"} {
		s.want(400, s.json(http.MethodPost, "/v1/me/apps", owner.token, object{"name": "x", "redirect_uris": []string{uri}}))
	}
}

func TestATerminalAppSignsInWithACodeTheUserTypesOnTheWebsite(t *testing.T) {
	s := start(t, func(c *config.Config) { c.WebURL = "http://web.invalid" })
	owner := s.user("dev")
	user := s.user("bea")
	app := registerApp(s, owner)

	device := parse[struct {
		DeviceCode      string `json:"device_code"`
		UserCode        string `json:"user_code"`
		VerificationURI string `json:"verification_uri"`
		Interval        uint32 `json:"interval"`
	}](t, s.want(200, postForm(s, "/oauth/device_authorization", "client_id=%s&scope=scrobble", app)))
	equal(t, "http://web.invalid/oauth/device", device.VerificationURI)
	equal(t, 5, device.Interval)
	equal(t, 9, len(device.UserCode))

	oauthFails(s, postForm(s, "/oauth/token", pollDevice, device.DeviceCode, app), "authorization_pending")
	oauthFails(s, postForm(s, "/oauth/token", pollDevice, device.DeviceCode, app), "slow_down")

	// Typed in lower case and without the dash.
	typed := strings.ToLower(device.UserCode[:4] + device.UserCode[5:])
	shown := parse[struct {
		Name  string `json:"name"`
		Scope string `json:"scope"`
	}](t, s.json(http.MethodGet, "/v1/me/oauth/device/"+typed, user.token, nil))
	equal(t, "Bot", shown.Name)
	equal(t, "scrobble", shown.Scope)
	s.want(204, s.json(http.MethodPost, "/v1/me/oauth/device", user.token, object{"user_code": device.UserCode, "approve": true}))

	s.Exec("update oauth_devices set polled_at = now() - interval '6 seconds'")
	granted := s.want(200, postForm(s, "/oauth/token", pollDevice, device.DeviceCode, app))
	s.want(200, s.json(http.MethodPost, "/v1/scrobbles", parse[accessToken](t, granted).AccessToken, roadsPlay))
	oauthFails(s, postForm(s, "/oauth/token", pollDevice, device.DeviceCode, app), "invalid_grant")

	refused := parse[deviceCodes](t, postForm(s, "/oauth/device_authorization", "client_id=%s", app))
	s.want(204, s.json(http.MethodPost, "/v1/me/oauth/device", user.token, object{"user_code": refused.UserCode, "approve": false}))
	oauthFails(s, postForm(s, "/oauth/token", pollDevice, refused.DeviceCode, app), "access_denied")
}

func TestAnAppTokenDoesOnlyWhatItsScopesSayInEveryProtocol(t *testing.T) {
	s := start(t, nil)
	owner := s.user("dev")
	user := s.user("cat")
	app := registerApp(s, owner)
	writer := grantApp(s, user, app, "scrobble")
	reader := grantApp(s, user, app, "read:private")
	nothing := grantApp(s, user, app, "")
	s.want(200, s.json(http.MethodPatch, "/v1/me", user.token, object{"is_private": true}))

	s.want(200, s.json(http.MethodPost, "/v1/scrobbles", writer, roadsPlay))
	s.want(403, s.json(http.MethodPost, "/v1/scrobbles", reader, roadsPlay))
	s.want(403, s.json(http.MethodPut, "/v1/now-playing", nothing, object{"artist": "a", "title": "b"}))
	s.want(403, s.json(http.MethodDelete, "/v1/now-playing", reader, nil))

	s.want(200, s.json(http.MethodGet, "/v1/users/cat", reader, nil))
	s.want(404, s.json(http.MethodGet, "/v1/users/cat", writer, nil))
	s.want(404, s.json(http.MethodGet, "/v1/users/cat/scrobbles", nothing, nil))
	s.want(200, s.json(http.MethodGet, "/v1/me/recommendations?kind=artists", reader, nil))
	s.want(200, s.json(http.MethodGet, "/v1/me/neighbours", reader, nil))
	s.want(403, s.json(http.MethodGet, "/v1/me/recommendations?kind=artists", writer, nil))
	s.want(403, s.json(http.MethodGet, "/v1/users/dev/similarity", writer, nil))

	// Never the account itself, whatever the scopes.
	all := grantApp(s, user, app, "scrobble read:private")
	s.want(403, s.json(http.MethodPatch, "/v1/me", all, object{"is_private": false}))
	s.want(403, s.json(http.MethodDelete, "/v1/me", all, object{"password": "whatever-password"}))
	s.want(403, s.json(http.MethodGet, "/v1/me/tokens", all, nil))
	s.want(403, s.json(http.MethodGet, "/v1/me/apps", all, nil))
	s.want(403, s.json(http.MethodGet, "/v1/me/authorizations", all, nil))
	s.want(403, s.json(http.MethodPost, "/v1/me/oauth/authorize", all, object{"client_id": app, "redirect_uri": loopback, "code_challenge": pkceChallenge, "approve": true}))
	s.want(403, s.json(http.MethodDelete, "/v1/scrobbles/1", all, nil))

	const listen = `{"listen_type":"single","payload":[{"listened_at":1700000500,"track_metadata":{"artist_name":"a","track_name":"b"}}]}`
	for _, tt := range []struct {
		token  string
		status int
		valid  string
	}{
		{reader, 401, `"valid":false`},
		{writer, 200, `"valid":true`},
	} {
		s.want(tt.status, listenBrainz(s, http.MethodPost, "/1/submit-listens", tt.token, listen))
		contains(t, listenBrainz(s, http.MethodGet, "/1/validate-token", tt.token, "").body, tt.valid)
	}
	const scrobble = "method=track.scrobble&api_key=x&sk=%s&artist=a&track=b&timestamp=1700000900"
	s.want(403, postForm(s, "/2.0/", scrobble, reader))
	s.want(200, postForm(s, "/2.0/", scrobble, writer))
	// Roads, the ListenBrainz play and the Last.fm one.
	s.Expect(3, "select count(*) from scrobbles")
}

func TestRevokingEndsAccessAtOnceByTheUserTheAppOrItsDeletion(t *testing.T) {
	s := start(t, nil)
	owner := s.user("dev")
	user := s.user("dan")
	app := registerApp(s, owner)
	first := grantApp(s, user, app, "scrobble")
	second := grantApp(s, user, app, "read:private")

	listed := parse[struct {
		Authorizations []struct {
			ClientID string `json:"client_id"`
			Name     string `json:"name"`
			Scope    string `json:"scope"`
		} `json:"authorizations"`
	}](t, s.json(http.MethodGet, "/v1/me/authorizations", user.token, nil))
	equal(t, 1, len(listed.Authorizations))
	equal(t, "scrobble read:private", listed.Authorizations[0].Scope)
	// App tokens are not player tokens.
	equal(t, `{"tokens":[]}`, s.json(http.MethodGet, "/v1/me/tokens", user.token, nil).body)

	s.want(200, postForm(s, "/oauth/revoke", "token=%s", first))
	// A token that is already gone gets the same answer.
	equal(t, "{}", postForm(s, "/oauth/revoke", "token=%s", first).body)
	s.want(401, s.json(http.MethodGet, "/v1/me", first, nil))
	s.want(200, s.json(http.MethodGet, "/v1/me", second, nil))

	path := "/v1/me/authorizations/" + app
	unspent := approveApp(s, user, app, "scrobble")
	s.want(204, s.json(http.MethodDelete, path, user.token, nil))
	s.want(401, s.json(http.MethodGet, "/v1/me", second, nil))
	oauthFails(s, exchangeCode(s, app, unspent, pkceVerifier), "invalid_grant")
	s.want(404, s.json(http.MethodDelete, path, user.token, nil))

	third := grantApp(s, user, app, "")
	apps := parse[struct {
		Apps []struct {
			ID int64 `json:"id"`
		} `json:"apps"`
	}](t, s.json(http.MethodGet, "/v1/me/apps", owner.token, nil)).Apps
	appPath := fmt.Sprintf("/v1/me/apps/%d", apps[0].ID)
	s.want(404, s.json(http.MethodDelete, appPath, user.token, nil))
	s.want(204, s.json(http.MethodDelete, appPath, owner.token, nil))
	s.want(401, s.json(http.MethodGet, "/v1/me", third, nil))
}

func TestAnonymousReadsAreLimitedAKeyRaisesTheLimitAndASignedInUserHasNone(t *testing.T) {
	s := start(t, func(c *config.Config) { c.AnonRate, c.KeyRate = 2, 4 })
	owner := s.user("dev")
	app := registerApp(s, owner)

	for range 2 {
		s.want(200, s.request(http.MethodGet, "/v1/users/dev", ""))
	}
	limited := s.want(429, s.request(http.MethodGet, "/v1/users/dev", ""))
	equal(t, "60", limited.header("Retry-After"))
	// A made-up token is no way around it.
	s.want(429, s.json(http.MethodGet, "/v1/users/dev", "00000000000000000000000000000000", nil))

	for range 3 {
		s.want(200, s.request(http.MethodGet, "/v1/users/dev", "", "X-Api-Key: "+app))
	}
	s.want(200, s.request(http.MethodGet, "/v1/users/dev?api_key="+app, ""))
	s.want(429, s.request(http.MethodGet, "/v1/users/dev", "", "X-Api-Key: "+app))
	// More keys from the same address buy nothing.
	s.want(429, s.request(http.MethodGet, "/v1/users/dev", "", "X-Api-Key: "+registerApp(s, owner)))

	for range 5 {
		s.want(200, s.json(http.MethodGet, "/v1/users/dev", owner.token, nil))
	}
}

func TestWithoutAWebsiteTheOAuthRoutesFailInTheShapeOAuthLibrariesRead(t *testing.T) {
	s := start(t, nil)
	for _, r := range []response{
		postForm(s, "/oauth/device_authorization", "client_id=x"),
		s.request(http.MethodGet, "/oauth/authorize", ""),
	} {
		equal(t, "server_error", parse[oauthError](t, s.want(500, r)).Error)
	}
}

func TestUnknownAPIKeysAreRefusedAndCountedLikeAnonymousReads(t *testing.T) {
	s := start(t, func(c *config.Config) { c.AnonRate = 2 })
	s.user("dev")
	for range 2 {
		s.want(401, s.request(http.MethodGet, "/v1/users/dev?api_key=nope", ""))
	}
	s.want(429, s.request(http.MethodGet, "/v1/users/dev?api_key=00000000000000000000000000000000", ""))
}

func TestChangingThePasswordDropsApprovalsThatWereNotExchangedYet(t *testing.T) {
	s := start(t, func(c *config.Config) { c.WebURL = "http://web.invalid" })
	owner := s.user("dev")
	registered := s.json(http.MethodPost, "/v1/auth/register", "", object{"username": "eve", "password": "first-password"})
	eve := user{name: "eve", token: parse[struct {
		Token string `json:"token"`
	}](t, registered).Token}
	app := registerApp(s, owner)

	code := approveApp(s, eve, app, "read:private")
	device := parse[deviceCodes](t, postForm(s, "/oauth/device_authorization", "client_id=%s", app))
	s.want(204, s.json(http.MethodPost, "/v1/me/oauth/device", eve.token, object{"user_code": device.UserCode, "approve": true}))

	s.want(204, s.json(http.MethodPost, "/v1/me/password", eve.token, object{"current_password": "first-password", "new_password": "second-password"}))
	oauthFails(s, exchangeCode(s, app, code, pkceVerifier), "invalid_grant")
	oauthFails(s, postForm(s, "/oauth/token", pollDevice, device.DeviceCode, app), "invalid_grant")
}

func TestNothingAskedForWhileThePasswordChangesOutlivesTheChange(t *testing.T) {
	s := start(t, func(c *config.Config) { c.WebURL = "http://web.invalid" })
	app := registerApp(s, s.user("dev"))
	s.want(201, s.json(http.MethodPost, "/v1/auth/register", "", object{"username": "eve", "password": "first-password"}))
	eve := s.Count("select id from users where username = 'eve'")
	device := parse[deviceCodes](t, postForm(s, "/oauth/device_authorization", "client_id=%s", app))
	requestToken := strings.Repeat("a", 32)
	s.Exec("insert into lastfm_requests (token_hash, api_key, expires_at) values (sha256(decode($1, 'hex')), 'key', now() + interval '1 hour')", requestToken)

	for _, tt := range []struct {
		path string
		body object
		want int
	}{
		{"/v1/me/tokens", object{"name": "player"}, 401},
		{"/v1/me/oauth/authorize", object{"client_id": app, "redirect_uri": loopback, "code_challenge": pkceChallenge, "approve": true}, 401},
		{"/v1/me/oauth/device", object{"user_code": device.UserCode, "approve": true}, 401},
		{"/v1/me/lastfm/authorize", object{"callback": "https://app.example/", "api_key": "key"}, 401},
		{"/v1/me/lastfm/approve", object{"token": requestToken}, 401},
		// The old password was right when it was checked.
		{"/v1/me/password", object{"current_password": "first-password", "new_password": "stolen-password"}, 403},
	} {
		token := s.newToken(eve, auth.TokenSession)
		// What a password change does, stopped before its commit.
		change, err := s.Pool.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		for _, sql := range []string{"update users set password_hash = password_hash || 'x' where id = $1", "delete from tokens where user_id = $1"} {
			if _, err := change.Exec(t.Context(), sql, eve); err != nil {
				t.Fatal(err)
			}
		}
		var answer response
		var asking sync.WaitGroup
		asking.Go(func() { answer = s.json(http.MethodPost, tt.path, token, tt.body) })
		for deadline := time.Now().Add(5 * time.Second); s.Count("select count(*) from pg_stat_activity where datname = current_database() and wait_event_type = 'Lock'") == 0; {
			if time.Now().After(deadline) {
				t.Errorf("%s did not wait for the change", tt.path)
				break
			}
			time.Sleep(5 * time.Millisecond)
		}
		if err := change.Commit(t.Context()); err != nil {
			t.Fatal(err)
		}
		asking.Wait()
		if answer.status != tt.want {
			t.Fatalf("%s: %d, want %d: %s", tt.path, answer.status, tt.want, answer.body)
		}
		s.Exec("update users set password_hash = rtrim(password_hash, 'x') where id = $1", eve)
	}
	s.Expect(0, "select (select count(*) from tokens where user_id <> 1) + (select count(*) from oauth_codes) + (select count(*) from oauth_devices where user_id is not null) + (select count(*) from lastfm_requests where user_id is not null)")
}

func TestAppNamesCannotHideOrReorderCharacters(t *testing.T) {
	s := start(t, nil)
	owner := s.user("dev")
	for _, name := range []string{"a\u202Eb", "fem\u200Bme", "\u2066x", "a\u0085"} {
		s.want(400, s.json(http.MethodPost, "/v1/me/apps", owner.token, object{"name": name}))
	}
	s.want(201, s.json(http.MethodPost, "/v1/me/apps", owner.token, object{"name": "Björk ボット"}))
}
