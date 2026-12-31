package tests

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/fmtracker/femme/internal/auth"
	"github.com/fmtracker/femme/internal/catalog"
)

type listed struct {
	Scrobbles []struct {
		ID         int64 `json:"id"`
		ListenedAt int64 `json:"listened_at"`
		Artist     struct {
			Name string `json:"name"`
		} `json:"artist"`
		Track struct {
			Title string `json:"title"`
		} `json:"track"`
		Album *struct {
			Title string `json:"title"`
		} `json:"album" femme:"required"`
		Source string `json:"source"`
	} `json:"scrobbles"`
	Next *string `json:"next" femme:"required"`
}

func TestTheNativeAPIStoresABatchAndReportsEachItem(t *testing.T) {
	s := start(t, nil)
	user := s.user("gil")
	const body = `{"scrobbles":[
 {"artist":"Björk","title":"Hyperballad","album":"Post","listened_at":1700000000,"duration_ms":321000,"played_ms":200000,"client":"test","unknown_field":1},
 {"artist":"Björk","title":"Hyperballad","listened_at":1700000000},
 {"artist":"","title":"x","listened_at":1700000000},
 {"artist":"Björk","title":"Joga","listened_at":1700000400,"duration_ms":305000,"played_ms":1000,"rule":"client"}
]}`
	batch := parse[struct {
		Accepted   int64    `json:"accepted"`
		Duplicates int64    `json:"duplicates"`
		Ignored    int64    `json:"ignored"`
		Results    []string `json:"results"`
	}](t, s.want(200, s.request(http.MethodPost, "/v1/scrobbles", body, "Authorization: Bearer "+s.newToken(user.id, auth.TokenAPI))))
	equal(t, 1, batch.Accepted)
	equal(t, 1, batch.Duplicates)
	equal(t, 2, batch.Ignored)
	equal(t, "accepted duplicate bad_artist too_short", strings.Join(batch.Results, " "))

	page := read[listed](s, "/v1/users/GIL/scrobbles", "")
	equal(t, 1, len(page.Scrobbles))
	play := page.Scrobbles[0]
	equal(t, "Björk", play.Artist.Name)
	equal(t, "Hyperballad", play.Track.Title)
	equal(t, "Post", play.Album.Title)
	equal(t, "native", play.Source)
	equal(t, 1_700_000_000, play.ListenedAt)
	equal(t, nil, page.Next)
}

func TestAMalformedOrOversizedBatchStoresNothing(t *testing.T) {
	s := start(t, nil)
	user := s.user("hal")
	const item = `{"artist":"A","title":"T","listened_at":1700000000}`
	tooMany := `{"scrobbles":[` + strings.Repeat(item+",", 1000) + item + "]}"
	for _, body := range []string{tooMany, `{"scrobbles":[]}`, `{"scrobbles":[{"artist":"A"}]}`, "nope"} {
		s.want(400, s.request(http.MethodPost, "/v1/scrobbles", body, "Authorization: Bearer "+user.token))
	}
	s.want(401, s.request(http.MethodPost, "/v1/scrobbles", `{"scrobbles":[]}`))
	s.Expect(0, "select count(*) from scrobbles")
}

func TestNowPlayingCanBeSetAndClearedOverHTTP(t *testing.T) {
	s := start(t, nil)
	user := s.user("ida")
	s.want(204, s.json(http.MethodPut, "/v1/now-playing", user.token, object{"artist": "A", "title": "T"}))
	s.Expect(1, "select count(*) from now_playing")
	s.want(400, s.json(http.MethodPut, "/v1/now-playing", user.token, object{"artist": "A", "title": ""}))
	s.want(204, s.json(http.MethodDelete, "/v1/now-playing", user.token, nil))
	s.Expect(0, "select count(*) from now_playing")
}

func TestOnlyTheOwnersSessionCanDeleteAScrobble(t *testing.T) {
	s := start(t, nil)
	owner, stranger := s.user("jan"), s.user("kim")
	s.submit(owner.id, catalog.Submission{Artist: "A", Title: "T", ListenedAt: 1_700_000_000})
	path := fmt.Sprintf("/v1/scrobbles/%d", s.Count("select id from scrobbles"))
	s.Exec("update users set taste_dirty = false")

	s.want(403, s.json(http.MethodDelete, path, s.newToken(owner.id, auth.TokenAPI), nil))
	s.want(404, s.json(http.MethodDelete, path, stranger.token, nil))
	s.Expect(0, "select count(*) from users where taste_dirty")
	s.want(204, s.json(http.MethodDelete, path, owner.token, nil))
	s.Expect(0, "select count(*) from scrobbles")
	s.Expect(1, "select count(*) from users where taste_dirty and username = 'jan'")
}

func TestPagingThroughPlaysWithEqualTimestampsLosesAndRepeatsNone(t *testing.T) {
	s := start(t, nil)
	user := s.user("lee")
	var items []catalog.Submission
	for i, title := range []string{"a", "b", "c", "d", "e", "f", "g"} {
		at := int64(1_700_000_000)
		if i >= 5 {
			at++
		}
		items = append(items, catalog.Submission{Artist: "A", Title: title, ListenedAt: at})
	}
	s.submit(user.id, items...)

	var seen []int64
	pages := 0
	for path := "/v1/users/lee/scrobbles?limit=2"; ; pages++ {
		page := read[listed](s, path, "")
		for _, play := range page.Scrobbles {
			equal(t, false, slices.Contains(seen, play.ID))
			seen = append(seen, play.ID)
		}
		if page.Next == nil {
			break
		}
		path = "/v1/users/lee/scrobbles?limit=2&before=" + *page.Next
	}
	equal(t, 7, len(seen))
	equal(t, 3, pages)
	// The earlier of the two ends a page.
	last := read[listed](s, "/v1/users/lee/scrobbles?limit=1", "")
	at := last.Scrobbles[0].ListenedAt
	equal(t, 6, len(read[listed](s, fmt.Sprintf("/v1/users/lee/scrobbles?to=%d&before=%s", at+1, *last.Next), "").Scrobbles))
	for _, play := range read[listed](s, fmt.Sprintf("/v1/users/lee/scrobbles?to=%d&before=%s", at, *last.Next), "").Scrobbles {
		equal(t, true, play.ListenedAt < at)
	}
	for _, query := range []string{"limit=0", "limit=201", "limit=x", "before=junk", "from=x", "to=1.5"} {
		s.want(400, s.request(http.MethodGet, "/v1/users/lee/scrobbles?"+query, ""))
	}
}

func TestAPrivateProfileLooksLikeAMissingOneToEveryoneButItsOwner(t *testing.T) {
	s := start(t, nil)
	owner, stranger := s.user("mia"), s.user("noa")
	s.Exec("update users set is_private = true where username = 'mia'")

	missing := s.want(404, s.request(http.MethodGet, "/v1/users/nobody/scrobbles", ""))
	for _, token := range []string{"", stranger.token} {
		hidden := s.want(404, s.json(http.MethodGet, "/v1/users/mia/scrobbles", token, nil))
		equal(t, missing.body, hidden.body)
	}
	s.want(200, s.json(http.MethodGet, "/v1/users/mia/scrobbles", owner.token, nil))
}
