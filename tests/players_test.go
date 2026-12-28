package tests

import (
	"net/http"
	"strings"
	"testing"

	"github.com/fmtracker/femme/internal/auth"
)

// playerRequest was recorded from a real player against `femme serve`, secrets replaced by placeholders:
// listenbrainz-mpd 2.6.0 and yams 0.7.3 playing one 66 second file through MPD.
type playerRequest struct {
	Method        string  `json:"method"`
	Target        string  `json:"target"`
	ContentType   *string `json:"content_type"`
	Authorization *string `json:"authorization"`
	Body          string  `json:"body"`
}

func recordedRequests(t *testing.T, file string) []playerRequest {
	t.Helper()
	return parse[[]playerRequest](t, response{body: fixture(t, "players/"+file)})
}

// replay sends a recorded request; secrets are placeholders, each followed by its value.
func replay(s *server, r playerRequest, secrets ...string) response {
	s.t.Helper()
	fill := strings.NewReplacer(secrets...)
	var headers []string
	if r.ContentType != nil {
		headers = append(headers, "Content-Type: "+*r.ContentType)
	}
	if r.Authorization != nil {
		headers = append(headers, "Authorization: "+fill.Replace(*r.Authorization))
	}
	body := ""
	if r.Method == http.MethodPost {
		body = fill.Replace(r.Body)
	}
	return s.want(200, s.request(r.Method, fill.Replace(r.Target), body, headers...))
}

func TestListenbrainzMpdsRequestsAreAccepted(t *testing.T) {
	s := start(t, nil)
	token := s.newToken(s.user("lbm").id, auth.TokenAPI)

	for _, r := range recordedRequests(t, "listenbrainz-mpd.json") {
		replay(s, r, "LISTENBRAINZ_TOKEN", token)
	}
	s.Expect(1, "select count(*) from scrobbles where source = 'listenbrainz' and duration_ms = 66000")
}

func TestYamsSignsInAndItsRequestsAreAccepted(t *testing.T) {
	s := start(t, nil)
	user := s.user("yams")
	requestToken, sessionKey := "", ""

	for _, r := range recordedRequests(t, "yams.json") {
		answer := replay(s, r, "REQUEST_TOKEN", requestToken, "SESSION_KEY", sessionKey)
		if strings.Contains(r.Target, "auth.gettoken") {
			requestToken = xmlElement(t, answer.body, "token")
			s.want(204, s.json(http.MethodPost, "/v1/me/lastfm/approve", user.token, object{"token": requestToken}))
		}
		if strings.Contains(r.Target, "auth.getsession") {
			sessionKey = xmlElement(t, answer.body, "key")
		}
	}
	// It sends `timestamp=1797925659.4576037` and `duration=66.000`.
	s.Expect(1, "select count(*) from scrobbles where source = 'lastfm' and duration_ms = 66000 and listened_at = to_timestamp(1797925659)")
	s.Expect(66, "select round(extract(epoch from expires_at - started_at))::bigint from now_playing")
}
