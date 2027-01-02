package tests

import (
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/fmtracker/femme/internal/catalog"
)

// Top lists, listeners, charts and user search. Every expected number is worked out by hand.

// listen stores times plays of one track, ten minutes apart and ending ago seconds before now. An
// empty album is none.
func listen(s *server, userID int64, artist, title, album string, times int, ago int64) {
	s.t.Helper()
	end := time.Now().Unix() - ago
	items := make([]catalog.Submission, times)
	for i := range items {
		items[i] = catalog.Submission{Artist: artist, Title: title, ListenedAt: end - int64(i)*600}
		if album != "" {
			items[i].Album = &album
		}
	}
	s.submit(userID, items...)
}

type chartItem struct {
	Name      string  `json:"name" femme:"optional"`
	Username  string  `json:"username" femme:"optional"`
	Artist    *string `json:"artist"`
	Plays     int64   `json:"plays"`
	Listeners int64   `json:"listeners" femme:"optional"`
}

func chartItems(s *server, path string) []chartItem {
	s.t.Helper()
	return read[struct {
		Items []chartItem `json:"items"`
	}](s, path, "").Items
}

func expectRow(t *testing.T, item chartItem, name string, plays, listeners int64) {
	t.Helper()
	equal(t, name, item.Name)
	equal(t, plays, item.Plays)
	equal(t, listeners, item.Listeners)
}

// listenedTo stores for ann: One from X three times, Two from X once, Three without an album once.
// For bob: Two from X once, Three without an album once, One from Y once.
func listenedTo(s *server) (ann, bob user) {
	s.t.Helper()
	ann, bob = s.user("ann"), s.user("bob")
	listen(s, ann.id, "A", "One", "X", 3, 1000)
	listen(s, ann.id, "A", "Two", "X", 1, 10_000)
	listen(s, ann.id, "A", "Three", "", 1, 20_000)
	listen(s, bob.id, "A", "Two", "X", 1, 30_000)
	listen(s, bob.id, "A", "Three", "", 1, 40_000)
	listen(s, bob.id, "A", "One", "Y", 1, 50_000)
	return ann, bob
}

func TestArtistTopListsAndAlbumTracksAddUpTheHandWorkedHistory(t *testing.T) {
	s := start(t, nil)
	listenedTo(s)
	artist := fmt.Sprintf("/v1/artists/%d", s.Count("select id from artists where name_key = 'a'"))
	x := s.Count("select id from albums where title_key = 'x'")

	tracks := chartItems(s, artist+"/top/tracks")
	equal(t, 3, len(tracks))
	expectRow(t, tracks[0], "One", 4, 2)
	// Equal plays are ordered by title.
	expectRow(t, tracks[1], "Three", 2, 2)
	expectRow(t, tracks[2], "Two", 2, 2)
	rest := chartItems(s, artist+"/top/tracks?limit=1&offset=2")
	equal(t, 1, len(rest))
	equal(t, "Two", rest[0].Name)

	albums := chartItems(s, artist+"/top/albums")
	equal(t, 2, len(albums))
	expectRow(t, albums[0], "X", 5, 2)
	expectRow(t, albums[1], "Y", 1, 1)

	onX := read[struct {
		Items []struct {
			Title  string `json:"title"`
			Artist struct {
				Name string `json:"name"`
			} `json:"artist"`
			DurationMs *int64 `json:"duration_ms" femme:"required"`
			Plays      int64  `json:"plays"`
			Listeners  int64  `json:"listeners"`
		} `json:"items"`
	}](s, fmt.Sprintf("/v1/albums/%d/tracks", x), "").Items
	equal(t, 2, len(onX))
	equal(t, "One", onX[0].Title)
	equal(t, "A", onX[0].Artist.Name)
	equal(t, nil, onX[0].DurationMs)
	equal(t, 3, onX[0].Plays)
	equal(t, 1, onX[0].Listeners)
	equal(t, "Two", onX[1].Title)
	equal(t, 2, onX[1].Plays)
	equal(t, 2, onX[1].Listeners)
}

func TestATrackNamesTheAlbumItWasPlayedFromMost(t *testing.T) {
	s := start(t, nil)
	listenedTo(s)
	eve := s.user("eve")
	listen(s, eve.id, "A", "One", "Secret", 9, 60_000)
	listen(s, eve.id, "A", "Three", "Secret", 1, 70_000)
	s.Exec("update users set is_private = true where username = 'eve'")
	type album struct {
		ID    int64  `json:"id"`
		Title string `json:"title"`
	}
	type top struct {
		Items []struct {
			Name  string `json:"name"`
			Album *album `json:"album" femme:"required"`
		} `json:"items"`
	}
	x := album{s.Count("select id from albums where title_key = 'x'"), "X"}
	artist := s.Count("select id from artists where name_key = 'a'")
	for _, path := range []string{fmt.Sprintf("/v1/artists/%d/top/tracks", artist), fmt.Sprintf("/v1/users/ann/top/tracks?artist=%d", artist)} {
		items := read[top](s, path, "").Items
		equal(t, 3, len(items))
		for _, item := range items {
			if item.Name == "Three" {
				equal(t, true, item.Album == nil)
				continue
			}
			equal(t, x, *item.Album)
		}
	}
	one := read[struct {
		Album *album `json:"album"`
	}](s, fmt.Sprintf("/v1/tracks/%d", s.Count("select id from tracks where title_key = 'one'")), "")
	equal(t, x, *one.Album)
}

func TestPrivateListenersAreNeitherCountedNorNamed(t *testing.T) {
	s := start(t, nil)
	ann, _ := listenedTo(s)
	eve := s.user("eve")
	listen(s, eve.id, "A", "One", "X", 5, 60_000)
	listen(s, eve.id, "Hidden", "Alone", "Secret", 4, 70_000)
	s.Exec("insert into genres (name) values ('rock')")
	s.Exec("insert into artist_genres select a.id, g.id, 1 from artists a, genres g where a.name in ('A', 'Hidden')")
	s.Exec("update users set is_private = true where username = 'eve'")

	for _, c := range []struct {
		kind, sql string
		ann, bob  int64
	}{
		{"artists", "select id from artists where name_key = 'a'", 5, 3},
		{"albums", "select id from albums where title_key = 'x'", 4, 1},
		{"tracks", "select id from tracks where title_key = 'one'", 3, 1},
	} {
		path := fmt.Sprintf("/v1/%s/%d", c.kind, s.Count(c.sql))
		named := chartItems(s, path+"/listeners")
		equal(t, 2, len(named))
		equal(t, "ann", named[0].Username)
		equal(t, c.ann, named[0].Plays)
		equal(t, "bob", named[1].Username)
		equal(t, c.bob, named[1].Plays)
		totals := read[struct {
			Plays     int64 `json:"plays"`
			Listeners int64 `json:"listeners"`
		}](s, path, "")
		equal(t, c.ann+c.bob, totals.Plays)
		equal(t, 2, totals.Listeners)
		for _, item := range chartItems(s, "/v1/charts/"+c.kind+"?days=30") {
			if item.Name == "Hidden" || item.Name == "Secret" || item.Name == "Alone" || item.Listeners > 2 {
				t.Errorf("the chart of %s has %+v", c.kind, item)
			}
		}
	}

	hidden := s.Count("select id from artists where name = 'Hidden'")
	secret := s.Count("select id from albums where title = 'Secret'")
	for _, path := range []string{
		fmt.Sprintf("/v1/artists/%d/top/tracks", hidden),
		fmt.Sprintf("/v1/artists/%d/top/albums", hidden),
		fmt.Sprintf("/v1/albums/%d/tracks", secret),
	} {
		equal(t, 0, len(read[struct {
			Items []struct{} `json:"items"`
		}](s, path, "").Items))
	}
	for _, artist := range read[struct {
		TopArtists []struct {
			Name  string `json:"name"`
			Plays int64  `json:"plays"`
		} `json:"top_artists"`
	}](s, fmt.Sprintf("/v1/genres/%d", s.Count("select id from genres")), "").TopArtists {
		want := int64(0)
		if artist.Name == "A" {
			want = 8
		}
		equal(t, want, artist.Plays)
	}

	// On Last.fm's API too, where the user still reads their own count.
	type info struct {
		Track struct {
			PlayCount     string  `json:"playcount"`
			Listeners     string  `json:"listeners"`
			UserPlayCount *string `json:"userplaycount"`
		} `json:"track"`
	}
	const infoPath = "/2.0/?api_key=any&format=json&method=track.getInfo&artist=Hidden&track=Alone"
	stranger := read[info](s, infoPath, "").Track
	equal(t, "0", stranger.PlayCount)
	equal(t, "0", stranger.Listeners)
	own := read[info](s, infoPath+"&username=eve&sk="+eve.token, "").Track
	equal(t, "0", own.PlayCount)
	equal(t, "4", *own.UserPlayCount)

	// Nor does the order of anything tell: one public play goes before four private ones.
	listen(s, ann.id, "Zed", "Alone", "", 1, 80_000)
	equal(t, "Zed", read[struct {
		Tracks []struct {
			Artist struct {
				Name string `json:"name"`
			} `json:"artist"`
		} `json:"tracks"`
	}](s, "/v1/search?q=alone&kind=tracks", "").Tracks[0].Artist.Name)
	listen(s, ann.id, "Hidden", "Alone", "Public", 1, 90_000)
	equal(t, "Public", read[struct {
		Track struct {
			Album struct {
				Title string `json:"title"`
			} `json:"album"`
		} `json:"track"`
	}](s, infoPath, "").Track.Album.Title)
}

func TestItemActivityCountsPublicPlaysInEachOfTwelveMonths(t *testing.T) {
	s := start(t, nil)
	ann, eve := s.user("ann"), s.user("eve")
	now := time.Now().UTC()
	first := time.Date(now.Year(), now.Month()-11, 1, 0, 0, 0, 0, time.UTC)
	ago := func(at time.Time) int64 { return int64(now.Sub(at).Seconds()) }
	listen(s, ann.id, "A", "One", "X", 1, 0)
	listen(s, ann.id, "A", "One", "X", 2, ago(first.Add(time.Hour)))
	listen(s, ann.id, "A", "Two", "", 1, ago(first.Add(time.Hour)))
	listen(s, ann.id, "A", "One", "X", 1, ago(first.Add(-time.Hour)))
	listen(s, eve.id, "A", "One", "X", 5, ago(first.Add(2*time.Hour)))
	s.Exec("update users set is_private = true where username = 'eve'")

	for _, c := range []struct {
		kind, sql string
		oldest    int64
	}{
		{"artists", "select id from artists where name_key = 'a'", 3},
		{"albums", "select id from albums where title_key = 'x'", 2},
		{"tracks", "select id from tracks where title_key = 'one'", 2},
	} {
		months := read[struct {
			Items []struct {
				Bucket string `json:"bucket"`
				Plays  int64  `json:"plays"`
			} `json:"items"`
		}](s, fmt.Sprintf("/v1/%s/%d/activity", c.kind, s.Count(c.sql)), "").Items
		equal(t, 12, len(months))
		equal(t, first.Format("2006-01"), months[0].Bucket)
		equal(t, c.oldest, months[0].Plays)
		for _, month := range months[1:11] {
			equal(t, 0, month.Plays)
		}
		equal(t, now.Format("2006-01"), months[11].Bucket)
		equal(t, 1, months[11].Plays)
	}
}

func TestChartsPutListenersBeforePlaysAndKeepToTheirDays(t *testing.T) {
	s := start(t, nil)
	ann, bob := s.user("ann"), s.user("bob")
	listen(s, ann.id, "Crowd", "Sing", "Choir", 1, 1000)
	listen(s, bob.id, "Crowd", "Sing", "Choir", 1, 2000)
	listen(s, ann.id, "Heavy", "Again", "Loop", 10, 3000)
	listen(s, ann.id, "Old", "Gone", "", 1, 8*86_400)

	week := chartItems(s, "/v1/charts/artists")
	equal(t, 2, len(week))
	expectRow(t, week[0], "Crowd", 2, 2)
	equal(t, nil, week[0].Artist)
	expectRow(t, week[1], "Heavy", 10, 1)
	month := chartItems(s, "/v1/charts/artists?days=30")
	equal(t, 3, len(month))
	equal(t, "Old", month[2].Name)

	albums := chartItems(s, "/v1/charts/albums")
	equal(t, 2, len(albums))
	expectRow(t, albums[0], "Choir", 2, 2)
	equal(t, "Crowd", *albums[0].Artist)
	tracks := chartItems(s, "/v1/charts/tracks?limit=1&offset=1")
	equal(t, 1, len(tracks))
	expectRow(t, tracks[0], "Again", 10, 1)
	equal(t, "Heavy", *tracks[0].Artist)
}

func TestUserSearchFindsPublicNamesByTheirStart(t *testing.T) {
	s := start(t, nil)
	for _, name := range []string{"Ann", "anna", "ann_b", "annXbc", "annie", "bob"} {
		s.User(name)
	}
	s.Exec("update users set is_private = true where username = 'annie'")

	for _, c := range []struct {
		query string
		names []string
	}{
		{"?q=AN", []string{"Ann", "anna", "ann_b", "annXbc"}},
		{"?q=ann_", []string{"ann_b"}},
		{"?q=%25", nil},
		{"", nil},
		{"?q=abcdefghijklmnopqrstuvwxyz1234567", nil},
	} {
		found := read[struct {
			Users []struct {
				Username  string `json:"username"`
				CreatedAt int64  `json:"created_at"`
			} `json:"users"`
		}](s, "/v1/users"+c.query, "").Users
		equal(t, len(c.names), len(found))
		for i, name := range c.names {
			equal(t, name, found[i].Username)
		}
	}
}

func TestNewReadsRefuseUnknownItemsAndBadNumbers(t *testing.T) {
	s := start(t, nil)
	listenedTo(s)
	artist := fmt.Sprintf("/v1/artists/%d", s.Count("select id from artists where name_key = 'a'"))
	for _, missing := range []string{
		"/v1/artists/999999/top/tracks",
		"/v1/artists/999999/listeners",
		"/v1/albums/999999/listeners",
		"/v1/tracks/999999/listeners",
		"/v1/artists/999999/activity",
		"/v1/albums/999999/activity",
		"/v1/tracks/999999/activity",
		"/v1/albums/999999/tracks",
		"/v1/charts/genres",
		artist + "/top/genres",
	} {
		s.want(404, s.request(http.MethodGet, missing, ""))
	}
	for _, bad := range []string{
		"/v1/charts/artists?days=31",
		"/v1/charts/artists?limit=0",
		"/v1/users?q=a&limit=0",
		artist + "/top/tracks?limit=0",
		artist + "/listeners?limit=0",
	} {
		s.want(400, s.request(http.MethodGet, bad, ""))
	}
}
