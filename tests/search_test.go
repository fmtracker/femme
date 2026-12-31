package tests

import (
	"net/http"
	"strings"
	"testing"

	"github.com/fmtracker/femme/internal/auth"
)

type foundItem struct {
	ID     int64  `json:"id"`
	Name   string `json:"name"`
	Artist *struct {
		ID   int64  `json:"id"`
		Name string `json:"name"`
	} `json:"artist"`
}

type foundItems struct {
	Artists *[]foundItem `json:"artists"`
	Albums  *[]foundItem `json:"albums"`
	Tracks  *[]foundItem `json:"tracks"`
	Similar *bool        `json:"similar"`
}

func expectNames(t *testing.T, found *[]foundItem, expected ...string) {
	t.Helper()
	if found == nil {
		t.Fatalf("nothing there, want %q", expected)
	}
	names := make([]string, len(*found))
	for i, item := range *found {
		names[i] = item.Name
	}
	equal(t, strings.Join(expected, ", "), strings.Join(names, ", "))
}

func TestSearchPutsTheExactNameFirstThenBeginningsThenTheMostPlayed(t *testing.T) {
	s := start(t, nil)
	user := s.user("ida")
	s.want(200, s.json(http.MethodPost, "/v1/scrobbles", user.token, object{"scrobbles": []object{
		{"artist": "Portishead", "title": "Roads", "album": "Dummy", "listened_at": 1_700_000_000},
		{"artist": "Portishead", "title": "Roads", "album": "Dummy", "listened_at": 1_700_000_300},
		{"artist": "Cover Band", "title": "Roads", "listened_at": 1_700_000_600},
		{"artist": "Portishead", "title": "Roads (Live)", "listened_at": 1_700_000_900},
		{"artist": "Kate Bush", "title": "Crossroads", "listened_at": 1_700_001_200},
		{"artist": "Kate Bush", "title": "All Roads", "listened_at": 1_700_001_500},
		{"artist": "Kate Bush", "title": "All Roads", "listened_at": 1_700_001_800},
		{"artist": "Björk", "title": "Jóga", "listened_at": 1_700_002_100},
		{"artist": "100% Real_ly", "title": "きらきら星", "listened_at": 1_700_002_400},
	}}))
	search := func(query string) foundItems {
		t.Helper()
		return read[foundItems](s, "/v1/search?q="+query, "")
	}

	roads := search("ROADS&kind=tracks")
	expectNames(t, roads.Tracks, "Roads", "Roads", "Roads (Live)", "All Roads", "Crossroads")
	equal(t, "Portishead", (*roads.Tracks)[0].Artist.Name)
	equal(t, "Cover Band", (*roads.Tracks)[1].Artist.Name)
	equal(t, nil, roads.Artists)
	expectNames(t, search("roads&kind=tracks&artist=cover").Tracks, "Roads")
	expectNames(t, search("roads&kind=tracks&limit=1").Tracks, "Roads")

	// The artist may stand before or after the title.
	for _, query := range []string{"portishead+roads", "Roads+Portishead", "portishead+-+roads", "roads+by+portis"} {
		both := search(query)
		expectNames(t, both.Artists)
		expectNames(t, both.Albums)
		expectNames(t, both.Tracks, "Roads", "Roads (Live)")
	}
	expectNames(t, search("kate+bush+all+roads").Tracks, "All Roads")
	expectNames(t, search("portishead+dummy").Albums, "Dummy")

	all := search("dum")
	expectNames(t, all.Albums, "Dummy")
	expectNames(t, all.Artists)
	expectNames(t, all.Tracks)
	expectNames(t, search("bj%C3%B6").Artists, "Björk")
	expectNames(t, search("%E3%81%8D%E3%82%89&kind=tracks").Tracks, "きらきら星")
	// Pattern characters stand for themselves.
	expectNames(t, search("%25").Artists, "100% Real_ly")
	expectNames(t, search("l_l").Artists, "100% Real_ly")
	expectNames(t, search("%5C").Artists)

	// Accents may be missing, also where another name has the word as it was typed.
	s.want(200, s.json(http.MethodPost, "/v1/scrobbles", user.token, object{"scrobbles": []object{
		{"artist": "Brant Bjork", "title": "Low Desert Punk", "listened_at": 1_700_002_700},
	}}))
	accents := search("bjork")
	expectNames(t, accents.Artists, "Björk", "Brant Bjork")
	expectNames(t, search("bjork&limit=1").Artists, "Björk")
	equal(t, nil, accents.Similar)
	expectNames(t, search("joga&kind=tracks").Tracks, "Jóga")

	// A Japanese space alone is nothing to look for.
	expectNames(t, search("%E3%80%80").Tracks)

	for _, query := range []string{"", "?q=", "?q=a&kind=genres", "?q=a&limit=51", "?q=a&artist=", "?q=%00"} {
		s.want(400, s.request(http.MethodGet, "/v1/search"+query, ""))
	}
}

func TestSearchFindsTheClosestNamesWhenNothingMatches(t *testing.T) {
	s := start(t, nil)
	user := s.user("ida")
	s.want(200, s.json(http.MethodPost, "/v1/scrobbles", user.token, object{"scrobbles": []object{
		{"artist": "Portishead", "title": "Glory Box", "album": "Dummy", "listened_at": 1_700_000_000},
		{"artist": "Radiohead", "title": "Paranoid Android", "album": "OK Computer", "listened_at": 1_700_000_300},
		{"artist": "Burial", "title": "Archangel", "album": "Untrue", "listened_at": 1_700_000_600},
		{"artist": "John Denver", "title": "Take Me Home, Country Roads", "listened_at": 1_700_000_900},
	}}))
	search := func(query string) foundItems {
		return read[foundItems](s, "/v1/search?q="+query, "")
	}
	for _, c := range []struct{ query, artists, albums, tracks string }{
		{"radiohed", "Radiohead", "", ""},
		{"Portishaed", "Portishead", "", ""},
		// Swapped letters leave a short name hardly any group of three.
		{"burail", "Burial", "", ""},
		{"dumy", "", "Dummy", ""},
		{"paranoid+andriod", "", "", "Paranoid Android"},
		{"contry+roads", "", "", "Take Me Home, Country Roads"},
		// The artist may be there too, also with a typo.
		{"portishaed+dumy", "", "Dummy", ""},
		{"glroy+box+by+portished", "", "", "Glory Box"},
		{"burail+archangle", "", "", "Archangel"},
		{"zzzqqq", "", "", ""},
		{"%25%25", "", "", ""},
		{"q", "", "", ""},
	} {
		t.Run(c.query, func(t *testing.T) {
			found := search(c.query)
			for _, kind := range []struct {
				items *[]foundItem
				name  string
			}{{found.Artists, c.artists}, {found.Albums, c.albums}, {found.Tracks, c.tracks}} {
				if kind.name == "" {
					expectNames(t, kind.items)
				} else {
					expectNames(t, kind.items, kind.name)
				}
			}
			equal(t, c.artists+c.albums+c.tracks != "", found.Similar != nil)
		})
	}

	equal(t, nil, search("radiohead").Similar)
	// One that names the artist apart wants that artist, and a long text is compared with nothing.
	expectNames(t, search("dumy&artist=portishead").Albums)
	expectNames(t, search("radiohed"+strings.Repeat("+x", 50)).Artists)
}

func TestItemsAreFoundByNameOrMusicBrainzIDAndShowTheCallersOwnHistory(t *testing.T) {
	s := start(t, nil)
	user, other := s.user("jon"), s.user("kai")
	const mbid = "8f3471b5-7e6a-48da-86a9-c1c07a0f47ae"
	s.want(200, s.json(http.MethodPost, "/v1/scrobbles", user.token, object{"scrobbles": []object{
		{"artist": "Portishead", "title": "Roads", "album": "Dummy", "listened_at": 1_700_000_000},
		{"artist": "Portishead", "title": "Glory Box", "album": "Dummy", "listened_at": 1_700_000_300},
	}}))
	s.want(200, s.json(http.MethodPost, "/v1/scrobbles", other.token, object{"scrobbles": []object{
		{"artist": "Portishead", "title": "Roads", "album": "Dummy", "listened_at": 1_600_000_000},
	}}))
	s.Exec("update artists set mbid = $1", mbid)
	s.want(204, s.json(http.MethodPut, "/v1/me/loves/artists/1", user.token, nil))

	type info struct {
		ID    int64 `json:"id"`
		Plays int64 `json:"plays"`
		You   *struct {
			Plays   int64  `json:"plays"`
			FirstAt *int64 `json:"first_at" femme:"required"`
			LastAt  *int64 `json:"last_at" femme:"required"`
			Loved   bool   `json:"loved"`
		} `json:"you" femme:"required"`
	}
	for _, path := range []string{"/v1/artists/1", "/v1/artists?name=portishead", "/v1/artists?mbid=" + mbid, "/v1/albums?artist=Portishead&title=dummy"} {
		item := read[info](s, path, user.token)
		equal(t, 1, item.ID)
		equal(t, 3, item.Plays)
		equal(t, 2, item.You.Plays)
		equal(t, 1_700_000_000, *item.You.FirstAt)
		equal(t, 1_700_000_300, *item.You.LastAt)
		equal(t, strings.HasPrefix(path, "/v1/artists"), item.You.Loved)
	}
	unheard := read[info](s, "/v1/tracks?artist=Portishead&title=Glory%20Box", other.token).You
	equal(t, 0, unheard.Plays)
	equal(t, nil, unheard.FirstAt)
	equal(t, nil, read[info](s, "/v1/artists/1", "").You)

	// An app the user did not let read their listening sees what everyone sees.
	s.Exec("insert into apps (owner_id, name, client_id, redirect_uris) values ($1, 'app', 'client', '')", user.id)
	grant := func(scope string) string {
		t.Helper()
		token, err := auth.CreateAppToken(t.Context(), s.Queries(), user.id, 1, scope)
		if err != nil {
			t.Fatal(err)
		}
		return token
	}
	equal(t, nil, read[info](s, "/v1/artists/1", grant("scrobble")).You)
	equal(t, 2, read[info](s, "/v1/artists/1", grant("read:private")).You.Plays)

	for _, path := range []string{"/v1/artists?name=nobody", "/v1/tracks?artist=Portishead&title=Dummy", "/v1/artists?mbid=00000000-0000-0000-0000-000000000000", "/v1/artists/x"} {
		s.want(404, s.request(http.MethodGet, path, ""))
	}
	for _, path := range []string{"/v1/artists", "/v1/artists?mbid=x", "/v1/tracks?title=Roads", "/v1/albums?artist=Portishead"} {
		s.want(400, s.request(http.MethodGet, path, ""))
	}
}

func TestLastfmAppsSearchArtistsAlbumsAndTracks(t *testing.T) {
	s := start(t, nil)
	s.want(200, s.json(http.MethodPost, "/v1/scrobbles", s.user("lou").token, object{"scrobbles": []object{
		{"artist": "Portishead", "title": "Roads", "album": "Dummy", "listened_at": 1_700_000_000},
		{"artist": "Cover Band", "title": "Roads", "listened_at": 1_700_000_300},
	}}))
	type match struct {
		Name   string  `json:"name"`
		Artist *string `json:"artist"`
	}
	type found struct {
		Results struct {
			Total   string `json:"opensearch:totalResults"`
			Artists *struct {
				Artist []match `json:"artist"`
			} `json:"artistmatches"`
			Albums *struct {
				Album []match `json:"album"`
			} `json:"albummatches"`
			Tracks *struct {
				Track []match `json:"track"`
			} `json:"trackmatches"`
		} `json:"results"`
	}
	const base = "/2.0/?api_key=any&format=json&method="
	tracks := read[found](s, base+"track.search&track=road&artist=&limit=1&page=2", "").Results
	equal(t, "2", tracks.Total)
	equal(t, 1, len(tracks.Tracks.Track))
	equal(t, "Cover Band", *tracks.Tracks.Track[0].Artist)
	past := read[found](s, base+"track.search&track=road&page=9", "").Results
	equal(t, "2", past.Total)
	equal(t, 0, len(past.Tracks.Track))
	equal(t, "Portishead", read[found](s, base+"artist.search&artist=porti", "").Results.Artists.Artist[0].Name)
	equal(t, "Dummy", read[found](s, base+"album.search&album=dummy", "").Results.Albums.Album[0].Name)
	s.want(400, s.request(http.MethodGet, base+"artist.search", ""))

	xml := s.request(http.MethodGet, "/2.0/?api_key=any&method=track.search&track=roads&artist=porti", "").body
	contains(t, xml, `<results xmlns:opensearch="http://a9.com/-/spec/opensearch/1.1/">`)
	contains(t, xml, `<opensearch:Query role="request" searchTerms="roads" startPage="1"></opensearch:Query>`)
	contains(t, xml, "<opensearch:totalResults>1</opensearch:totalResults>")
}
