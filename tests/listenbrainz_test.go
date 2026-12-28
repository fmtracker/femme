package tests

import (
	"net/http"
	"testing"

	"github.com/fmtracker/femme/internal/auth"
	"github.com/fmtracker/femme/internal/config"
)

// The complete document from https://listenbrainz.readthedocs.io/en/latest/users/json.html, unchanged.
const documentedListen = `{
  "listen_type": "single",
  "payload": [
    {
      "listened_at": 1443521965,
      "track_metadata": {
        "additional_info": {
          "media_player": "Rhythmbox",
          "submission_client": "Rhythmbox ListenBrainz Plugin",
          "submission_client_version": "1.0",
          "release_mbid": "bf9e91ea-8029-4a04-a26a-224e00a83266",
          "artist_mbids": [
            "db92a151-1ac2-438b-bc43-b82e149ddd50"
          ],
          "recording_mbid": "98255a8c-017a-4bc7-8dd6-1fa36124572b",
          "tags": [ "you", "just", "got", "rick rolled!"],
          "duration_ms": 222000
        },
        "artist_name": "Rick Astley",
        "track_name": "Never Gonna Give You Up",
        "release_name": "Whenever you need somebody"
      }
    }
  ]
}`

type listenBrainzFailure struct {
	Code  uint16 `json:"code"`
	Error string `json:"error"`
}

func listenBrainz(s *server, method, path, token, body string) response {
	s.t.Helper()
	return s.request(method, path, body, "Authorization: Token "+token)
}

func TestTheDocumentedSubmissionIsStoredOnceHoweverOftenItIsSent(t *testing.T) {
	s := start(t, nil)
	token := s.newToken(s.user("rick").id, auth.TokenAPI)

	for range 2 {
		r := s.want(200, listenBrainz(s, http.MethodPost, "/1/submit-listens", token, documentedListen))
		equal(t, `{"status":"ok"}`, r.body)
	}
	s.Expect(1, `select count(*) from scrobbles s join tracks tr on tr.id = s.track_id join artists a on a.id = tr.artist_id
join albums al on al.id = s.album_id
where a.name = 'Rick Astley' and tr.title = 'Never Gonna Give You Up' and al.title = 'Whenever you need somebody'
  and s.duration_ms = 222000 and tr.mbid = '98255a8c-017a-4bc7-8dd6-1fa36124572b'
  and s.client = 'Rhythmbox ListenBrainz Plugin' and s.source = 'listenbrainz' and s.listened_at = to_timestamp(1443521965)`)
}

func TestDurationsInSecondsAreReadAndAShortPlayIsThePlayersCall(t *testing.T) {
	s := start(t, nil)
	user := s.user("sue")

	s.want(200, listenBrainz(s, http.MethodPost, "/1/submit-listens", user.token,
		`{"listen_type":"import","payload":[{"listened_at":1700000000,"track_metadata":{"artist_name":"A","track_name":"T",
"additional_info":{"duration":200,"duration_played":3}}}]}`))
	s.Expect(1, "select count(*) from scrobbles where duration_ms = 200000 and played_ms = 3000")
}

func TestAnInvalidRequestIsRejectedWholeWithTheListenBrainzErrorShape(t *testing.T) {
	s := start(t, nil)
	user := s.user("tom")

	const good = `{"listened_at":1700000000,"track_metadata":{"artist_name":"A","track_name":"T"}}`
	for _, body := range []string{
		`{"listen_type":"single","payload":[` + good + `,` + good + `]}`,
		`{"listen_type":"import","payload":[]}`,
		`{"listen_type":"other","payload":[` + good + `]}`,
		`{"listen_type":"playing_now","payload":[` + good + `]}`,
		`{"listen_type":"single","payload":[{"track_metadata":{"artist_name":"A","track_name":"T"}}]}`,
		`{"listen_type":"import","payload":[` + good + `,{"listened_at":1700000001,"track_metadata":{"artist_name":"","track_name":"T"}}]}`,
		`{"listen_type":"import","payload":[` + good + `,{"listened_at":5,"track_metadata":{"artist_name":"A","track_name":"U"}}]}`,
		`{`,
	} {
		r := s.want(400, listenBrainz(s, http.MethodPost, "/1/submit-listens", user.token, body))
		equal(t, 400, parse[listenBrainzFailure](t, r).Code)
	}
	s.Expect(0, "select count(*) from scrobbles")

	anonymous := s.want(401, s.request(http.MethodPost, "/1/submit-listens", "{}"))
	equal(t, 401, parse[listenBrainzFailure](t, anonymous).Code)
}

func TestWebScrobblersRequestsAreAcceptedFromItsOwnOrigin(t *testing.T) {
	s := start(t, nil)
	user := s.user("wes")
	const origin = "Origin: chrome-extension://hhinaapppaileiechjoiifaancjggfjm"
	authorization := "Authorization: Token " + s.newToken(user.id, auth.TokenAPI)

	preflight := s.want(204, s.request(http.MethodOptions, "/webscrobbler", "", origin,
		"Access-Control-Request-Method: POST", "Access-Control-Request-Headers: authorization,content-type"))
	equal(t, "*", preflight.header("Access-Control-Allow-Origin"))
	equal(t, "Authorization, Content-Type", preflight.header("Access-Control-Allow-Headers"))

	playing := s.want(200, s.request(http.MethodPost, "/webscrobbler",
		`{"listen_type":"playing_now","payload":[{"track_metadata":{"artist_name":"FORTUNA 812","track_name":"Highway","additional_info":{"submission_client":"Web Scrobbler","submission_client_version":"3.25.0","music_service_name":"YouTube Music","origin_url":"https://music.youtube.com/watch?v=zxT9HT1XV2I&list=RDAMVMbQqZdPDwgcU","duration":124},"release_name":"Highway"}}]}`,
		origin, authorization))
	equal(t, `{"status":"ok"}`, playing.body)
	equal(t, "*", playing.header("Access-Control-Allow-Origin"))
	s.Expect(1, "select count(*) from now_playing")

	// The length can come with a fraction, or as something that is no number at all.
	s.want(200, s.request(http.MethodPost, "/webscrobbler", `{"listen_type":"import","payload":[
{"listened_at":1700000000,"track_metadata":{"artist_name":"FORTUNA 812","track_name":"Highway","additional_info":{"submission_client":"Web Scrobbler","release_artist_name":"Various Artists","duration":124.561},"release_name":"Highway"}},
{"listened_at":1700001000,"track_metadata":{"artist_name":"FORTUNA 812","track_name":"Highway","additional_info":{"submission_client":"Web Scrobbler","duration":"2:04"}}}]}`,
		origin, authorization))
	s.Expect(2, "select count(*) from scrobbles where client = 'Web Scrobbler'")
	s.Expect(1, "select count(*) from scrobbles s join albums al on al.id = s.album_id join artists a on a.id = al.artist_id where s.duration_ms = 124000 and a.name = 'Various Artists'")

	refused := s.want(401, s.request(http.MethodPost, "/webscrobbler", "{}", origin))
	equal(t, "*", refused.header("Access-Control-Allow-Origin"))
}

func TestTheOpenRouteSendsOneOriginHeaderWhenCORSIsConfiguredToo(t *testing.T) {
	s := start(t, func(c *config.Config) { c.CORSOrigin = "*" })
	r := s.request(http.MethodPost, "/webscrobbler", "{}", "Origin: https://site.example")
	equal(t, 1, len(r.head.Values("Access-Control-Allow-Origin")))
}

func TestPlayingNowIsSetWithoutATimestampAndCanBeDeleted(t *testing.T) {
	s := start(t, nil)
	user := s.user("uma")

	s.want(200, listenBrainz(s, http.MethodPost, "/1/submit-listens", user.token,
		`{"listen_type":"playing_now","payload":[{"track_metadata":{"artist_name":"A","track_name":"T"}}]}`))
	s.Expect(1, "select count(*) from now_playing")
	deleted := s.want(200, listenBrainz(s, http.MethodPost, "/1/playing-now/delete", user.token, "{}"))
	equal(t, `{"status":"ok"}`, deleted.body)
	s.Expect(0, "select count(*) from now_playing")
}

func TestValidateTokenDescribesTheToken(t *testing.T) {
	s := start(t, nil)
	user := s.user("vic")

	valid := s.want(200, listenBrainz(s, http.MethodGet, "/1/validate-token", user.token, ""))
	equal(t, `{"code":200,"message":"Token valid.","valid":true,"user_name":"vic"}`, valid.body)
	invalid := s.want(200, listenBrainz(s, http.MethodGet, "/1/validate-token", "00000000000000000000000000000000", ""))
	equal(t, `{"code":200,"message":"Token invalid.","valid":false}`, invalid.body)
	s.want(400, s.request(http.MethodGet, "/1/validate-token", ""))
}
