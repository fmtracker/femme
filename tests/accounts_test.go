package tests

import (
	"fmt"
	"net/http"
	"net/netip"
	"strings"
	"sync"
	"testing"

	"github.com/fmtracker/femme/internal/auth"
	"github.com/fmtracker/femme/internal/config"
)

type account struct {
	Username  string `json:"username"`
	IsPrivate bool   `json:"is_private"`
	CreatedAt int64  `json:"created_at"`
}

type session struct {
	Token string  `json:"token"`
	User  account `json:"user"`
}

type listedToken struct {
	ID    int64   `json:"id"`
	Name  *string `json:"name" femme:"required"`
	Kind  string  `json:"kind"`
	Token *string `json:"token"`
}

const (
	password   = "correct horse"
	wrongLogin = `{"error":{"code":"unauthorized","message":"wrong username or password"}}`
)

func register(s *server, name string) session {
	s.t.Helper()
	return parse[session](s.t, s.want(201, s.json(http.MethodPost, "/v1/auth/register", "", object{"username": name, "password": password})))
}

func login(s *server, name, secret string) response {
	s.t.Helper()
	return s.json(http.MethodPost, "/v1/auth/login", "", object{"username": name, "password": secret})
}

func errorCode(t *testing.T, r response) string {
	t.Helper()
	return parse[struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}](t, r).Error.Code
}

func TestRegisteringSignsTheUserInAndNamesAreUniqueInAnyLetterCase(t *testing.T) {
	s := start(t, nil)
	alice := register(s, "Alice_1")
	equal(t, 32, len(alice.Token))
	equal(t, "", strings.Trim(alice.Token, "0123456789abcdef"))
	equal(t, "Alice_1", alice.User.Username)
	equal(t, false, alice.User.IsPrivate)

	equal(t, "Alice_1", parse[account](t, s.want(200, s.json(http.MethodGet, "/v1/me", alice.Token, nil))).Username)

	again := s.want(409, s.json(http.MethodPost, "/v1/auth/register", "", object{"username": "alice_1", "password": password}))
	equal(t, "username_taken", errorCode(t, again))
}

func TestUsernamesAndPasswordsOutsideTheLimitsAreRefused(t *testing.T) {
	s := start(t, nil)
	for _, bad := range []struct{ name, secret string }{
		{"a", password},
		{strings.Repeat("a", 33), password},
		{"has space", password},
		{"björk", password},
		{"bob", "1234567"},
		{"bob", strings.Repeat("x", 129)},
	} {
		r := s.want(400, s.json(http.MethodPost, "/v1/auth/register", "", object{"username": bad.name, "password": bad.secret}))
		equal(t, "invalid_request", errorCode(t, r))
	}
	s.want(400, s.request(http.MethodPost, "/v1/auth/register", "{"))
}

func TestLoginWorksAndEveryFailureLooksTheSame(t *testing.T) {
	s := start(t, nil)
	register(s, "carol")
	equal(t, "carol", parse[session](t, s.want(200, login(s, "CAROL", password))).User.Username)
	for _, bad := range [][2]string{{"carol", "wrong password"}, {"nobody", password}, {"not a name", password}} {
		equal(t, wrongLogin, s.want(401, login(s, bad[0], bad[1])).body)
	}
}

func TestTheEleventhFailedLoginIsRateLimited(t *testing.T) {
	s := start(t, nil)
	register(s, "dave")
	for range 10 {
		s.want(401, login(s, "dave", "wrong password"))
	}
	equal(t, "rate_limited", errorCode(t, s.want(429, login(s, "dave", password))))
	// Another name has its own budget.
	s.want(401, login(s, "erin", password))
}

func TestSuccessfulLoginsDoNotUseUpTheFailureBudget(t *testing.T) {
	s := start(t, nil)
	register(s, "frank")
	for range 11 {
		s.want(200, login(s, "frank", password))
	}
}

func TestRegistrationIsLimitedPerClientAddressTakenFromTheProxyOnlyWhenTrusted(t *testing.T) {
	s := start(t, func(c *config.Config) { c.TrustProxy = true })
	from := func(name, forwarded string) response {
		body := fmt.Sprintf(`{"username":%q,"password":%q}`, name, password)
		return s.request(http.MethodPost, "/v1/auth/register", body, "X-Forwarded-For: "+forwarded)
	}
	for i, status := range []int{201, 201, 201, 201, 201, 429} {
		s.want(status, from(fmt.Sprintf("user%d", i), "203.0.113.9, 198.51.100.1"))
	}
	s.want(201, from("user9", "198.51.100.2"))
}

func TestLogoutEndsOnlyTheCurrentSession(t *testing.T) {
	s := start(t, nil)
	first := register(s, "gina")
	second := parse[session](t, login(s, "gina", password))
	s.want(204, s.json(http.MethodPost, "/v1/auth/logout", first.Token, nil))
	s.want(401, s.json(http.MethodGet, "/v1/me", first.Token, nil))
	s.want(200, s.json(http.MethodGet, "/v1/me", second.Token, nil))
}

func TestMissingMalformedAndExpiredTokensAreUnauthorized(t *testing.T) {
	s := start(t, nil)
	hank := register(s, "hank")
	for _, token := range []string{"", "nope", "00000000000000000000000000000000"} {
		equal(t, "unauthorized", errorCode(t, s.want(401, s.json(http.MethodGet, "/v1/me", token, nil))))
	}
	s.Exec("update tokens set expires_at = now() - interval '1 second'")
	s.want(401, s.json(http.MethodGet, "/v1/me", hank.Token, nil))
}

func TestASessionLasts30Days(t *testing.T) {
	s := start(t, nil)
	register(s, "ivan")
	s.Expect(30, "select round(extract(epoch from expires_at - created_at) / 86400)::int from tokens")
}

func TestPrivacyCanBeSwitched(t *testing.T) {
	s := start(t, nil)
	judy := register(s, "judy")
	equal(t, true, parse[account](t, s.want(200, s.json(http.MethodPatch, "/v1/me", judy.Token, object{"is_private": true}))).IsPrivate)
	equal(t, true, parse[account](t, s.json(http.MethodGet, "/v1/me", judy.Token, nil)).IsPrivate)
}

func TestChangingThePasswordNeedsTheOldOneAndEndsEveryOtherToken(t *testing.T) {
	s := start(t, nil)
	current := register(s, "kate")
	other := parse[session](t, login(s, "kate", password))
	player := parse[listedToken](t, s.json(http.MethodPost, "/v1/me/tokens", current.Token, object{"name": "player"}))

	change := func(status int, old, secret string) {
		t.Helper()
		s.want(status, s.json(http.MethodPost, "/v1/me/password", current.Token, object{"current_password": old, "new_password": secret}))
	}
	change(403, "wrong password", "another secret")
	change(400, password, "short")
	change(204, password, "another secret")
	s.want(200, s.json(http.MethodGet, "/v1/me", current.Token, nil))
	s.want(401, s.json(http.MethodGet, "/v1/me", other.Token, nil))
	// Whoever had the password could sign in a player too. An unknown token is 401, a player's 403.
	s.want(401, s.json(http.MethodGet, "/v1/me", *player.Token, nil))
	s.Expect(1, "select count(*) from tokens")
	s.want(401, login(s, "kate", password))
	s.want(200, login(s, "kate", "another secret"))
}

func TestDeletingTheAccountNeedsThePasswordAndRemovesEverything(t *testing.T) {
	s := start(t, nil)
	liam := register(s, "liam")
	s.want(403, s.json(http.MethodDelete, "/v1/me", liam.Token, object{"password": "wrong password"}))
	s.want(204, s.json(http.MethodDelete, "/v1/me", liam.Token, object{"password": password}))
	s.want(401, s.json(http.MethodGet, "/v1/me", liam.Token, nil))
	s.Expect(0, "select (select count(*) from users) + (select count(*) from tokens)")
	register(s, "liam")
}

func TestAPITokensAreShownOnceListedWithoutSecretsAndRevocableOnlyByTheirOwner(t *testing.T) {
	s := start(t, nil)
	owner := register(s, "mona")
	stranger := register(s, "nick")

	api := parse[listedToken](t, s.want(201, s.json(http.MethodPost, "/v1/me/tokens", owner.Token, object{"name": "player"})))
	equal(t, "api", api.Kind)
	equal(t, 32, len(*api.Token))

	listed := parse[struct {
		Tokens []listedToken `json:"tokens"`
	}](t, s.json(http.MethodGet, "/v1/me/tokens", owner.Token, nil)).Tokens
	equal(t, 1, len(listed))
	equalPtr(t, "player", listed[0].Name)
	equal(t, nil, listed[0].Token)

	// A player can check its token, but not manage the account.
	equal(t, "mona", parse[account](t, s.json(http.MethodGet, "/v1/me", *api.Token, nil)).Username)
	s.want(403, s.json(http.MethodPatch, "/v1/me", *api.Token, object{"is_private": true}))
	s.want(403, s.json(http.MethodGet, "/v1/me/tokens", *api.Token, nil))
	s.want(403, s.json(http.MethodPost, "/v1/auth/logout", *api.Token, nil))
	s.want(403, s.json(http.MethodDelete, "/v1/me", *api.Token, object{"password": password}))

	path := fmt.Sprintf("/v1/me/tokens/%d", api.ID)
	s.want(404, s.json(http.MethodDelete, path, stranger.Token, nil))
	s.want(204, s.json(http.MethodDelete, path, owner.Token, nil))
	s.want(401, s.json(http.MethodGet, "/v1/me", *api.Token, nil))
	s.want(404, s.json(http.MethodDelete, path, owner.Token, nil))
}

func TestTwoRegistrationsOfOneNameAtOnceGiveOneAccount(t *testing.T) {
	s := start(t, nil)
	var statuses [2]int
	var both sync.WaitGroup
	for i, name := range []string{"olga", "OLGA"} {
		both.Go(func() {
			statuses[i] = s.json(http.MethodPost, "/v1/auth/register", "", object{"username": name, "password": password}).status
		})
	}
	both.Wait()
	equal(t, 201+409, statuses[0]+statuses[1])
}

func TestFailedLoginsAcrossManyNamesAreLimitedPerAddress(t *testing.T) {
	s := start(t, nil)
	register(s, "quinn")
	for i := range 50 {
		s.want(401, login(s, fmt.Sprintf("guess%d", i), password))
	}
	s.want(429, login(s, "quinn", password))
	// A refused address stops creating per-name buckets.
	s.want(429, login(s, "another", password))
	s.Expect(0, "select count(*) from rate_limits where bucket like 'login:another:%'")
}

func TestAProxyThatAppendsItsOwnForwardedHeaderWinsOverTheClients(t *testing.T) {
	s := start(t, func(c *config.Config) { c.TrustProxy = true })
	for i, status := range []int{201, 201, 201, 201, 201, 429} {
		body := fmt.Sprintf(`{"username":"rita%d","password":%q}`, i, password)
		s.want(status, s.request(http.MethodPost, "/v1/auth/register", body,
			fmt.Sprintf("X-Forwarded-For: 203.0.113.%d", i), "X-Forwarded-For: 198.51.100.1"))
	}
}

func TestALoginVerifiedAgainstAPasswordThatHasSinceChangedGetsNoSession(t *testing.T) {
	s := start(t, nil)
	register(s, "sam")
	verified, err := auth.Login(t.Context(), s.App.App, "sam", password, "test")
	if err != nil {
		t.Fatal(err)
	}
	expect := func(want bool) {
		t.Helper()
		_, ok, err := auth.CreateLoginToken(t.Context(), s.Queries(), verified, auth.TokenSession)
		if err != nil {
			t.Fatal(err)
		}
		equal(t, want, ok)
	}
	expect(true)
	s.Exec("update users set password_hash = 'changed'")
	expect(false)
}

func TestIPv6ClientsAreRateLimitedByTheir64(t *testing.T) {
	ip := func(address string) string { return auth.ClientIP(false, netip.MustParseAddr(address), nil) }
	equal(t, ip("192.0.2.1"), ip("::ffff:192.0.2.1"))
	equal(t, ip("2001:db8:1:2::1"), ip("2001:db8:1:2:ffff::9"))
	equal(t, false, ip("2001:db8:1:2::1") == ip("2001:db8:1:3::1"))
}
