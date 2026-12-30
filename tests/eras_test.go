package tests

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
)

type era struct {
	ID     int64   `json:"id"`
	Title  string  `json:"title"`
	Note   *string `json:"note" femme:"required"`
	From   string  `json:"from"`
	To     *string `json:"to" femme:"required"`
	Color  *string `json:"color" femme:"required"`
	Banner *string `json:"banner" femme:"required"`
	Plays  int64   `json:"plays"`
	Albums []struct {
		Title string `json:"title"`
	} `json:"albums"`
}

func erasOf(s *server, name, token, query string) []era {
	s.t.Helper()
	return parse[struct {
		Items []era `json:"items"`
	}](s.t, s.want(200, s.json(http.MethodGet, "/v1/users/"+name+"/eras"+query, token, nil))).Items
}

func addEra(s *server, u user, body object) int64 {
	s.t.Helper()
	return parse[struct {
		ID int64 `json:"id"`
	}](s.t, s.want(201, s.json(http.MethodPost, "/v1/me/eras", u.token, body))).ID
}

func eraPath(id int64) string { return fmt.Sprintf("/v1/me/eras/%d", id) }

func TestAnEraCountsItsFirstAndLastDayInTheTimeZoneAskedFor(t *testing.T) {
	s := start(t, nil)
	ada := s.user("ada")
	// 1 December 2019 at 00:00:30 UTC, the 31st at 23:59 UTC, and a minute into January.
	playOnce(s, ada, "Portishead", "Roads", "Dummy", 1_575_158_430)
	playOnce(s, ada, "Portishead", "Glory Box", "Dummy", 1_575_200_000)
	playOnce(s, ada, "Burial", "Archangel", "Untrue", 1_577_836_740)
	playOnce(s, ada, "Björk", "Hunter", "Homogenic", 1_577_836_860)

	addEra(s, ada, object{"title": "First", "from": "2019-12-01", "to": "2019-12-31"})
	id := addEra(s, ada, object{"title": " Later ", "from": "2020-01-01", "note": " snow \n", "color": "#FFB454"})
	eras := erasOf(s, "ada", "", "")
	equal(t, 2, len(eras))
	equal(t, "Later", eras[0].Title)
	equalPtr(t, "snow", eras[0].Note)
	equalPtr(t, "#ffb454", eras[0].Color)
	equal(t, true, eras[0].To == nil)
	equal(t, int64(1), eras[0].Plays)
	equal(t, int64(3), eras[1].Plays)
	equal(t, "Dummy", eras[1].Albums[0].Title)
	equal(t, "Untrue", eras[1].Albums[1].Title)
	equalPtr(t, "2019-12-31", eras[1].To)

	// In New York the first of them was still in November, and the last one in December.
	there := erasOf(s, "ada", "", "?tz=America/New_York")
	equal(t, int64(0), there[0].Plays)
	equal(t, 0, len(there[0].Albums))
	equal(t, int64(3), there[1].Plays)
	s.want(400, s.json(http.MethodGet, "/v1/users/ada/eras?tz=Mars", "", nil))

	s.want(204, s.json(http.MethodPut, eraPath(id), ada.token, object{"title": "One day", "from": "2019-12-01", "to": "2019-12-01"}))
	changed := erasOf(s, "ada", "", "")
	equal(t, "One day", changed[0].Title)
	equal(t, int64(2), changed[0].Plays)
	equal(t, true, changed[0].Note == nil && changed[0].Color == nil)

	for _, bad := range []object{
		{"title": " ", "from": "2020-01-01"},
		{"title": strings.Repeat("x", 61), "from": "2020-01-01"},
		{"title": "x"},
		{"title": "x", "from": "2020-02-30"},
		{"title": "x", "from": "yesterday"},
		{"title": "x", "from": "2020-01-02", "to": "2020-01-01"},
		{"title": "x", "from": "2020-01-01", "color": "#000000"},
		{"title": "x", "from": "2020-01-01", "note": strings.Repeat("x", 301)},
	} {
		s.want(400, s.json(http.MethodPost, "/v1/me/eras", ada.token, bad))
		s.want(400, s.json(http.MethodPut, eraPath(id), ada.token, bad))
	}
	for range 28 {
		addEra(s, ada, object{"title": "more", "from": "2020-01-01"})
	}
	s.want(400, s.json(http.MethodPost, "/v1/me/eras", ada.token, object{"title": "too many", "from": "2020-01-01"}))
}

func TestAnErasBannerGoesWithItAndOnlyItsUserChangesIt(t *testing.T) {
	s := start(t, nil)
	mod, ada, bob := s.user("mod"), s.user("ada"), s.user("bob")
	setRole(s, mod, "moderator")
	first := addEra(s, ada, object{"title": "Shoegaze winter", "from": "2019-12-01"})
	second := addEra(s, ada, object{"title": "Another", "from": "2018-12-01"})
	s.want(204, putImage(s, "/v1/me/banner", ada.token, pngImage))
	s.want(204, putImage(s, eraPath(first)+"/banner", ada.token, jpegImage))
	s.want(204, putImage(s, eraPath(second)+"/banner", ada.token, pngImage))
	s.want(400, putImage(s, eraPath(first)+"/banner", ada.token, "text"))
	banner := erasOf(s, "ada", "", "")[0].Banner
	equal(t, jpegImage, s.want(200, s.request(http.MethodGet, *banner, "")).body)

	for _, r := range []response{
		putImage(s, eraPath(first)+"/banner", bob.token, pngImage),
		s.json(http.MethodDelete, eraPath(first)+"/banner", bob.token, nil),
		s.json(http.MethodPut, eraPath(first), bob.token, object{"title": "mine", "from": "2020-01-01"}),
		s.json(http.MethodDelete, eraPath(first), bob.token, nil),
	} {
		s.want(404, r)
	}
	equal(t, "Shoegaze winter", erasOf(s, "ada", "", "")[0].Title)

	// All pictures and both eras are in the export, which an import skips.
	exported := s.json(http.MethodGet, "/v1/me/export", ada.token, nil).body
	equal(t, 1+3+2, strings.Count(exported, "\n"))
	contains(t, exported, `"Shoegaze winter"`)
	result := parse[struct {
		Ignored int32 `json:"ignored"`
	}](t, s.request(http.MethodPost, "/v1/me/imports", exported+`{"artist":"A","title":"T","listened_at":1700000000}`+"\n", "Authorization: Bearer "+ada.token))
	equal(t, 0, result.Ignored)

	s.want(204, s.json(http.MethodDelete, eraPath(first), ada.token, nil))
	s.want(404, s.request(http.MethodGet, *banner, ""))
	s.Expect(2, "select count(*) from profile_images")

	s.want(200, s.json(http.MethodPatch, "/v1/me", ada.token, object{"layout": []object{{"type": "eras", "width": "full", "visibility": "me"}}}))
	equal(t, 0, len(erasOf(s, "ada", bob.token, "")))
	equal(t, 1, len(erasOf(s, "ada", ada.token, "")))

	s.want(403, s.json(http.MethodDelete, "/v1/admin/users/ada/eras", bob.token, nil))
	s.want(204, s.json(http.MethodDelete, "/v1/admin/users/ada/eras", mod.token, nil))
	equal(t, 0, len(erasOf(s, "ada", ada.token, "")))
	s.Expect(1, "select count(*) from admin_log where action = 'user.eras'")
	s.Expect(1, "select count(*) from profile_images")
}
