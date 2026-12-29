package tests

import (
	"net/http"
	"strings"
	"testing"

	"github.com/fmtracker/femme/internal/catalog"
)

type pinList struct {
	Albums []struct {
		ID     int64  `json:"id"`
		Title  string `json:"title"`
		Artist struct {
			Name string `json:"name"`
		} `json:"artist"`
		Note *string `json:"note" femme:"required"`
	} `json:"albums"`
	Track *struct {
		ID      int64   `json:"id"`
		Title   string  `json:"title"`
		Note    *string `json:"note" femme:"required"`
		Plays   int64   `json:"plays"`
		FirstAt *int64  `json:"first_at" femme:"required"`
	} `json:"track" femme:"required"`
}

func pinsOf(s *server, name string) pinList {
	s.t.Helper()
	return parse[pinList](s.t, s.want(200, s.request(http.MethodGet, "/v1/users/"+name+"/pins", "")))
}

func pinnedTitles(s *server, name string) string {
	s.t.Helper()
	var titles []string
	for _, album := range pinsOf(s, name).Albums {
		titles = append(titles, album.Title)
	}
	return strings.Join(titles, ", ")
}

func setPins(s *server, u user, albums []object, track object) response {
	s.t.Helper()
	body := object{"albums": albums}
	if track != nil {
		body["track"] = track
	}
	return s.json(http.MethodPut, "/v1/me/pins", u.token, body)
}

func newAlbum(s *server, artist, title string) int64 {
	s.t.Helper()
	return *resolveSong(s, catalog.Submission{Artist: artist, Title: title + " song", Album: &title}).AlbumID
}

func TestAlbumsAndATrackArePinnedInOrderWithNotesAndReplacedAsOne(t *testing.T) {
	s := start(t, nil)
	ada := s.user("ada")
	dummy, third := newAlbum(s, "Portishead", "Dummy"), newAlbum(s, "Portishead", "Third")
	equal(t, 0, len(pinsOf(s, "ada").Albums))
	equal(t, true, pinsOf(s, "ada").Track == nil)

	playOnce(s, ada, "Portishead", "Roads", "Dummy", 1_600_000_300)
	playOnce(s, ada, "Portishead", "Roads", "Dummy", 1_600_000_000)
	roads := newTrack(s, "Portishead", "Roads")
	s.want(204, setPins(s, ada, []object{{"id": third, "note": "  loud  "}, {"id": dummy, "note": " "}}, object{"id": roads, "note": "one\ntwo"}))
	pins := pinsOf(s, "ada")
	equal(t, "Third, Dummy", pinnedTitles(s, "ada"))
	equal(t, "Portishead", pins.Albums[0].Artist.Name)
	equalPtr(t, "loud", pins.Albums[0].Note)
	equal(t, true, pins.Albums[1].Note == nil)
	equal(t, "Roads", pins.Track.Title)
	equalPtr(t, "one\ntwo", pins.Track.Note)
	equal(t, 2, pins.Track.Plays)
	equalPtr(t, 1_600_000_000, pins.Track.FirstAt)

	// What is refused changes nothing.
	s.want(400, setPins(s, ada, []object{{"id": dummy}, {"id": dummy}}, nil))
	s.want(400, setPins(s, ada, []object{{"id": dummy, "note": strings.Repeat("é", 301)}}, nil))
	s.want(400, setPins(s, ada, make([]object, 13), nil))
	s.want(404, setPins(s, ada, []object{{"id": 999}}, nil))
	s.want(404, setPins(s, ada, []object{}, object{"id": 999}))
	s.want(401, setPins(s, user{}, []object{}, nil))
	equal(t, "Third, Dummy", pinnedTitles(s, "ada"))

	s.want(204, setPins(s, ada, []object{{"id": dummy, "note": strings.Repeat("é", 300)}}, nil))
	equal(t, "Dummy", pinnedTitles(s, "ada"))
	equal(t, true, pinsOf(s, "ada").Track == nil)
}

func TestPinsFollowAlbumsAndTracksThatBecomeOne(t *testing.T) {
	s := start(t, nil)
	owner, ada := s.user("owner"), s.user("ada")
	setRole(s, owner, "owner")
	dummy, deluxe, third := newAlbum(s, "Portishead", "Dummy"), newAlbum(s, "Portishead", "Dummy Deluxe"), newAlbum(s, "Portishead", "Third")
	live, roads := newTrack(s, "Portishead", "Roads Live"), newTrack(s, "Portishead", "Roads")
	s.want(204, setPins(s, ada, []object{{"id": deluxe, "note": "first"}, {"id": third}, {"id": dummy}}, object{"id": live, "note": "mine"}))
	s.want(204, setPins(s, owner, []object{{"id": deluxe}}, nil))

	s.want(200, s.json(http.MethodPost, adminItem("albums", deluxe)+"/merge", owner.token, object{"into": dummy}))
	s.want(200, s.json(http.MethodPost, adminItem("tracks", live)+"/merge", owner.token, object{"into": roads}))
	equal(t, "Dummy, Third", pinnedTitles(s, "ada"))
	equalPtr(t, "first", pinsOf(s, "ada").Albums[0].Note)
	equal(t, "Roads", pinsOf(s, "ada").Track.Title)
	equalPtr(t, "mine", pinsOf(s, "ada").Track.Note)
	equal(t, "Dummy", pinnedTitles(s, "owner"))

	// An own correction changes the own profile only.
	playOnce(s, ada, "Portishead", "Hunter", "Third", 1_600_000_000)
	s.want(204, setPins(s, owner, []object{{"id": third}}, nil))
	s.want(201, s.json(http.MethodPost, "/v1/me/corrections", ada.token, object{"kind": "albums", "from": object{"artist": "Portishead", "title": "Third"}, "to": object{"artist": "Portishead", "title": "3"}}))
	equal(t, "Dummy, 3", pinnedTitles(s, "ada"))
	equal(t, "Third", pinnedTitles(s, "owner"))
}

func TestPinsAreHiddenWithTheirUserExportedAndRemovedByModerators(t *testing.T) {
	s := start(t, nil)
	mod, ada := s.user("mod"), s.user("ada")
	setRole(s, mod, "moderator")
	s.want(204, setPins(s, ada, []object{{"id": newAlbum(s, "Portishead", "Dummy"), "note": "buy this"}}, object{"id": newTrack(s, "Portishead", "Roads")}))

	exported := s.json(http.MethodGet, "/v1/me/export", ada.token, nil).body
	equal(t, 1+2, strings.Count(exported, "\n"))
	contains(t, exported, `"buy this"`)
	result := parse[struct {
		Total   int32 `json:"total"`
		Ignored int32 `json:"ignored"`
	}](t, s.request(http.MethodPost, "/v1/me/imports", exported+`{"artist":"A","title":"T","listened_at":1700000000}`+"\n", "Authorization: Bearer "+ada.token))
	equal(t, 1, result.Total)
	equal(t, 0, result.Ignored)

	setPrivate(s, ada, true)
	s.want(404, s.json(http.MethodGet, "/v1/users/ada/pins", mod.token, nil))
	s.want(200, s.json(http.MethodGet, "/v1/users/ada/pins", ada.token, nil))
	setPrivate(s, ada, false)

	s.want(403, s.json(http.MethodDelete, "/v1/admin/users/ada/pins", ada.token, nil))
	s.want(204, s.json(http.MethodDelete, "/v1/admin/users/ada/pins", mod.token, nil))
	equal(t, "", pinnedTitles(s, "ada"))
	s.Expect(1, "select count(*) from admin_log where action = 'user.pins'")
}
