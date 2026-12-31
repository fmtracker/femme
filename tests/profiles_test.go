package tests

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/fmtracker/femme/internal/auth"
	"github.com/fmtracker/femme/internal/catalog"
	"github.com/fmtracker/femme/internal/profiles"
)

const (
	pngImage  = "\x89PNG\r\n\x1a\n-pixels"
	jpegImage = "\xff\xd8\xff-pixels"
)

type author struct {
	Username    string  `json:"username"`
	DisplayName *string `json:"display_name" femme:"required"`
	Avatar      *string `json:"avatar" femme:"required"`
}

type profile struct {
	Username    string  `json:"username"`
	DisplayName *string `json:"display_name" femme:"required"`
	Avatar      *string `json:"avatar" femme:"required"`
	Banner      *string `json:"banner" femme:"required"`
	Background  *string `json:"background" femme:"required"`
	Blur        bool    `json:"background_blur"`
}

type shout struct {
	ID     int64  `json:"id"`
	Author author `json:"author"`
	Body   string `json:"body"`
	Item   *struct {
		Kind   string `json:"kind"`
		ID     int64  `json:"id"`
		Title  string `json:"title"`
		Artist struct {
			Name string `json:"name"`
		} `json:"artist"`
	} `json:"item" femme:"required"`
	CreatedAt int64 `json:"created_at"`
}

type shoutPage struct {
	Items []shout `json:"items"`
	Next  *int64  `json:"next" femme:"required"`
}

func showProfile(s *server, name string) profile {
	s.t.Helper()
	return parse[profile](s.t, s.json(http.MethodGet, "/v1/users/"+name, "", nil))
}

func putImage(s *server, path, token, image string) response {
	s.t.Helper()
	return s.request(http.MethodPut, path, image, "Authorization: Bearer "+token)
}

func changeMe(s *server, token string, changes object) response {
	s.t.Helper()
	return s.json(http.MethodPatch, "/v1/me", token, changes)
}

func sendShout(s *server, on, token, body string) response {
	s.t.Helper()
	return s.json(http.MethodPost, "/v1/users/"+on+"/shouts", token, object{"body": body})
}

func listShouts(s *server, on, token, query string) shoutPage {
	s.t.Helper()
	return parse[shoutPage](s.t, s.json(http.MethodGet, "/v1/users/"+on+"/shouts"+query, token, nil))
}

func TestADisplayNameIsSetShownAndTakenAwayAndOtherSettingsStay(t *testing.T) {
	s := start(t, nil)
	user := s.user("ada")
	equal(t, nil, showProfile(s, "ada").DisplayName)

	s.want(200, changeMe(s, user.token, object{"display_name": "  Ada Lovelace "}))
	equalPtr(t, "Ada Lovelace", showProfile(s, "ada").DisplayName)
	found := parse[struct {
		Users []author `json:"users"`
	}](t, s.json(http.MethodGet, "/v1/users?q=ad", "", nil)).Users
	equalPtr(t, "Ada Lovelace", found[0].DisplayName)
	s.Expect(0, "select count(*) from users where is_private or username <> 'ada'")

	for _, bad := range []string{"   ", "a\u202eb", "two\nlines"} {
		s.want(400, changeMe(s, user.token, object{"display_name": bad}))
	}
	s.want(400, changeMe(s, user.token, object{"unknown": true}))
	s.want(200, changeMe(s, user.token, object{"display_name": ""}))
	equal(t, nil, showProfile(s, "ada").DisplayName)
}

func TestAboutIsKeptAsTypedForTheProfileOnly(t *testing.T) {
	s := start(t, nil)
	user := s.user("ada")
	about := func() *string {
		t.Helper()
		return parse[struct {
			About *string `json:"about" femme:"required"`
		}](t, s.json(http.MethodGet, "/v1/users/ada", "", nil)).About
	}
	s.want(200, changeMe(s, user.token, object{"about": "# Hi\r\n\n<script>alert(1)</script>\t**bold**"}))
	equalPtr(t, "# Hi\n\n<script>alert(1)</script>\t**bold**", about())
	contains(t, s.json(http.MethodGet, "/v1/me/export", user.token, nil).body, "**bold**")

	long := strings.Repeat("x", int(s.Values().AboutLength)+1)
	for _, bad := range []string{long, "nul\x00"} {
		s.want(400, changeMe(s, user.token, object{"about": bad}))
	}
	s.want(200, changeMe(s, user.token, object{"about": long[1:]}))
	s.want(200, changeMe(s, user.token, object{"about": " \n"}))
	equal(t, nil, about())
}

func TestTheAccentIsTheSitesOwnTheBannersOrAChosenColour(t *testing.T) {
	s := start(t, nil)
	user := s.user("ada")
	type look struct {
		Accent      *string `json:"accent" femme:"required"`
		BannerColor *string `json:"banner_color" femme:"required"`
	}
	change := func(changes object) look {
		t.Helper()
		return parse[look](t, s.want(200, changeMe(s, user.token, changes)))
	}
	shown := func() *string {
		t.Helper()
		return parse[struct {
			AccentColor *string `json:"accent_color" femme:"required"`
		}](t, s.json(http.MethodGet, "/v1/users/ada", "", nil)).AccentColor
	}
	equal(t, nil, shown())
	equalPtr(t, "#ffb454", change(object{"accent": "#FFB454"}).Accent)
	equalPtr(t, "#ffb454", shown())
	for _, bad := range []string{"#000000", "#ffffff", "#FFFFFF", "", "red", "#fff", "#12345g", "ffb4540", "#ffb454;"} {
		s.want(400, changeMe(s, user.token, object{"accent": bad}))
		s.want(400, changeMe(s, user.token, object{"banner_color": bad}))
	}
	s.want(400, changeMe(s, user.token, object{"banner_color": "banner"}))
	equalPtr(t, "#ffb454", shown())

	// Without a banner, or while its colour is not known, the site's own shows.
	equalPtr(t, "banner", change(object{"accent": "banner", "banner_color": "#112233"}).Accent)
	equal(t, nil, shown())
	s.want(204, putImage(s, "/v1/me/banner", user.token, pngImage))
	equal(t, nil, shown())
	equalPtr(t, "#112233", change(object{"banner_color": "#112233"}).BannerColor)
	equalPtr(t, "#112233", shown())
	// The same banner keeps its colour, and another has none yet.
	s.want(204, putImage(s, "/v1/me/banner", user.token, pngImage))
	equalPtr(t, "#112233", shown())
	s.want(204, putImage(s, "/v1/me/banner", user.token, jpegImage))
	equal(t, nil, shown())
	change(object{"banner_color": "#445566"})
	s.want(204, s.json(http.MethodDelete, "/v1/me/banner", user.token, nil))
	equal(t, nil, shown())

	// These change by themselves, so the profile names where they come from and no colour.
	from := func() *string {
		t.Helper()
		return parse[struct {
			AccentFrom *string `json:"accent_from" femme:"required"`
		}](t, s.json(http.MethodGet, "/v1/users/ada", "", nil)).AccentFrom
	}
	for _, living := range []string{"cover", "week"} {
		equal(t, nil, from())
		equalPtr(t, living, change(object{"accent": living}).Accent)
		equalPtr(t, living, from())
		equal(t, nil, shown())
		change(object{"accent": "#ffb454"})
	}

	change(object{"accent": "#010101"})
	contains(t, s.json(http.MethodGet, "/v1/me/export", user.token, nil).body, "#010101")
	equal(t, nil, change(object{"accent": "default"}).Accent)
	equal(t, nil, shown())
}

func TestACountryIsOneOfTheKnownCodesOrNone(t *testing.T) {
	s := start(t, nil)
	user := s.user("ada")
	country := func(r response) *string {
		t.Helper()
		return parse[struct {
			Country *string `json:"country" femme:"required"`
		}](t, r).Country
	}
	equal(t, nil, country(s.json(http.MethodGet, "/v1/users/ada", "", nil)))
	equalPtr(t, "SE", country(changeMe(s, user.token, object{"country": "SE"})))
	for _, bad := range []string{"se", "ZZ", "S", "SWE", "SE ", "E A"} {
		s.want(400, changeMe(s, user.token, object{"country": bad}))
	}
	equalPtr(t, "SE", country(s.json(http.MethodGet, "/v1/users/ada", "", nil)))
	contains(t, s.json(http.MethodGet, "/v1/me/export", user.token, nil).body, `"SE"`)
	equal(t, nil, country(changeMe(s, user.token, object{"country": ""})))
}

func TestEachPartOfTheWidgetChangesAloneAndTheProfileDoesNotTellThatItIsHidden(t *testing.T) {
	s := start(t, nil)
	user := s.user("ada")
	type look struct {
		Color      string  `json:"color"`
		Visualizer string  `json:"visualizer"`
		Background string  `json:"background"`
		Cover      bool    `json:"cover"`
		Client     bool    `json:"client"`
		Visibility *string `json:"visibility"`
	}
	widget := func(r response) look {
		t.Helper()
		return parse[struct {
			Widget look `json:"widget"`
		}](t, r).Widget
	}
	equal(t, look{Color: "cover", Visualizer: "bars", Background: "moving", Cover: true, Client: true},
		widget(s.json(http.MethodGet, "/v1/users/ada", "", nil)))
	s.want(200, changeMe(s, user.token, object{"widget": object{"color": "#FFB454", "background": "none", "client": false}}))
	changed := widget(changeMe(s, user.token, object{"widget": object{"visualizer": "mirror", "visibility": "me"}}))
	equalPtr(t, "me", changed.Visibility)
	changed.Visibility = nil
	equal(t, look{Color: "#ffb454", Visualizer: "mirror", Background: "none", Cover: true, Client: false}, changed)
	equal(t, nil, widget(s.json(http.MethodGet, "/v1/users/ada", "", nil)).Visibility)

	s.want(400, changeMe(s, user.token, object{"widget": object{"color": "#000000"}}))
	s.want(400, changeMe(s, user.token, object{"widget": object{"visualizer": "loud"}}))
	for _, visualizer := range profiles.Visualizer("").Names() {
		equal(t, visualizer, widget(changeMe(s, user.token, object{"widget": object{"visualizer": visualizer}})).Visualizer)
	}
	for _, color := range []string{"accent", "cover"} {
		equal(t, color, widget(changeMe(s, user.token, object{"widget": object{"color": color}})).Color)
	}
}

func TestAUsernameChangesToAFreeOneAndTheSessionTokensAndPlaysStay(t *testing.T) {
	s := start(t, nil)
	user := s.user("ada")
	s.user("grace")
	player := s.newToken(user.id, auth.TokenAPI)
	s.want(200, s.json(http.MethodPost, "/v1/scrobbles", player, object{"scrobbles": []object{{"artist": "A", "title": "T", "listened_at": 1_700_000_000}}}))

	contains(t, s.want(409, changeMe(s, user.token, object{"username": "GRACE", "display_name": "Not this"})).body, "username_taken")
	equal(t, nil, showProfile(s, "ada").DisplayName)
	s.want(400, changeMe(s, user.token, object{"username": "no spaces"}))
	s.want(403, changeMe(s, player, object{"username": "robot"}))

	s.want(200, changeMe(s, user.token, object{"username": "Countess"}))
	equal(t, "Countess", showProfile(s, "countess").Username)
	s.want(404, s.json(http.MethodGet, "/v1/users/ada", "", nil))
	for _, token := range []string{user.token, player} {
		equal(t, "Countess", parse[struct {
			Username string `json:"username"`
		}](t, s.json(http.MethodGet, "/v1/me", token, nil)).Username)
	}
	equal(t, 1, parse[struct {
		Plays int64 `json:"plays"`
	}](t, s.json(http.MethodGet, "/v1/users/Countess", "", nil)).Plays)

	// Only the letter case, the same name again, and then too often.
	for _, name := range []string{"countess", "countess", "c1", "c2", "c3"} {
		s.want(200, changeMe(s, user.token, object{"username": name}))
	}
	s.want(429, changeMe(s, user.token, object{"username": "c4"}))
	equal(t, "c3", showProfile(s, "c3").Username)
}

func TestABackgroundIsAPictureOfItsOwn(t *testing.T) {
	s := start(t, nil)
	ada, mod := s.user("ada"), s.user("mod")
	s.want(204, putImage(s, "/v1/me/background", ada.token, jpegImage))
	shown := showProfile(s, "ada")
	equal(t, nil, shown.Banner)
	equal(t, jpegImage, s.request(http.MethodGet, *shown.Background, "").body)
	equalPtr(t, *shown.Background, read[profile](s, "/v1/me", ada.token).Background)
	equal(t, false, shown.Blur)
	s.want(200, changeMe(s, ada.token, object{"background_blur": true}))
	equal(t, true, showProfile(s, "ada").Blur)
	s.want(200, changeMe(s, ada.token, object{"country": "SE"}))
	equal(t, true, read[profile](s, "/v1/me", ada.token).Blur)
	s.want(200, changeMe(s, ada.token, object{"background_blur": false}))
	equal(t, false, showProfile(s, "ada").Blur)
	s.want(400, changeMe(s, ada.token, object{"background_blur": "much"}))

	s.want(204, s.json(http.MethodDelete, "/v1/me/background", ada.token, nil))
	equal(t, nil, showProfile(s, "ada").Background)
	s.want(404, s.request(http.MethodGet, *shown.Background, ""))

	s.want(204, putImage(s, "/v1/me/background", ada.token, pngImage))
	s.want(204, putImage(s, "/v1/me/banner", ada.token, pngImage))
	s.want(403, s.json(http.MethodDelete, "/v1/admin/users/ada/background", ada.token, nil))
	s.Exec("update users set role = 'moderator' where username = 'mod'")
	s.want(204, s.json(http.MethodDelete, "/v1/admin/users/ada/background", mod.token, nil))
	left := showProfile(s, "ada")
	equal(t, nil, left.Background)
	equal(t, false, left.Banner == nil)
}

func TestAnAvatarAndABannerShowChangeAndGo(t *testing.T) {
	s := start(t, nil)
	user := s.user("ada")
	s.want(204, putImage(s, "/v1/me/avatar", user.token, pngImage))
	s.want(204, putImage(s, "/v1/me/banner", user.token, jpegImage))
	first := showProfile(s, "ada")
	image := s.request(http.MethodGet, *first.Avatar, "")
	equal(t, pngImage, image.body)
	equal(t, "image/png", image.header("Content-Type"))
	equal(t, "nosniff", image.header("X-Content-Type-Options"))
	equal(t, jpegImage, s.request(http.MethodGet, *first.Banner, "").body)

	// The same image keeps its address, so browsers keep their copy.
	s.want(204, putImage(s, "/v1/me/avatar", user.token, pngImage))
	equalPtr(t, *first.Avatar, showProfile(s, "ada").Avatar)
	s.want(204, putImage(s, "/v1/me/avatar", user.token, jpegImage))
	equal(t, false, *first.Avatar == *showProfile(s, "ada").Avatar)
	s.want(404, s.request(http.MethodGet, *first.Avatar, ""))

	large := jpegImage + strings.Repeat("\x00", int(s.Values().PictureBytes)+1-len(jpegImage))
	for _, bad := range []string{"<svg onload=alert(1)>", "", large} {
		s.want(400, putImage(s, "/v1/me/avatar", user.token, bad))
	}
	s.want(403, putImage(s, "/v1/me/avatar", s.newToken(user.id, auth.TokenAPI), pngImage))

	s.want(204, s.json(http.MethodDelete, "/v1/me/avatar", user.token, nil))
	left := showProfile(s, "ada")
	equal(t, nil, left.Avatar)
	equal(t, true, left.Banner != nil)
	s.Exec("delete from users")
	s.Expect(0, "select count(*) from profile_images")
}

func TestShoutsAreListedNewestFirstInPagesWithWhoWroteThem(t *testing.T) {
	s := start(t, nil)
	ada, grace := s.user("ada"), s.user("grace")
	s.want(200, changeMe(s, grace.token, object{"display_name": "Grace"}))
	s.want(204, putImage(s, "/v1/me/avatar", grace.token, pngImage))

	sent := s.want(201, sendShout(s, "ADA", grace.token, "  +rep\r\n<b>great</b> taste \n"))
	equal(t, "+rep\n<b>great</b> taste", parse[shout](t, sent).Body)
	s.want(201, sendShout(s, "ada", ada.token, "thanks"))

	page := listShouts(s, "ada", "", "?limit=1")
	equal(t, 1, len(page.Items))
	equal(t, "thanks", page.Items[0].Body)
	older := listShouts(s, "ada", "", fmt.Sprintf("?limit=1&before=%d", *page.Next))
	equalPtr(t, "Grace", older.Items[0].Author.DisplayName)
	equal(t, true, older.Items[0].Author.Avatar != nil)
	equal(t, nil, older.Next)
	equal(t, 0, len(listShouts(s, "grace", "", "").Items))

	long := strings.Repeat("x", 1001)
	for _, bad := range []string{"", " \n ", "nul\x00", long} {
		s.want(400, sendShout(s, "ada", grace.token, bad))
	}
	s.want(201, sendShout(s, "ada", grace.token, long[:1000]))
	s.want(401, sendShout(s, "ada", "", "hi"))
	s.want(403, sendShout(s, "ada", s.newToken(grace.id, auth.TokenAPI), "hi"))
	s.want(404, sendShout(s, "nobody", grace.token, "hi"))
	s.Exec("update rate_limits set count = 30 where bucket = 'shout:' || $1::bigint", grace.id)
	s.want(429, sendShout(s, "ada", grace.token, "hi"))
}

func TestAShoutIsDeletedByItsWriterOrByTheOwnerOfTheProfileAndNobodyElse(t *testing.T) {
	s := start(t, nil)
	ada, grace, eve := s.user("ada"), s.user("grace"), s.user("eve")
	for _, deleter := range []user{grace, ada} {
		path := fmt.Sprintf("/v1/shouts/%d", parse[shout](t, sendShout(s, "ada", grace.token, "hello")).ID)
		s.want(404, s.json(http.MethodDelete, path, eve.token, nil))
		s.want(401, s.json(http.MethodDelete, path, "", nil))
		s.want(204, s.json(http.MethodDelete, path, deleter.token, nil))
		s.want(404, s.json(http.MethodDelete, path, deleter.token, nil))
	}
}

func TestAPrivateUsersShoutsShowToNobodyElseAndAPrivateProfileTakesNone(t *testing.T) {
	s := start(t, nil)
	ada, pia := s.user("ada"), s.user("pia")
	s.want(201, sendShout(s, "ada", pia.token, "before"))
	s.want(200, changeMe(s, pia.token, object{"is_private": true}))

	equal(t, 0, len(listShouts(s, "ada", "", "").Items))
	equal(t, 0, len(listShouts(s, "ada", ada.token, "").Items))
	equal(t, 1, len(listShouts(s, "ada", pia.token, "").Items))
	s.want(403, sendShout(s, "ada", pia.token, "after"))
	s.want(404, sendShout(s, "pia", ada.token, "hi"))
	s.want(404, s.json(http.MethodGet, "/v1/users/pia/shouts", ada.token, nil))
	s.want(201, sendShout(s, "pia", pia.token, "note to self"))
}

func TestAnExportHasPicturesAndWrittenShoutsAndImportingItSkipsThem(t *testing.T) {
	s := start(t, nil)
	ada := s.user("ada")
	s.user("pia")
	s.want(204, putImage(s, "/v1/me/avatar", ada.token, pngImage))
	s.want(204, putImage(s, "/v1/me/banner", ada.token, jpegImage))
	s.want(204, putImage(s, "/v1/me/background", ada.token, pngImage))
	for _, on := range []string{"ada", "pia"} {
		s.want(201, sendShout(s, on, ada.token, "hello"))
	}
	s.Exec("update users set is_private = true where username = 'pia'")

	exported := s.json(http.MethodGet, "/v1/me/export", ada.token, nil).body
	equal(t, 1+3+2, strings.Count(exported, "\n"))
	contains(t, exported, `"kind" : "banner"`)
	contains(t, exported, `"kind" : "background"`)
	equal(t, false, strings.Contains(exported, "pia"))
	file := exported + `{"artist":"A","title":"T","listened_at":1700000000}` + "\n"
	result := parse[struct {
		Total   int32 `json:"total"`
		Ignored int32 `json:"ignored"`
	}](t, s.want(202, s.request(http.MethodPost, "/v1/me/imports", file, "Authorization: Bearer "+ada.token)))
	equal(t, 1, result.Total)
	equal(t, 0, result.Ignored)
}

func TestTheBlocksOfAProfileArePutInOrderAndBackToTheStandardOnes(t *testing.T) {
	s := start(t, nil)
	ada := s.user("ada")
	layout := func() string {
		t.Helper()
		blocks := parse[struct {
			Layout *[]struct {
				Type  string `json:"type"`
				Width string `json:"width"`
			} `json:"layout" femme:"required"`
		}](t, s.want(200, s.request(http.MethodGet, "/v1/users/ada", ""))).Layout
		if blocks == nil {
			return "standard"
		}
		text := ""
		for _, block := range *blocks {
			text += block.Type + ":" + block.Width + " "
		}
		return text
	}
	set := func(blocks ...object) response {
		return s.json(http.MethodPatch, "/v1/me", ada.token, object{"layout": blocks})
	}
	equal(t, "standard", layout())
	s.want(200, set(object{"type": "shouts", "width": "narrow"}, object{"type": "shelf", "width": "wide"}))
	equal(t, "shouts:narrow shelf:wide ", layout())
	contains(t, s.json(http.MethodGet, "/v1/me/export", ada.token, nil).body, `"shelf"`)

	// What is refused changes nothing, and neither does a change of something else.
	s.want(400, set(object{"type": "shelf", "width": "full"}, object{"type": "shelf", "width": "half"}))
	s.want(400, set(object{"type": "script", "width": "full"}))
	s.want(400, set(object{"type": "shelf", "width": "huge"}))
	s.want(400, set(object{"type": "shelf"}))
	s.want(200, s.json(http.MethodPatch, "/v1/me", ada.token, object{"display_name": "Ada"}))
	equal(t, "shouts:narrow shelf:wide ", layout())

	s.want(200, s.json(http.MethodPatch, "/v1/me", ada.token, object{"layout": []object{}}))
	equal(t, "standard", layout())
}

func TestABlockOnlyItsUserSeesCannotBeReadAnywhereElse(t *testing.T) {
	s := start(t, nil)
	ada, bob := s.user("ada"), s.user("bob")
	title := "Homogenic"
	song := catalog.Submission{Artist: "Björk", Title: "Hunter", Album: &title, ListenedAt: time.Now().Add(-time.Hour).Unix()}
	s.submit(ada.id, song)
	found := resolveSong(s, song)
	track, album := found.TrackID, *found.AlbumID
	s.want(200, s.json(http.MethodPatch, "/v1/me", ada.token, object{"about": "secret text"}))
	s.want(204, s.json(http.MethodPut, "/v1/me/pins", ada.token, object{"albums": []object{{"id": album, "note": "secret album"}}, "track": object{"id": track, "note": "secret song"}}))
	s.want(204, s.json(http.MethodPut, fmt.Sprintf("/v1/me/loves/tracks/%d", track), ada.token, nil))
	s.want(201, s.json(http.MethodPost, "/v1/users/ada/shouts", bob.token, object{"body": "secret shout"}))
	s.want(201, s.json(http.MethodPost, "/v1/me/playlists", ada.token, object{"title": "secret list"}))

	lastfm := "/2.0/?api_key=any&format=json&user=ada&username=ada&artist=Bj%C3%B6rk&track=Hunter&extended=1&method="
	places := []struct{ block, path, text string }{
		{"about", "/v1/users/ada", "secret text"},
		{"shelf", "/v1/users/ada/pins", "secret album"},
		{"song", "/v1/users/ada/pins", "secret song"},
		{"loved", "/v1/users/ada/loves?kind=tracks", "Hunter"},
		{"shouts", "/v1/users/ada/shouts", "secret shout"},
		{"playlists", "/v1/users/ada/playlists", "secret list"},
		{"loved", lastfm + "user.getLovedTracks", "Hunter"},
		{"loved", lastfm + "user.getRecentTracks", `"loved":"1"`},
		{"loved", lastfm + "track.getInfo", `"userloved":"1"`},
	}
	read := func(path, token string) string {
		t.Helper()
		headers := []string{}
		if token != "" {
			headers = append(headers, "Authorization: Bearer "+token)
		}
		return s.want(200, s.request(http.MethodGet, path, "", headers...)).body
	}
	for _, place := range places {
		show := func(visibility string) {
			t.Helper()
			s.want(200, s.json(http.MethodPatch, "/v1/me", ada.token, object{"layout": []object{
				{"type": "plays", "width": "full"}, {"type": place.block, "width": "half", "visibility": visibility},
			}}))
		}
		show("everyone")
		contains(t, read(place.path, ""), place.text)
		show("me")
		for _, token := range []string{"", bob.token} {
			if strings.Contains(read(place.path, token), place.text) {
				t.Errorf("%s is readable at %s", place.block, place.path)
			}
			if strings.Contains(read("/v1/users/ada", token), `"type":"`+place.block+`"`) {
				t.Errorf("the profile tells of the hidden block %s", place.block)
			}
		}
		if strings.HasPrefix(place.path, "/v1") {
			contains(t, read(place.path, ada.token), place.text)
		}
		contains(t, read("/v1/users/ada", ada.token), `"visibility":"me"`)
	}

	// One block that is hidden leaves the others as they are.
	s.want(200, s.json(http.MethodPatch, "/v1/me", ada.token, object{"layout": []object{{"type": "shouts", "width": "full", "visibility": "me"}}}))
	contains(t, read("/v1/users/ada/pins", ""), "secret album")
	s.want(403, s.json(http.MethodPost, "/v1/users/ada/shouts", bob.token, object{"body": "hello"}))
	s.want(201, s.json(http.MethodPost, "/v1/users/ada/shouts", ada.token, object{"body": "a note to myself"}))
	s.want(400, s.json(http.MethodPatch, "/v1/me", ada.token, object{"layout": []object{{"type": "shouts", "width": "full", "visibility": "friends"}}}))
}

func TestAShoutCarriesAnAlbumOrATrackThatFollowsMerges(t *testing.T) {
	s := start(t, nil)
	owner, ada := s.user("owner"), s.user("ada")
	setRole(s, owner, "owner")
	live, roads := newTrack(s, "Portishead", "Roads Live"), newTrack(s, "Portishead", "Roads")
	deluxe, dummy := newAlbum(s, "Portishead", "Dummy Deluxe"), newAlbum(s, "Portishead", "Dummy")
	send := func(body string, item any) response {
		return s.json(http.MethodPost, "/v1/users/owner/shouts", ada.token, object{"body": body, "item": item})
	}
	// With music the text can be missing.
	sent := parse[shout](t, s.want(201, send(" ", object{"kind": "tracks", "id": live})))
	equal(t, "", sent.Body)
	equal(t, "Roads Live", sent.Item.Title)
	equal(t, "Portishead", sent.Item.Artist.Name)
	s.want(201, send("this one", object{"kind": "albums", "id": deluxe}))
	s.want(201, send("only words", nil))

	s.want(400, send(" ", nil))
	s.want(400, send("x", object{"kind": "artists", "id": 1}))
	s.want(400, send(strings.Repeat("x", 1001), object{"kind": "tracks", "id": live}))
	s.want(404, send("x", object{"kind": "tracks", "id": 999999}))
	s.want(404, send("x", object{"kind": "albums", "id": 999999}))

	s.want(200, s.json(http.MethodPost, adminItem("tracks", live)+"/merge", owner.token, object{"into": roads}))
	s.want(200, s.json(http.MethodPost, adminItem("albums", deluxe)+"/merge", owner.token, object{"into": dummy}))
	items := listShouts(s, "owner", "", "").Items
	equal(t, 3, len(items))
	equal(t, true, items[0].Item == nil)
	equal(t, "albums Dummy", items[1].Item.Kind+" "+items[1].Item.Title)
	equal(t, dummy, items[1].Item.ID)
	equal(t, "tracks Roads", items[2].Item.Kind+" "+items[2].Item.Title)
	equal(t, roads, items[2].Item.ID)

	contains(t, s.json(http.MethodGet, "/v1/me/export", ada.token, nil).body, `"Dummy"`)
	contains(t, s.want(200, s.json(http.MethodGet, "/v1/admin/shouts", owner.token, nil)).body, `"title":"Roads"`)
}

func TestTwoPeopleShareArtistsAndOneSuggestsWhatTheOtherNeverHeard(t *testing.T) {
	s := start(t, nil)
	ada, bob := s.user("ada"), s.user("bob")
	at := int64(1_600_000_000)
	listen := func(u user, artist, title string, times int) {
		for range times {
			playOnce(s, u, artist, title, "Album", at)
			at += 1000
		}
	}
	type shared struct {
		Artists []struct {
			Name string `json:"name"`
		} `json:"artists"`
		Total      int64 `json:"total"`
		Suggestion *struct {
			ID    int64  `json:"id"`
			Title string `json:"title"`
			Plays int64  `json:"plays"`
		} `json:"suggestion" femme:"required"`
	}
	ask := func(token string) shared {
		t.Helper()
		return parse[shared](t, s.want(200, s.json(http.MethodGet, "/v1/users/ada/shared", token, nil)))
	}
	equal(t, 0, len(ask(bob.token).Artists))
	equal(t, true, ask(bob.token).Suggestion == nil)

	// One play against many counts less than a few of both.
	listen(ada, "Burial", "Archangel", 9)
	listen(bob, "Burial", "Archangel", 1)
	listen(ada, "Portishead", "Roads", 3)
	listen(bob, "Portishead", "Glory Box", 3)
	listen(ada, "Björk", "Hunter", 2)
	listen(bob, "Moby", "Porcelain", 5)
	found := ask(bob.token)
	equal(t, int64(2), found.Total)
	equal(t, "Portishead", found.Artists[0].Name)
	equal(t, "Burial", found.Artists[1].Name)
	equal(t, "Roads", found.Suggestion.Title)
	equal(t, int64(3), found.Suggestion.Plays)

	// Loving it is knowing it, so the next one comes up.
	s.want(204, s.json(http.MethodPut, fmt.Sprintf("/v1/me/loves/tracks/%d", found.Suggestion.ID), bob.token, nil))
	equal(t, "Hunter", ask(bob.token).Suggestion.Title)

	s.want(401, s.json(http.MethodGet, "/v1/users/ada/shared", "", nil))
	s.want(200, changeMe(s, bob.token, object{"is_private": true}))
	s.want(404, s.json(http.MethodGet, "/v1/users/ada/shared", bob.token, nil))
	s.want(200, changeMe(s, bob.token, object{"is_private": false}))
	s.want(200, changeMe(s, ada.token, object{"is_private": true}))
	s.want(404, s.json(http.MethodGet, "/v1/users/ada/shared", bob.token, nil))
}
