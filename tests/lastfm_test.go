package tests

import (
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/fmtracker/femme/internal/auth"
	"github.com/fmtracker/femme/internal/config"
)

const formType = "Content-Type: application/x-www-form-urlencoded"

// formEncode takes names, each followed by its value.
func formEncode(params ...string) string {
	var out strings.Builder
	for i, text := range params {
		if i%2 == 1 {
			out.WriteByte('=')
		} else if i > 0 {
			out.WriteByte('&')
		}
		for _, c := range []byte(text) {
			if '0' <= c && c <= '9' || 'A' <= c && c <= 'Z' || 'a' <= c && c <= 'z' {
				out.WriteByte(c)
			} else {
				fmt.Fprintf(&out, "%%%02X", c)
			}
		}
	}
	return out.String()
}

func lastfmPost(s *server, params ...string) response {
	s.t.Helper()
	return s.request(http.MethodPost, "/2.0/", formEncode(params...), formType)
}

// xmlElement is the text between `<tag>` and `</tag>`.
func xmlElement(t *testing.T, body, tag string) string {
	t.Helper()
	_, rest, opened := strings.Cut(body, "<"+tag+">")
	text, _, closed := strings.Cut(rest, "</"+tag+">")
	if !opened || !closed {
		t.Fatalf("no element %q in %.500s", tag, body)
	}
	return text
}

func lastfmApprove(s *server, user user, token string) response {
	s.t.Helper()
	return s.json(http.MethodPost, "/v1/me/lastfm/approve", user.token, object{"token": token})
}

func lastfmAuthorize(s *server, token, callback, apiKey string) response {
	s.t.Helper()
	return s.json(http.MethodPost, "/v1/me/lastfm/authorize", token, object{"callback": callback, "api_key": apiKey})
}

type redirectTo struct {
	RedirectTo string `json:"redirect_to"`
}

// tokenAfter is the request token at the end of the address an approval answers with.
func tokenAfter(t *testing.T, r response, start string) string {
	t.Helper()
	back := parse[redirectTo](t, r).RedirectTo
	token, ok := strings.CutPrefix(back, start)
	if !ok {
		t.Fatalf("%q does not start with %q", back, start)
	}
	return token
}

func TestTheDesktopFlowGetATokenApproveItOnTheWebExchangeItOnce(t *testing.T) {
	s := start(t, func(c *config.Config) { c.WebURL = "https://web.example" })
	user := s.user("walt")

	issued := s.want(200, s.request(http.MethodGet, "/2.0/?method=auth.getToken&api_key=any", ""))
	token := xmlElement(t, issued.body, "token")

	redirect := s.want(302, s.request(http.MethodGet, "/api/auth/?api_key=any&token="+token, ""))
	equal(t, "https://web.example/connect/lastfm?token="+token, redirect.header("Location"))

	early := s.want(403, lastfmPost(s, "method", "auth.getSession", "api_key", "any", "token", token))
	contains(t, early.body, `<error code="14">`)

	s.want(204, lastfmApprove(s, user, token))
	s.want(404, lastfmApprove(s, user, token))

	granted := s.want(200, lastfmPost(s, "method", "auth.getSession", "api_key", "any", "token", token, "api_sig", "unchecked"))
	equal(t, "walt", xmlElement(t, granted.body, "name"))
	key := xmlElement(t, granted.body, "key")
	equal(t, 32, len(key))

	again := lastfmPost(s, "method", "auth.getSession", "api_key", "any", "token", token)
	contains(t, again.body, `<error code="4">`)

	s.want(200, lastfmPost(s, "method", "track.scrobble", "api_key", "any", "sk", key, "artist", "A", "track", "T", "timestamp", "1700000000"))
	s.Expect(1, "select count(*) from scrobbles where source = 'lastfm'")
}

func TestTheWebFlowACallbackAddressGetsATokenThatIsExchangedOnce(t *testing.T) {
	s := start(t, func(c *config.Config) { c.WebURL = "https://web.example" })
	user := s.user("vera")
	// What multi-scrobbler opens and expects back, `state` included.
	const callback = "http://192.168.1.10:9078/librefm/callback?state=a%2Bb"

	redirect := s.want(302, s.request(http.MethodGet, "/api/auth?api_key=any&cb=http%3A%2F%2F192.168.1.10%3A9078%2Flibrefm%2Fcallback%3Fstate%3Da%252Bb", ""))
	equal(t, "https://web.example/connect/lastfm?cb=http%3A%2F%2F192.168.1.10%3A9078%2Flibrefm%2Fcallback%3Fstate%3Da%252Bb&api_key=any", redirect.header("Location"))

	s.want(401, lastfmAuthorize(s, "", callback, "any"))
	// An app's own session key cannot approve more apps.
	s.want(403, lastfmAuthorize(s, s.newToken(user.id, auth.TokenLastfm), callback, "any"))

	token := tokenAfter(t, s.want(200, lastfmAuthorize(s, user.token, callback, "any")), callback+"&token=")

	granted := s.want(200, lastfmPost(s, "method", "auth.getSession", "api_key", "any", "token", token))
	equal(t, "vera", xmlElement(t, granted.body, "name"))
	again := lastfmPost(s, "method", "auth.getSession", "api_key", "any", "token", token)
	contains(t, again.body, `<error code="4">`)

	late := tokenAfter(t, lastfmAuthorize(s, user.token, "https://app.example/done", "any"), "https://app.example/done?token=")
	s.Exec("update lastfm_requests set expires_at = now() - interval '1 second'")
	expired := lastfmPost(s, "method", "auth.getSession", "api_key", "any", "token", late)
	contains(t, expired.body, `<error code="15">`)

	s.want(400, s.request(http.MethodGet, "/api/auth?api_key=any", ""))
	s.want(400, s.request(http.MethodGet, "/api/auth?cb=https%3A%2F%2Fapp.example", ""))
	s.want(400, lastfmAuthorize(s, user.token, callback, ""))
	both := s.request(http.MethodGet, "/api/auth?token="+token+"&cb=https%3A%2F%2Fapp.example", "")
	equal(t, "https://web.example/connect/lastfm?token="+token, both.header("Location"))
}

func TestATokenSeenInACallbackAddressIsUselessWithoutTheAppsKey(t *testing.T) {
	s := start(t, nil)
	user := s.user("tess")
	token := tokenAfter(t, lastfmAuthorize(s, user.token, "http://nas:9078/callback", "a long random key"), "http://nas:9078/callback?token=")
	s.Expect(1, "select count(*) from lastfm_requests where expires_at <= now() + interval '2 minutes'")

	stolen := s.want(403, lastfmPost(s, "method", "auth.getSession", "api_key", "guess", "token", token))
	contains(t, stolen.body, `<error code="4">`)
	// One guess is all there is.
	s.want(403, lastfmPost(s, "method", "auth.getSession", "api_key", "a long random key", "token", token))
	s.Expect(0, "select count(*) from tokens where kind = 'lastfm'")
}

func TestACallbackCannotPassForAnotherHost(t *testing.T) {
	s := start(t, func(c *config.Config) { c.WebURL = "https://web.example" })
	user := s.user("uma")
	for _, callback := range []string{
		"", "app.example",
		"javascript:alert(1)", "ftp://app.example",
		"https://", "https:///path",
		"https://:443/", "https://bank.example@evil.example/",
		`https://evil.example\@bank`, "https://evil.example#bank.example",
		"https://app.example/\r\nX: y",
		"https://bänk.example/",
		"https://bank.example%2eevil.example/",
	} {
		if r := lastfmAuthorize(s, user.token, callback, "any"); r.status != 400 {
			t.Errorf("authorize %q: %d", callback, r.status)
		}
		if r := s.request(http.MethodGet, "/api/auth?"+formEncode("api_key", "any", "cb", callback), ""); r.status != 400 {
			t.Errorf("redirect %q: %d", callback, r.status)
		}
	}
	s.Expect(0, "select count(*) from lastfm_requests")
	// An @ or % after the host names nobody.
	s.want(200, lastfmAuthorize(s, user.token, "https://app.example/@me%20", "any"))
	// Requests nobody finished are cleared by the next one.
	s.Exec("update lastfm_requests set expires_at = now() - interval '2 days'")
	s.want(200, lastfmAuthorize(s, user.token, "https://app.example/", "any"))
	s.Expect(1, "select count(*) from lastfm_requests")
}

func TestAnExpiredRequestTokenCannotBeApprovedOrExchanged(t *testing.T) {
	s := start(t, nil)
	user := s.user("xena")

	issued := s.request(http.MethodGet, "/2.0?method=auth.gettoken&api_key=any&format=json", "")
	token := parse[struct {
		Token string `json:"token"`
	}](t, issued).Token
	s.Expect(1, "select round(extract(epoch from expires_at - now()) / 3600)::bigint from lastfm_requests")
	s.Exec("update lastfm_requests set expires_at = now() - interval '1 second'")

	s.want(404, lastfmApprove(s, user, token))
	exchange := s.want(403, lastfmPost(s, "method", "auth.getSession", "api_key", "any", "token", token, "format", "json"))
	equal(t, 15, parse[lastfmError](t, exchange).Error)
	// Without a website there is nowhere to approve.
	s.want(404, s.request(http.MethodGet, "/api/auth/?api_key=any&token=00000000000000000000000000000000", ""))
}

func TestTheMobileFlowSignsInWithAPassword(t *testing.T) {
	s := start(t, nil)
	s.want(201, s.json(http.MethodPost, "/v1/auth/register", "", object{"username": "yara", "password": "correct horse"}))

	granted := s.want(200, lastfmPost(s, "method", "auth.getMobileSession", "api_key", "any", "username", "yara", "password", "correct horse"))
	equal(t, "yara", xmlElement(t, granted.body, "name"))
	equal(t, 32, len(xmlElement(t, granted.body, "key")))

	refused := s.want(403, lastfmPost(s, "method", "auth.getMobileSession", "api_key", "any", "username", "yara", "password", "wrong password"))
	contains(t, refused.body, `<lfm status="failed">`)
	contains(t, refused.body, `<error code="4">`)
	// Credentials must not travel in a URL.
	s.want(400, s.request(http.MethodGet, "/2.0/?method=auth.getMobileSession&api_key=any&username=yara&password=x", ""))
}

func TestASingleScrobbleAnswersLikeTheDocumentedSample(t *testing.T) {
	s := start(t, nil)
	key := s.newToken(s.user("zed").id, auth.TokenLastfm)

	r := s.want(200, lastfmPost(s, "method", "track.scrobble", "api_key", "any", "sk", key, "artist", "Test Artist", "track", "Test Track", "timestamp", "1287140447"))
	equal(t, `<?xml version='1.0' encoding='utf-8'?>
<lfm status="ok">
  <scrobbles accepted="1" ignored="0">
    <scrobble>
      <track corrected="0">Test Track</track>
      <artist corrected="0">Test Artist</artist>
      <album corrected="0"></album>
      <albumArtist corrected="0"></albumArtist>
      <timestamp>1287140447</timestamp>
      <ignoredMessage code="0"></ignoredMessage>
    </scrobble>
  </scrobbles>
</lfm>
`, r.body)
}

func TestABatchWithOneBadItemStoresTheRestAndEscapesNames(t *testing.T) {
	s := start(t, nil)
	key := s.newToken(s.user("abe").id, auth.TokenLastfm)

	r := s.want(200, lastfmPost(s,
		"method", "track.scrobble", "api_key", "any", "sk", key,
		"artist[0]", "AC/DC & <Friends>", "track[0]", `"Quote" 'n' roll`, "timestamp[0]", "1700000000",
		"album[0]", "Back", "duration[0]", "200", "artist[1]", "A",
		"track[1]", "Old", "timestamp[1]", "5", "artist[2]", "A",
		"track[2]", "T", "timestamp[2]", "1700000300",
	))
	contains(t, r.body, `<scrobbles accepted="2" ignored="1">`)
	contains(t, r.body, `<artist corrected="0">AC/DC &amp; &lt;Friends&gt;</artist>`)
	contains(t, r.body, `<track corrected="0">&quot;Quote&quot; &apos;n&apos; roll</track>`)
	contains(t, r.body, `<ignoredMessage code="3">`)
	s.Expect(2, "select count(*) from scrobbles")
	s.Expect(1, "select count(*) from scrobbles where duration_ms = 200000")
}

func TestJSONResponsesCarryTextNodesCountsTwiceAndArraysOnlyForSeveral(t *testing.T) {
	s := start(t, nil)
	key := s.newToken(s.user("bea").id, auth.TokenLastfm)

	type entry struct {
		Artist struct {
			Corrected string `json:"corrected"`
			Text      string `json:"#text"`
		} `json:"artist"`
		Timestamp      string `json:"timestamp"`
		IgnoredMessage struct {
			Code string `json:"code"`
		} `json:"ignoredMessage"`
	}
	single := lastfmPost(s, "method", "Track.Scrobble", "api_key", "any", "sk", key, "format", "json", "artist", "A", "track", "T", "timestamp", "1700000000")
	one := parse[struct {
		Scrobbles struct {
			Scrobble   entry  `json:"scrobble"`
			Accepted   uint32 `json:"accepted"`
			Ignored    uint32 `json:"ignored"`
			Attributes struct {
				Accepted uint32 `json:"accepted"`
				Ignored  uint32 `json:"ignored"`
			} `json:"@attr"`
		} `json:"scrobbles"`
	}](t, single).Scrobbles
	equal(t, 1, one.Accepted)
	equal(t, 1, one.Attributes.Accepted)
	equal(t, "0", one.Scrobble.Artist.Corrected)
	equal(t, "A", one.Scrobble.Artist.Text)
	equal(t, "1700000000", one.Scrobble.Timestamp)

	// The same play again counts as accepted.
	several := lastfmPost(s, "method", "track.scrobble", "api_key", "any", "sk", key, "format", "json", "artist[0]", "A", "track[0]", "T", "timestamp[0]", "1700000000", "artist[1]", " ", "track[1]", "T", "timestamp[1]", "1700000000")
	many := parse[struct {
		Scrobbles struct {
			Scrobble []entry `json:"scrobble"`
			Accepted uint32  `json:"accepted"`
			Ignored  uint32  `json:"ignored"`
		} `json:"scrobbles"`
	}](t, several).Scrobbles
	equal(t, 1, many.Accepted)
	equal(t, 1, many.Ignored)
	equal(t, "1", many.Scrobble[1].IgnoredMessage.Code)
}

func TestNowPlayingThroughLastfm(t *testing.T) {
	s := start(t, nil)
	key := s.newToken(s.user("cal").id, auth.TokenLastfm)

	r := s.want(200, lastfmPost(s, "method", "track.updateNowPlaying", "api_key", "any", "sk", key, "artist", "Test Artist", "track", "Test Track", "duration", "100"))
	equal(t, `<?xml version='1.0' encoding='utf-8'?>
<lfm status="ok">
  <nowplaying>
    <track corrected="0">Test Track</track>
    <artist corrected="0">Test Artist</artist>
    <album corrected="0"></album>
    <albumArtist corrected="0"></albumArtist>
    <ignoredMessage code="0"></ignoredMessage>
  </nowplaying>
</lfm>
`, r.body)
	s.Expect(100, "select round(extract(epoch from expires_at - started_at))::bigint from now_playing")
}

func TestProtocolErrorsHaveTheDocumentedCodesAndStatuses(t *testing.T) {
	s := start(t, nil)
	key := s.newToken(s.user("dee").id, auth.TokenLastfm)

	tooMany := []string{"method", "track.scrobble", "api_key", "any", "sk", key}
	for i := range 51 {
		tooMany = append(tooMany, fmt.Sprintf("artist[%d]", i), "A", fmt.Sprintf("track[%d]", i), "T", fmt.Sprintf("timestamp[%d]", i), "1700000000")
	}

	for _, tt := range []struct {
		params []string
		code   uint8
		status int
	}{
		{[]string{"method", "album.love", "api_key", "any"}, 3, 400},
		{[]string{"method", "auth.getToken"}, 10, 400},
		{[]string{"method", "track.scrobble", "api_key", "any", "sk", "0000", "artist", "A", "track", "T", "timestamp", "1700000000"}, 9, 403},
		{[]string{"method", "track.scrobble", "api_key", "any", "sk", key, "artist", "A"}, 6, 400},
		{tooMany, 6, 400},
	} {
		r := s.want(tt.status, lastfmPost(s, slices.Concat(tt.params, []string{"format", "json"})...))
		equal(t, tt.code, parse[lastfmError](t, r).Error)
	}
	s.Expect(0, "select count(*) from scrobbles")
}

func TestOnePlaySentThroughAllThreeProtocolsAtOnceIsStoredOnce(t *testing.T) {
	s := start(t, nil)
	user := s.user("eli")
	key := s.newToken(user.id, auth.TokenLastfm)

	var native, listenbrainz, lastfm response
	var all sync.WaitGroup
	all.Go(func() {
		native = s.request(http.MethodPost, "/v1/scrobbles", `{"scrobbles":[{"artist":"Björk","title":"Jóga","listened_at":1700000000}]}`,
			"Authorization: Bearer "+user.token, "Content-Type: application/json")
	})
	all.Go(func() {
		listenbrainz = s.request(http.MethodPost, "/1/submit-listens", `{"listen_type":"single","payload":[{"listened_at":1700000000,"track_metadata":{"artist_name":"BJÖRK","track_name":"jóga"}}]}`,
			"Authorization: Token "+user.token, "Content-Type: application/json")
	})
	all.Go(func() {
		lastfm = s.request(http.MethodPost, "/2.0/", formEncode("method", "track.scrobble", "api_key", "any", "sk", key, "artist", "björk", "track", "JÓGA", "timestamp", "1700000000"),
			"Authorization: none", formType)
	})
	all.Wait()
	s.want(200, native)
	s.want(200, listenbrainz)
	s.want(200, lastfm)
	s.Expect(1, "select count(*) from scrobbles")
}

func TestAFullBatchWithEveryDocumentedParameterKeepsAll50Plays(t *testing.T) {
	s := start(t, nil)
	key := s.newToken(s.user("fred").id, auth.TokenLastfm)

	params := []string{"method", "track.scrobble", "api_key", "any", "api_sig", "x", "sk", key}
	for i := range 50 {
		for _, name := range []string{"artist", "track", "timestamp", "album", "albumArtist", "duration", "trackNumber", "mbid", "context", "streamId", "chosenByUser"} {
			value := "1"
			if name == "timestamp" {
				value = strconv.Itoa(1_700_000_000 + i)
			}
			params = append(params, fmt.Sprintf("%s[%d]", name, i), value)
		}
	}
	s.want(200, lastfmPost(s, params...))
	s.Expect(50, "select count(*) from scrobbles")
}

func TestRequestTokensAreRateLimitedPerAddress(t *testing.T) {
	s := start(t, nil)
	for range 30 {
		s.want(200, s.request(http.MethodGet, "/2.0/?method=auth.getToken&api_key=any", ""))
	}
	limited := s.want(400, s.request(http.MethodGet, "/2.0/?method=auth.getToken&api_key=any", ""))
	contains(t, limited.body, `<error code="29">`)
	s.Expect(30, "select count(*) from lastfm_requests")
}

func TestABrokenPercentEscapeIsTheCallersMistakeInEveryProtocol(t *testing.T) {
	s := start(t, nil)
	// http.NewRequest accepts a broken escape in a query and sends it as it is.
	lastfm := s.want(400, s.request(http.MethodGet, "/2.0/?method=auth.getToken&api_key=%zz", ""))
	contains(t, lastfm.body, `<error code="6">`)
	native := s.want(400, s.request(http.MethodGet, "/v1/genres?q=%zz", ""))
	contains(t, native.body, "invalid_request")
}
