package tests

import (
	"encoding/base64"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/fmtracker/femme/internal/apptest"
	"github.com/fmtracker/femme/internal/auth"
	"github.com/fmtracker/femme/internal/config"
	"github.com/fmtracker/femme/internal/enrich"
)

type route struct{ method, path string }

func setRole(s *server, u user, role string) {
	s.t.Helper()
	s.Exec("update users set role = $2 where id = $1", u.id, role)
}

func playOnce(s *server, u user, artist, title, album string, at int64) {
	s.t.Helper()
	s.want(200, s.json(http.MethodPost, "/v1/scrobbles", u.token, object{"scrobbles": []object{{"artist": artist, "title": title, "album": album, "listened_at": at}}}))
}

func parseID(t *testing.T, r response) int64 {
	t.Helper()
	return parse[struct {
		ID int64 `json:"id"`
	}](t, r).ID
}

const (
	trackNamed  = "select id from tracks where title = $1"
	albumNamed  = "select id from albums where title = $1"
	artistNamed = "select id from artists where name = $1"
)

// adminItem is the path of an artist, album or track, as in adminItem("tracks", 5).
func adminItem(kind string, id int64) string { return fmt.Sprintf("/v1/admin/%s/%d", kind, id) }

func TestModeratorsHandleContentAndSuspensionsAndNothingThatIsForOwners(t *testing.T) {
	s := start(t, nil)
	owner, mod, other := s.user("owner"), s.user("mod"), s.user("other")
	s.user("ada")
	setRole(s, owner, "owner")
	setRole(s, mod, "moderator")

	for _, r := range []route{
		{"GET", "/v1/admin/admins"},
		{"PUT", "/v1/admin/admins/mod"},
		{"DELETE", "/v1/admin/admins/owner"},
		{"GET", "/v1/admin/settings"},
		{"PATCH", "/v1/admin/settings"},
		{"GET", "/v1/admin/log"},
		{"PATCH", "/v1/admin/users/ada"},
		{"DELETE", "/v1/admin/users/ada"},
		{"POST", "/v1/admin/users/ada/sign-out"},
		{"POST", "/v1/admin/users/ada/reset"},
		{"GET", "/v1/admin/artists/1"},
		{"GET", "/v1/admin/albums/1"},
		{"GET", "/v1/admin/tracks/1"},
		{"PATCH", "/v1/admin/artists/1"},
		{"PATCH", "/v1/admin/albums/1"},
		{"PATCH", "/v1/admin/tracks/1"},
		{"POST", "/v1/admin/artists/1/merge"},
		{"POST", "/v1/admin/albums/1/merge"},
		{"POST", "/v1/admin/tracks/1/merge"},
		{"POST", "/v1/admin/artists/1/split"},
		{"POST", "/v1/admin/artists/1/lookup"},
		{"POST", "/v1/admin/tracks/1/lookup"},
		{"PUT", "/v1/admin/artists/1/picture"},
		{"DELETE", "/v1/admin/artists/1/picture"},
		{"PUT", "/v1/admin/albums/1/picture"},
		{"DELETE", "/v1/admin/albums/1/picture"},
		{"GET", "/v1/admin/artists/1/picture/sources"},
		{"POST", "/v1/admin/artists/1/picture/sources"},
		{"GET", "/v1/admin/albums/1/picture/sources"},
		{"POST", "/v1/admin/albums/1/picture/sources"},
		{"POST", "/v1/admin/art/refetch"},
	} {
		s.want(403, s.json(r.method, r.path, mod.token, nil))
		s.want(403, s.json(r.method, r.path, other.token, nil))
		s.want(401, s.json(r.method, r.path, "", nil))
	}
	for _, path := range []string{"/v1/admin/overview", "/v1/admin/users", "/v1/admin/users/ada", "/v1/admin/shouts", "/v1/admin/playlists", "/v1/admin/apps"} {
		for _, admin := range []user{owner, mod} {
			s.want(200, s.json(http.MethodGet, path, admin.token, nil))
		}
		s.want(403, s.json(http.MethodGet, path, other.token, nil))
		s.want(401, s.json(http.MethodGet, path, "", nil))
	}
	for _, r := range []route{
		{"DELETE", "/v1/admin/shouts/1"},
		{"PATCH", "/v1/admin/playlists/1"},
		{"DELETE", "/v1/admin/playlists/1"},
		{"DELETE", "/v1/admin/apps/1"},
		{"PUT", "/v1/admin/users/ada/suspension"},
		{"DELETE", "/v1/admin/users/ada/avatar"},
	} {
		s.want(403, s.json(r.method, r.path, other.token, nil))
	}

	// Not against those above or beside them, or themselves.
	s.want(403, s.json(http.MethodPut, "/v1/admin/users/owner/suspension", mod.token, object{"reason": ""}))
	s.want(403, s.json(http.MethodDelete, "/v1/admin/users/owner/avatar", mod.token, nil))
	s.want(409, s.json(http.MethodPut, "/v1/admin/users/mod/suspension", mod.token, object{"reason": ""}))
	s.Expect(0, "select count(*) from users where suspended_at is not null")
}

func TestASuspendedAccountIsGoneForEveryoneAndComesBackAsItWas(t *testing.T) {
	s := start(t, nil)
	mod, ada, bob := s.user("mod"), s.user("ada"), s.user("bob")
	setRole(s, mod, "moderator")
	player := s.newToken(ada.id, auth.TokenAPI)
	s.want(200, s.json(http.MethodPatch, "/v1/me", bob.token, object{"is_private": true}))

	for _, name := range []string{"ada", "bob"} {
		s.want(204, s.json(http.MethodPut, "/v1/admin/users/"+name+"/suspension", mod.token, object{"reason": "spam"}))
	}
	// Again changes only the reason, and not what the account was before.
	s.want(204, s.json(http.MethodPut, "/v1/admin/users/ada/suspension", mod.token, object{"reason": "more spam"}))
	for _, token := range []string{ada.token, player} {
		s.want(401, s.json(http.MethodGet, "/v1/me", token, nil))
	}
	s.want(401, s.json(http.MethodPost, "/v1/scrobbles", player, object{"scrobbles": []object{{"artist": "A", "title": "T", "listened_at": 1_700_000_000}}}))
	s.want(404, s.json(http.MethodGet, "/v1/users/ada", mod.token, nil))
	row := parse[struct {
		SuspendedReason *string `json:"suspended_reason" femme:"required"`
		IsPrivate       bool    `json:"is_private"`
	}](t, s.json(http.MethodGet, "/v1/admin/users/ada", mod.token, nil))
	equalPtr(t, "more spam", row.SuspendedReason)
	equal(t, false, row.IsPrivate)

	for _, name := range []string{"ada", "bob"} {
		s.want(204, s.json(http.MethodDelete, "/v1/admin/users/"+name+"/suspension", mod.token, nil))
	}
	for _, token := range []string{ada.token, player, bob.token} {
		s.want(200, s.json(http.MethodGet, "/v1/me", token, nil))
	}
	s.want(200, s.json(http.MethodGet, "/v1/users/ada", "", nil))
	s.want(404, s.json(http.MethodGet, "/v1/users/bob", "", nil))
}

func TestSomeoneSuspendedLearnsWhyWithTheRightPasswordOnlyAndGetsNoSession(t *testing.T) {
	s := start(t, nil)
	register(s, "ada")
	mod := s.user("mod")
	setRole(s, mod, "moderator")
	s.want(204, s.json(http.MethodPut, "/v1/admin/users/ada/suspension", mod.token, object{"reason": "spam"}))
	contains(t, s.want(403, login(s, "ada", password)).body, "this account is suspended: spam")
	equal(t, false, strings.Contains(s.want(401, login(s, "ada", "wrong horse")).body, "suspended"))
}

func TestAResetLinkSetsAPasswordOnceForADayAndEndsAllAccess(t *testing.T) {
	s := start(t, nil)
	owner := s.user("owner")
	setRole(s, owner, "owner")
	s.want(201, s.json(http.MethodPost, "/v1/auth/register", "", object{"username": "ada", "password": "old password"}))
	player := s.newToken(s.Count("select id from users where username = 'ada'"), auth.TokenAPI)
	link := func() string {
		t.Helper()
		return parse[struct {
			Token string `json:"token"`
		}](t, s.want(201, s.json(http.MethodPost, "/v1/admin/users/ada/reset", owner.token, nil))).Token
	}
	first, second := link(), link()

	reset := func(status int, token, secret string) {
		t.Helper()
		s.want(status, s.json(http.MethodPost, "/v1/auth/reset", "", object{"token": token, "new_password": secret}))
	}
	reset(404, first, "new password")
	reset(400, second, "short")
	s.Exec("update password_resets set expires_at = now() - interval '1 second'")
	reset(404, second, "new password")
	s.Exec("update password_resets set expires_at = now() + interval '1 minute'")
	reset(204, second, "new password")
	reset(404, second, "third password")
	s.want(401, s.json(http.MethodGet, "/v1/me", player, nil))
	s.want(401, login(s, "ada", "old password"))
	s.want(200, login(s, "ada", "new password"))
}

func TestAdminsSeeHowMuchAPrivateUserHasAndNothingOfWhatItIs(t *testing.T) {
	s := start(t, nil)
	owner, ada := s.user("owner"), s.user("ada")
	setRole(s, owner, "owner")
	playOnce(s, ada, "Secret Artist", "Secret Track", "Secret Album", 1_700_000_000)
	s.want(201, s.json(http.MethodPost, "/v1/users/owner/shouts", ada.token, object{"body": "secret shout"}))
	s.want(201, s.json(http.MethodPost, "/v1/me/playlists", ada.token, object{"title": "secret playlist"}))
	lists := []string{"/v1/admin/shouts", "/v1/admin/playlists", "/v1/admin/users/ada"}
	contains(t, s.json(http.MethodGet, lists[0], owner.token, nil).body, "secret shout")
	shout := s.Count("select id from shouts")

	s.want(200, s.json(http.MethodPatch, "/v1/me", ada.token, object{"is_private": true}))
	for _, path := range lists {
		body := s.want(200, s.json(http.MethodGet, path, owner.token, nil)).body
		equal(t, false, strings.Contains(strings.ToLower(body), "secret"))
	}
	s.want(404, s.json(http.MethodDelete, fmt.Sprintf("/v1/admin/shouts/%d", shout), owner.token, nil))
	type counts struct {
		IsPrivate bool  `json:"is_private"`
		Plays     int64 `json:"plays"`
		Shouts    int64 `json:"shouts"`
		Playlists int64 `json:"playlists"`
	}
	equal(t, counts{IsPrivate: true, Plays: 1, Shouts: 1, Playlists: 1}, parse[counts](t, s.json(http.MethodGet, "/v1/admin/users/ada", owner.token, nil)))
	s.want(404, s.json(http.MethodGet, "/v1/users/ada", owner.token, nil))
	// Nor through the numbers of what was played.
	for _, path := range []string{
		adminItem("artists", s.Count(artistNamed, "Secret Artist")),
		adminItem("albums", s.Count(albumNamed, "Secret Album")),
		adminItem("tracks", s.Count(trackNamed, "Secret Track")),
	} {
		equal(t, 0, parse[struct {
			Plays int64 `json:"plays"`
		}](t, s.json(http.MethodGet, path, owner.token, nil)).Plays)
	}
}

func TestSettingsHoldAtOnceWithinTheirBoundsAllOrNone(t *testing.T) {
	s := start(t, nil)
	owner := s.user("owner")
	setRole(s, owner, "owner")
	change := func(status int, changes object) {
		t.Helper()
		s.want(status, s.json(http.MethodPatch, "/v1/admin/settings", owner.token, object{"changes": changes}))
	}
	type site struct {
		Name   string `json:"name"`
		Banner *struct {
			Text string  `json:"text"`
			Link *string `json:"link" femme:"required"`
		} `json:"banner" femme:"required"`
		Features struct {
			SignUps bool `json:"sign_ups"`
			Shouts  bool `json:"shouts"`
		} `json:"features"`
		Limits struct {
			ShoutLength int64 `json:"shout_length"`
		} `json:"limits"`
	}
	change(204, object{"shout_length": 5, "sign_ups": false, "site_name": " My site ", "banner_text": "Down on Sunday", "banner_link": "/charts"})
	s.want(400, s.json(http.MethodPost, "/v1/users/owner/shouts", owner.token, object{"body": "123456"}))
	s.want(201, s.json(http.MethodPost, "/v1/users/owner/shouts", owner.token, object{"body": "12345"}))
	s.want(403, s.json(http.MethodPost, "/v1/auth/register", "", object{"username": "ada", "password": "a password"}))
	changed := parse[site](t, s.json(http.MethodGet, "/v1/site", "", nil))
	equal(t, "My site", changed.Name)
	equalPtr(t, "/charts", changed.Banner.Link)
	equal(t, false, changed.Features.SignUps)
	equal(t, true, changed.Features.Shouts)
	equal(t, 5, changed.Limits.ShoutLength)

	change(400, object{"shout_length": 50, "following": -1})
	change(400, object{"shout_length": 0})
	change(400, object{"shout_length": "50"})
	change(400, object{"site_name": ""})
	change(400, object{"banner_link": "javascript:alert(1)"})
	change(400, object{"database_url": "x"})
	change(400, object{"nothing": nil})
	equal(t, 5, s.Values().ShoutLength)

	change(204, object{"shout_length": nil, "sign_ups": nil, "site_name": nil, "banner_text": ""})
	back := parse[site](t, s.json(http.MethodGet, "/v1/site", "", nil))
	equal(t, "fmtracker", back.Name)
	equal(t, nil, back.Banner)
	equal(t, 1000, back.Limits.ShoutLength)
	s.want(201, s.json(http.MethodPost, "/v1/auth/register", "", object{"username": "ada", "password": "a password"}))
}

func TestWhatIsTurnedOffTakesNothingNewAndWhatIsThereStays(t *testing.T) {
	s := start(t, nil)
	owner := s.user("owner")
	setRole(s, owner, "owner")
	made := parseID(t, s.json(http.MethodPost, "/v1/me/playlists", owner.token, object{"title": "Mine"}))
	s.want(204, s.json(http.MethodPatch, "/v1/admin/settings", owner.token, object{"changes": object{"shouts": false, "playlists": false, "imports": false, "pictures": false, "apps": false}}))
	s.want(403, s.json(http.MethodPost, "/v1/users/owner/shouts", owner.token, object{"body": "hi"}))
	s.want(403, s.json(http.MethodPost, "/v1/me/playlists", owner.token, object{"title": "More"}))
	s.want(403, s.json(http.MethodPost, "/v1/me/imports", owner.token, object{"x": 1}))
	s.want(403, s.json(http.MethodPut, "/v1/me/avatar", owner.token, object{"x": 1}))
	s.want(403, s.json(http.MethodPost, "/v1/me/apps", owner.token, object{"name": "App", "redirect_uris": []string{}}))
	s.want(200, s.json(http.MethodGet, fmt.Sprintf("/v1/playlists/%d", made), "", nil))
}

func TestARenamedOrMergedTrackKeepsItsPlaysAndItsOldNameLeadsToIt(t *testing.T) {
	s := start(t, nil)
	owner, ada := s.user("owner"), s.user("ada")
	setRole(s, owner, "owner")
	playOnce(s, ada, "Burial", "Arcangel", "Untrue", 1_700_000_000)
	playOnce(s, ada, "Burial", "Near Dark", "Untruee", 1_700_001_000)
	playOnce(s, ada, "Portishead", "Roads", "Dummy", 1_700_002_000)
	track := s.Count(trackNamed, "Arcangel")
	path := adminItem("tracks", track)
	s.want(409, s.json(http.MethodPatch, path, owner.token, object{"title": "Near Dark"}))
	s.want(400, s.json(http.MethodPatch, path, owner.token, object{"release_year": 99}))
	equal(t, track, parseID(t, s.json(http.MethodPatch, path, owner.token, object{"title": "Archangel", "release_year": 2007, "genres": []string{"Dubstep", "ambient"}})))
	playOnce(s, ada, "Burial", "ARCANGEL", "Untrue", 1_700_003_000)
	shown := parse[struct {
		Title       string   `json:"title"`
		ReleaseYear *int32   `json:"release_year" femme:"required"`
		Genres      []string `json:"genres"`
		Fixed       bool     `json:"fixed"`
		Plays       int64    `json:"plays"`
		OtherNames  []struct {
			Name string `json:"name"`
		} `json:"other_names"`
	}](t, s.json(http.MethodGet, path, owner.token, nil))
	equal(t, "Archangel", shown.Title)
	equalPtr(t, 2007, shown.ReleaseYear)
	equal(t, "dubstep", shown.Genres[0])
	equal(t, true, shown.Fixed)
	equal(t, 2, shown.Plays)
	equal(t, "Arcangel", shown.OtherNames[0].Name)

	// An album, into another one. Then a play under the wrong name finds the right one.
	wrong, right := s.Count(albumNamed, "Untruee"), s.Count(albumNamed, "Untrue")
	merge := adminItem("albums", wrong) + "/merge"
	s.want(409, s.json(http.MethodPost, merge, owner.token, object{"into": s.Count(albumNamed, "Dummy")}))
	s.want(409, s.json(http.MethodPost, merge, owner.token, object{"into": wrong}))
	s.want(404, s.json(http.MethodPost, merge, owner.token, object{"into": 999_999}))
	s.want(200, s.json(http.MethodPost, merge, owner.token, object{"into": right}))
	playOnce(s, ada, "Burial", "Etched Headplate", "Untruee", 1_700_004_000)
	s.Expect(2, "select count(*) from albums")
	s.Expect(4, "select count(*) from scrobbles s join albums a on a.id = s.album_id where a.title = 'Untrue'")

	// And a track that is loved, with a play at the same second as the one it goes into.
	playOnce(s, ada, "Burial", "Near Darkk", "Untrue", 1_700_001_000)
	twice, near := s.Count(trackNamed, "Near Darkk"), s.Count(trackNamed, "Near Dark")
	s.want(204, s.json(http.MethodPut, fmt.Sprintf("/v1/me/loves/tracks/%d", twice), ada.token, nil))
	equal(t, near, parseID(t, s.json(http.MethodPost, adminItem("tracks", twice)+"/merge", owner.token, object{"into": near})))
	s.Expect(1, "select count(*) from scrobbles s join tracks x on x.id = s.track_id where x.title = 'Near Dark'")
	s.Expect(1, "select count(*) from loves l join tracks x on x.id = l.item_id where l.kind = 'tracks' and x.title = 'Near Dark'")
	s.Expect(0, "select count(*) from tracks where title = 'Near Darkk'")
}

func TestARenamedArtistTakesEverythingAlongAndOtherNamesSplitOffAgain(t *testing.T) {
	s := start(t, nil)
	owner, ada := s.user("owner"), s.user("ada")
	setRole(s, owner, "owner")
	playOnce(s, ada, "Bjork", "Joga", "Homogenic", 1_700_000_000)
	playOnce(s, ada, "Burial", "Archangel", "Untrue", 1_700_001_000)
	old := s.Count(artistNamed, "Bjork")
	s.want(409, s.json(http.MethodPatch, adminItem("artists", old), owner.token, object{"name": "burial"}))
	renamed := parseID(t, s.want(200, s.json(http.MethodPatch, adminItem("artists", old), owner.token, object{"name": "Björk", "country": "IS", "genres": []string{"art pop"}})))
	playOnce(s, ada, "Bjork", "Hunter", "Homogenic", 1_700_002_000)
	type artist struct {
		ID         int64    `json:"id"`
		Name       string   `json:"name"`
		Country    *string  `json:"country" femme:"required"`
		Genres     []string `json:"genres"`
		Plays      int64    `json:"plays"`
		OtherNames []struct {
			ID   int64  `json:"id"`
			Name string `json:"name"`
		} `json:"other_names"`
	}
	show := func(id int64) artist {
		t.Helper()
		return parse[artist](t, s.json(http.MethodGet, adminItem("artists", id), owner.token, nil))
	}
	shown := show(old)
	equal(t, renamed, shown.ID)
	equal(t, "Björk", shown.Name)
	equalPtr(t, "IS", shown.Country)
	equal(t, "art pop", shown.Genres[0])
	equal(t, 2, shown.Plays)
	equal(t, old, shown.OtherNames[0].ID)
	// The track had no genres of its own.
	s.Expect(1, "select count(*) from track_genres tg join tracks t on t.id = tg.track_id where t.title = 'Joga'")

	burial := s.Count(artistNamed, "Burial")
	equal(t, renamed, parseID(t, s.json(http.MethodPost, adminItem("artists", burial)+"/merge", owner.token, object{"into": renamed})))
	equal(t, 3, show(renamed).Plays)
	s.want(204, s.json(http.MethodPost, adminItem("artists", burial)+"/split", owner.token, nil))
	s.want(404, s.json(http.MethodPost, adminItem("artists", burial)+"/split", owner.token, nil))
	equal(t, 1, show(burial).Plays)
}

func TestACorrectionToAnOldTitleLeadsToWhatAnOwnerMadeOfIt(t *testing.T) {
	s := start(t, nil)
	owner, ada := s.user("owner"), s.user("ada")
	setRole(s, owner, "owner")
	playOnce(s, ada, "Burial", "Arcangel", "Untrue", 1_700_000_000)
	playOnce(s, ada, "Burial", "Arcangl", "Untrue", 1_700_001_000)
	s.want(200, s.json(http.MethodPatch, adminItem("tracks", s.Count(trackNamed, "Arcangel")), owner.token, object{"title": "Archangel"}))
	for _, from := range []string{"Arcangl", "Archangel"} {
		s.want(201, s.json(http.MethodPost, "/v1/me/corrections", ada.token, object{
			"kind": "tracks", "from": object{"artist": "Burial", "title": from}, "to": object{"artist": "Burial", "title": "Arcangel"},
		}))
	}
	playOnce(s, ada, "Burial", "Arcangel", "Untrue", 1_700_002_000)
	s.Expect(0, "select count(*) from tracks where title = 'Arcangel'")
	s.Expect(3, "select count(*) from scrobbles s join tracks x on x.id = s.track_id where x.title = 'Archangel'")
}

func TestAnArtistGoesBackToAnOldNameAndASplitFindsTitlesThatChangedSince(t *testing.T) {
	s := start(t, nil)
	owner, ada := s.user("owner"), s.user("ada")
	setRole(s, owner, "owner")
	playOnce(s, ada, "Burial", "Archangel", "Untrue", 1_700_000_000)
	first := s.Count(artistNamed, "Burial")
	second := parseID(t, s.json(http.MethodPatch, adminItem("artists", first), owner.token, object{"name": "Buriall", "country": "GB"}))
	playOnce(s, ada, "Buriall", "Near Dark", "Untrue", 1_700_001_000)
	equal(t, first, parseID(t, s.json(http.MethodPatch, adminItem("artists", second), owner.token, object{"name": "Burial"})))
	type artist struct {
		Name    string  `json:"name"`
		Country *string `json:"country" femme:"required"`
		Plays   int64   `json:"plays"`
	}
	shown := parse[artist](t, s.json(http.MethodGet, adminItem("artists", second), owner.token, nil))
	equal(t, "Burial", shown.Name)
	equalPtr(t, "GB", shown.Country)
	equal(t, 2, shown.Plays)

	playOnce(s, ada, "Bjork", "Joga", "Homogenic", 1_700_002_000)
	playOnce(s, ada, "Björk", "Hunter", "Homogenic", 1_700_003_000)
	bjork := s.Count(artistNamed, "Bjork")
	s.want(200, s.json(http.MethodPost, adminItem("artists", bjork)+"/merge", owner.token, object{"into": s.Count(artistNamed, "Björk")}))
	s.want(200, s.json(http.MethodPatch, adminItem("tracks", s.Count(trackNamed, "Joga")), owner.token, object{"title": "Jóga"}))
	s.want(204, s.json(http.MethodPost, adminItem("artists", bjork)+"/split", owner.token, nil))
	equal(t, 1, parse[artist](t, s.json(http.MethodGet, adminItem("artists", bjork), owner.token, nil)).Plays)
	// Without an id of MusicBrainz it waits for a track to give it one.
	s.Expect(0, "select count(*) from artists where enrich_state = 'pending' and mbid is null")
}

func TestALookupOfAnotherNameLeavesAnArtistAloneThatAnOwnerHasSet(t *testing.T) {
	const mbid = "b10bbbfc-cf9e-42e0-be17-e2c3e1d2600d"
	upstream := apptest.StartUpstream(t, apptest.Route{
		Match: "/ws/2/artist/",
		Body:  `{"id":"` + mbid + `","name":"The Beatles","country":"GB","aliases":[{"name":"Beatles"},{"name":"Beatles, The"}],"genres":[{"name":"rock","count":9}]}`,
	})
	s := start(t, func(c *config.Config) { c.MBPublicURL = upstream.URL })
	owner := s.user("owner")
	setRole(s, owner, "owner")
	for i, name := range []string{"The Beatles", "Beatles", "Beatles, The"} {
		playOnce(s, owner, name, "Help", "Help", 1_700_000_000+int64(i)*1000)
	}
	for _, one := range [][2]string{{"The Beatles", "beat"}, {"Beatles, The", "mersey"}} {
		s.want(200, s.json(http.MethodPatch, adminItem("artists", s.Count(artistNamed, one[0])), owner.token, object{"mbid": mbid, "country": "SE", "genres": []string{one[1]}}))
	}
	s.Exec("update tracks set enrich_state = 'done'")
	s.Exec("update artists set mbid = $1, enrich_state = 'pending', enrich_after = now() where name = 'Beatles'", mbid)
	enricher := enrich.New(s.App.App)
	for range 10 {
		if _, err := enricher.Tick(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	// The one nobody set became another name of the right one. The two that were set are as they were.
	s.Expect(1, "select count(*) from artists where redirect_id is not null")
	s.Expect(2, "select count(*) from artists where redirect_id is null and country = 'SE' and enrich_state = 'fixed'")
	s.Expect(0, "select count(*) from artist_genres ag join genres g on g.id = ag.genre_id where g.name = 'rock'")
}

func TestASiteIsNeverWithoutAnOwnerWhoCanAct(t *testing.T) {
	s := start(t, nil)
	ada, bob := register(s, "ada").Token, register(s, "bob").Token
	s.Exec("update users set role = 'owner'")
	s.want(204, s.json(http.MethodPut, "/v1/admin/users/bob/suspension", ada, object{"reason": ""}))
	s.want(409, s.json(http.MethodDelete, "/v1/admin/admins/ada", ada, nil))
	s.want(409, s.json(http.MethodDelete, "/v1/me", ada, object{"password": password}))
	// One who is suspended can lose the role all the same.
	s.want(204, s.json(http.MethodDelete, "/v1/admin/admins/bob", ada, nil))
	s.want(204, s.json(http.MethodDelete, "/v1/admin/users/bob/suspension", ada, nil))
	s.want(204, s.json(http.MethodDelete, "/v1/me", bob, object{"password": password}))
	s.Expect(1, "select count(*) from users")
}

func TestAPictureAnOwnerSetsShowsInPlaceOfTheFoundOne(t *testing.T) {
	s := start(t, nil)
	owner := s.user("owner")
	setRole(s, owner, "owner")
	playOnce(s, owner, "Burial", "Archangel", "Untrue", 1_700_000_000)
	album := s.Count(albumNamed, "Untrue")
	picture := adminItem("albums", album) + "/picture"
	shown := fmt.Sprintf("/v1/art/albums/%d", album)
	bearer := "Authorization: Bearer " + owner.token
	const png = "\x89PNG\r\n\x1a\n-pixels"
	s.want(400, s.request(http.MethodPut, picture, "no image", bearer))
	s.want(204, s.request(http.MethodPut, picture, png, bearer))
	equal(t, png, s.request(http.MethodGet, shown, "").body)
	s.want(204, s.request(http.MethodDelete, picture, "", bearer))
	equal(t, "placeholder", s.request(http.MethodGet, shown, "").header("X-Art-Source"))
}

type foundPictures struct {
	Items []struct {
		Source string `json:"source"`
		Type   string `json:"type"`
		Image  string `json:"image"`
	} `json:"items"`
}

func TestAnOwnerSeesWhatEachSourceHasAndTakesTheRightCover(t *testing.T) {
	large := pngPixels + strings.Repeat("x", 1024*1024)
	deezer := apptest.StartUpstream(t,
		apptest.Route{Match: "/search/album", Body: `{"data":[{"title":"Untrue","artist":{"name":"Burial"},"cover_medium":"{url}/wrong","cover_xl":"{url}/wrong"}]}`},
		apptest.Route{Match: "/search/artist", Body: `{"data":[{"name":"Burial","picture_medium":"{url}/artist","picture_xl":"{url}/artist"}]}`},
		apptest.Route{Match: "/wrong", Body: webpPixels, ContentType: "image/webp"},
		apptest.Route{Match: "/artist", Body: webpPixels, ContentType: "image/webp"},
	)
	archive := apptest.StartUpstream(t,
		apptest.Route{Match: "/release-group/" + releaseGroup + "/front-500", Body: pngPixels, ContentType: "image/png"},
		apptest.Route{Match: "/release-group/" + releaseGroup + "/front-1200", Body: large, ContentType: "image/png"},
	)
	s := start(t, func(c *config.Config) { c.DeezerURL, c.CAAURL = deezer.URL, archive.URL })
	owner := s.user("owner")
	setRole(s, owner, "owner")
	playOnce(s, owner, "Burial", "Archangel", "Untrue", 1_700_000_000)
	s.Exec("update albums set mbid = $1", releaseGroup)
	album, artist := s.Count(albumNamed, "Untrue"), s.Count(artistNamed, "Burial")
	shown := fmt.Sprintf("/v1/art/albums/%d", album)
	equal(t, "deezer", s.art(shown).header("X-Art-Source"))

	sources := adminItem("albums", album) + "/picture/sources"
	found := parse[foundPictures](t, s.want(200, s.json(http.MethodGet, sources, owner.token, nil)))
	equal(t, 2, len(found.Items))
	equal(t, "deezer", found.Items[0].Source)
	equal(t, base64.StdEncoding.EncodeToString([]byte(webpPixels)), found.Items[0].Image)
	equal(t, "coverartarchive", found.Items[1].Source)
	equal(t, "image/png", found.Items[1].Type)
	// Looking changes nothing.
	equal(t, webpPixels, s.art(shown).body)

	// The large one is over the limit, so the medium one is set.
	s.want(204, s.json(http.MethodPost, sources, owner.token, object{"source": "coverartarchive"}))
	equal(t, "admin", s.art(shown).header("X-Art-Source"))
	equal(t, pngPixels, s.art(shown).body)

	s.want(400, s.json(http.MethodPost, sources, owner.token, object{}))
	s.want(404, s.json(http.MethodPost, sources, owner.token, object{"source": "spotify"}))
	equal(t, pngPixels, s.art(shown).body)
	s.want(404, s.json(http.MethodGet, adminItem("albums", 999_999)+"/picture/sources", owner.token, nil))
	s.want(404, s.json(http.MethodGet, adminItem("artists", 999_999)+"/picture/sources", owner.token, nil))

	ofArtist := adminItem("artists", artist) + "/picture/sources"
	equal(t, 1, len(parse[foundPictures](t, s.json(http.MethodGet, ofArtist, owner.token, nil)).Items))
	s.want(204, s.json(http.MethodPost, ofArtist, owner.token, object{"source": "deezer"}))
	equal(t, "admin", s.art(fmt.Sprintf("/v1/art/artists/%d", artist)).header("X-Art-Source"))
}

func TestAllCoversAreAskedForAgainButThoseAnOwnerSet(t *testing.T) {
	deezer := apptest.StartUpstream(t,
		apptest.Route{Match: "/search/album", Body: `{"data":[{"title":"Untrue","artist":{"name":"Burial"},"cover_medium":"{url}/cover"}]}`},
		apptest.Route{Match: "/cover", Body: webpPixels, ContentType: "image/webp", Times: 1},
		apptest.Route{Match: "/cover", Body: pngPixels, ContentType: "image/png"},
	)
	s := start(t, func(c *config.Config) { c.DeezerURL = deezer.URL })
	owner := s.user("owner")
	setRole(s, owner, "owner")
	playOnce(s, owner, "Burial", "Archangel", "Untrue", 1_700_000_000)
	album := s.Count(albumNamed, "Untrue")
	shown := fmt.Sprintf("/v1/art/albums/%d", album)
	for range 2 {
		equal(t, webpPixels, s.art(shown).body)
	}
	s.want(204, s.json(http.MethodPost, "/v1/admin/art/refetch", owner.token, nil))
	equal(t, pngPixels, s.art(shown).body)

	s.want(204, s.request(http.MethodPut, adminItem("albums", album)+"/picture", jpegPixels, "Authorization: Bearer "+owner.token))
	s.want(204, s.json(http.MethodPost, "/v1/admin/art/refetch", owner.token, nil))
	equal(t, jpegPixels, s.art(shown).body)
	s.Expect(2, "select count(*) from admin_log where action = 'art.refetch' and target = 'all covers'")
}

func TestATrackLeadsToTheAlbumsWhoseCoverItShows(t *testing.T) {
	s := start(t, nil)
	owner, hidden := s.user("owner"), s.user("hidden")
	setRole(s, owner, "owner")
	playOnce(s, owner, "Burial", "Archangel", "Tunes", 1_700_000_000)
	playOnce(s, owner, "Burial", "Archangel", "Untrue", 1_700_001_000)
	playOnce(s, owner, "Burial", "Archangel", "Untrue", 1_700_002_000)
	playOnce(s, hidden, "Burial", "Archangel", "Secret", 1_700_003_000)
	s.Exec("update users set is_private = true where username = 'hidden'")
	track := parse[struct {
		Albums []struct {
			ID    int64  `json:"id"`
			Title string `json:"title"`
		} `json:"albums"`
	}](t, s.json(http.MethodGet, adminItem("tracks", s.Count(trackNamed, "Archangel")), owner.token, nil))
	equal(t, 2, len(track.Albums))
	equal(t, "Untrue", track.Albums[0].Title)
	equal(t, s.Count(albumNamed, "Untrue"), track.Albums[0].ID)
	equal(t, "Tunes", track.Albums[1].Title)
}

func TestAccountsAndContentAreChangedAndRemovedAndTheLogTellsWhoDidIt(t *testing.T) {
	s := start(t, nil)
	owner, mod, ada := s.user("owner"), s.user("mod"), s.user("ada")
	setRole(s, owner, "owner")
	setRole(s, mod, "moderator")
	shout := parseID(t, s.json(http.MethodPost, "/v1/users/owner/shouts", ada.token, object{"body": "buy this"}))
	playlist := parseID(t, s.json(http.MethodPost, "/v1/me/playlists", ada.token, object{"title": "Buy this"}))
	app := parseID(t, s.json(http.MethodPost, "/v1/me/apps", ada.token, object{"name": "Buyer", "redirect_uris": []string{}}))

	s.want(204, s.json(http.MethodDelete, adminItem("shouts", shout), mod.token, nil))
	s.want(204, s.json(http.MethodPatch, adminItem("playlists", playlist), mod.token, object{"title": "Playlist"}))
	s.want(204, s.json(http.MethodDelete, adminItem("playlists", playlist), mod.token, nil))
	s.want(204, s.json(http.MethodDelete, adminItem("apps", app), mod.token, nil))
	s.Expect(0, "select (select count(*) from shouts) + (select count(*) from playlists) + (select count(*) from apps)")

	s.want(400, s.json(http.MethodPatch, "/v1/admin/users/ada", owner.token, object{"country": "ZZ"}))
	s.want(409, s.json(http.MethodPatch, "/v1/admin/users/ada", owner.token, object{"username": "MOD"}))
	s.want(204, s.json(http.MethodPatch, "/v1/admin/users/ada", owner.token, object{"username": "ada2", "display_name": "Ada", "about": "", "accent": "#ff8040"}))
	me := parse[struct {
		Username    string  `json:"username"`
		DisplayName *string `json:"display_name" femme:"required"`
		Accent      *string `json:"accent" femme:"required"`
	}](t, s.json(http.MethodGet, "/v1/me", ada.token, nil))
	equal(t, "ada2", me.Username)
	equalPtr(t, "Ada", me.DisplayName)
	equalPtr(t, "#ff8040", me.Accent)
	s.want(204, s.json(http.MethodPost, "/v1/admin/users/ada2/sign-out", owner.token, nil))
	s.want(401, s.json(http.MethodGet, "/v1/me", ada.token, nil))

	for _, name := range []string{"owner", "mod"} {
		s.want(409, s.json(http.MethodDelete, "/v1/admin/users/"+name, owner.token, nil))
	}
	s.want(204, s.json(http.MethodDelete, "/v1/admin/users/ada2", owner.token, nil))
	s.want(404, s.json(http.MethodGet, "/v1/admin/users/ada2", owner.token, nil))

	type logPage struct {
		Items []struct {
			ID     int64   `json:"id"`
			Admin  string  `json:"admin"`
			Action string  `json:"action"`
			Target *string `json:"target" femme:"required"`
		} `json:"items"`
		Next *int64 `json:"next" femme:"required"`
	}
	log := parse[logPage](t, s.json(http.MethodGet, "/v1/admin/log?limit=3", owner.token, nil))
	equal(t, 3, len(log.Items))
	for i, action := range []string{"user.delete", "user.sign_out", "user.edit"} {
		equal(t, action, log.Items[i].Action)
		equal(t, "owner", log.Items[i].Admin)
		equalPtr(t, "ada2", log.Items[i].Target)
	}
	rest := parse[logPage](t, s.json(http.MethodGet, fmt.Sprintf("/v1/admin/log?before=%d", *log.Next), owner.token, nil))
	equal(t, 4, len(rest.Items))
	equal(t, nil, rest.Next)
	equal(t, "app.delete", rest.Items[0].Action)
	equal(t, "mod", rest.Items[0].Admin)
	equalPtr(t, "ada", rest.Items[3].Target)
}
