package tests

import (
	"encoding/base64"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/fmtracker/femme/internal/catalog"
	"github.com/fmtracker/femme/internal/config"
	"github.com/fmtracker/femme/internal/covers"
)

const (
	pngCover  = "\x89PNG\r\n\x1a\n-pixels"
	jpegCover = "\xff\xd8\xff-pixels"
)

func encodeCover(image string) string { return base64.StdEncoding.EncodeToString([]byte(image)) }

// latestCover is the address of the cover on the user's latest play.
func latestCover(s *server, name string) *string {
	s.t.Helper()
	return read[struct {
		Scrobbles []struct {
			Track struct {
				Title string `json:"title"`
			} `json:"track"`
			Cover *string `json:"cover" femme:"required"`
		} `json:"scrobbles"`
	}](s, "/v1/users/"+name+"/scrobbles", "").Scrobbles[0].Cover
}

func putCover(s *server, path, token, image string) response {
	s.t.Helper()
	return s.request(http.MethodPut, path, image, "Authorization: Bearer "+token, "Content-Type: image/png")
}

func TestACoverSentWithAPlayShowsOnThatUsersPlaysOnly(t *testing.T) {
	s := start(t, func(c *config.Config) { c.PublicURL = "https://api.example" })
	user, other := s.user("rae"), s.user("sam")
	play := object{"artist": "Unknown", "title": "Demo", "listened_at": 1_700_000_000}
	s.want(200, s.json(http.MethodPost, "/v1/scrobbles", other.token, object{"scrobbles": []object{play}}))
	play["cover"] = encodeCover(pngCover)
	sent := s.want(200, s.json(http.MethodPost, "/v1/scrobbles", user.token, object{"scrobbles": []object{play}}))
	equal(t, 0, parse[struct {
		CoversRefused int64 `json:"covers_refused"`
	}](t, sent).CoversRefused)

	path := latestCover(s, "rae")
	image := s.want(200, s.request(http.MethodGet, *path, ""))
	equal(t, pngCover, image.body)
	equal(t, "image/png", image.header("Content-Type"))
	equal(t, "nosniff", image.header("X-Content-Type-Options"))
	equal(t, "user", image.header("X-Art-Source"))
	equal(t, nil, latestCover(s, "sam"))

	recent := read[struct {
		RecentTracks struct {
			Track []struct {
				Image []struct {
					Text string `json:"#text"`
				} `json:"image"`
			} `json:"track"`
		} `json:"recenttracks"`
	}](s, "/2.0/?api_key=any&format=json&method=user.getRecentTracks&user=rae", "")
	for _, size := range recent.RecentTracks.Track[0].Image {
		equal(t, "https://api.example"+*path, size.Text)
	}
}

func TestACoverCanComeWithWhatIsPlayingChangeAndGo(t *testing.T) {
	s := start(t, nil)
	user := s.user("tia")
	playing := object{"artist": "Unknown", "title": "Demo", "cover": encodeCover(jpegCover)}
	playingCover := func() *string {
		t.Helper()
		return read[struct {
			NowPlaying struct {
				Cover *string `json:"cover" femme:"required"`
			} `json:"now_playing"`
		}](s, "/v1/users/tia", "").NowPlaying.Cover
	}
	s.want(204, s.json(http.MethodPut, "/v1/now-playing", user.token, playing))
	first := *playingCover()
	// The same image keeps its address, so browsers keep their copy.
	s.want(204, s.json(http.MethodPut, "/v1/now-playing", user.token, playing))
	equal(t, first, *playingCover())

	s.want(204, putCover(s, "/v1/me/covers/1", user.token, pngCover))
	second := *playingCover()
	equal(t, pngCover, s.request(http.MethodGet, second, "").body)
	s.want(404, s.request(http.MethodGet, first, ""))

	for range 2 {
		s.want(204, s.json(http.MethodDelete, "/v1/me/covers/1", user.token, nil))
	}
	s.want(404, s.request(http.MethodGet, second, ""))
	equal(t, nil, playingCover())
}

func TestABadCoverIsRefusedAndItsPlayIsKept(t *testing.T) {
	s := start(t, nil)
	user := s.user("uli")
	large := jpegCover + strings.Repeat("\x00", covers.MaxImage+1-len(jpegCover))
	for i, bad := range []string{"not base64!", encodeCover("<svg onload=alert(1)>"), encodeCover(large), ""} {
		sent := s.json(http.MethodPost, "/v1/scrobbles", user.token, object{"scrobbles": []object{{"artist": "A", "title": "T", "listened_at": 1_700_000_000 + i, "cover": bad}}})
		result := parse[struct {
			Accepted      int64 `json:"accepted"`
			CoversRefused int64 `json:"covers_refused"`
		}](t, sent)
		equal(t, 1, result.Accepted)
		equal(t, 1, result.CoversRefused)
	}
	// The largest allowed image fits in a request, encoded too.
	largest := large[:covers.MaxImage]
	s.want(204, s.json(http.MethodPut, "/v1/now-playing", user.token, object{"artist": "A", "title": "T", "cover": encodeCover(largest)}))
	stored := s.request(http.MethodGet, *latestCover(s, "uli"), "")
	equal(t, true, largest == stored.body)

	s.want(400, putCover(s, "/v1/me/covers/1", user.token, "<svg/>"))
	s.want(400, putCover(s, "/v1/me/covers/1", user.token, large))
	s.want(404, putCover(s, "/v1/me/covers/99", user.token, pngCover))
	s.want(401, s.request(http.MethodPut, "/v1/me/covers/1", pngCover))
	s.want(404, s.request(http.MethodGet, "/v1/art/covers/00000000000000000000000000000000", ""))
	s.want(404, s.request(http.MethodGet, "/v1/art/covers/x", ""))
}

func TestOneRequestStoresAtMost50CoversAndEveryPlay(t *testing.T) {
	s := start(t, nil)
	user := s.user("uma")
	plays := make([]object, 51)
	for i := range plays {
		plays[i] = object{"artist": "A", "title": fmt.Sprintf("T%d", i), "listened_at": 1_700_000_000, "cover": encodeCover(pngCover)}
	}
	result := parse[struct {
		Accepted      int64 `json:"accepted"`
		CoversRefused int64 `json:"covers_refused"`
	}](t, s.json(http.MethodPost, "/v1/scrobbles", user.token, object{"scrobbles": plays}))
	equal(t, 51, result.Accepted)
	equal(t, 1, result.CoversRefused)
	s.Expect(50, "select count(*) from covers")
}

func TestAUsersCoversHaveATotalSizeAndGoWithTheAccount(t *testing.T) {
	s := start(t, nil)
	user, other := s.user("vic"), s.user("wes")
	for _, title := range []string{"One", "Two"} {
		if _, err := catalog.Resolve(t.Context(), s.Queries(), catalog.Submission{Artist: "A", Title: title}); err != nil {
			t.Fatal(err)
		}
	}
	// 100 MB less one byte, on the first track.
	s.Exec("insert into covers (user_id, track_id, key, size, digest) values ($1, 1, 'full', 104857599, '')", user.id)
	s.want(400, putCover(s, "/v1/me/covers/2", user.token, pngCover))
	s.want(204, putCover(s, "/v1/me/covers/2", other.token, pngCover))
	// Replacing the big one frees its space.
	s.want(204, putCover(s, "/v1/me/covers/1", user.token, pngCover))
	s.want(204, putCover(s, "/v1/me/covers/2", user.token, pngCover))
	// New images are counted by the hour; the one already there is not new.
	s.Exec("update rate_limits set count = 500 where bucket = 'cover:' || $1::bigint", user.id)
	s.want(429, putCover(s, "/v1/me/covers/1", user.token, jpegCover))
	s.want(204, putCover(s, "/v1/me/covers/1", user.token, pngCover))
	s.want(204, putCover(s, "/v1/me/covers/1", other.token, jpegCover))
	s.Exec("delete from users where username = 'vic'")
	s.Expect(2, "select count(*) from covers")
}
