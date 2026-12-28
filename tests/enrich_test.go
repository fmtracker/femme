package tests

import (
	"fmt"
	"net/http"
	"testing"

	"github.com/fmtracker/femme/internal/apptest"
	"github.com/fmtracker/femme/internal/config"
	"github.com/fmtracker/femme/internal/enrich"
)

// What the worker stores is tested in package enrich; this is how it is shown.
func TestAScrobbleGainsItsYearDurationCountryAndGenres(t *testing.T) {
	// Real responses; see scripts/record-musicbrainz.sh. The second route answers any other genre page.
	upstream := apptest.StartUpstream(t,
		apptest.Route{Match: "/ws/2/genre/all?limit=100&offset=0&", Body: fixture(t, "musicbrainz/genres.json")},
		apptest.Route{Match: "/ws/2/genre/all", Body: `{"genres":[],"genre-count":2232}`},
		apptest.Route{Match: "/ws/2/recording/8a49dba0-253a-4535-b87f-78bb035336ce", Body: fixture(t, "musicbrainz/recording-roads.json")},
		apptest.Route{Match: "/ws/2/recording?", Body: fixture(t, "musicbrainz/search-roads-dummy.json")},
		apptest.Route{Match: "/ws/2/artist/8f6bd1e4-fbe1-4f50-aa9b-94c450ec0f11", Body: fixture(t, "musicbrainz/artist-portishead.json")},
		apptest.Route{Match: "/ws/2/artist?", Body: fixture(t, "musicbrainz/search-tag-trip-hop.json")},
	)
	s := start(t, func(c *config.Config) { c.MBPublicURL = upstream.URL })
	user := s.user("mel")
	s.want(200, s.json(http.MethodPost, "/v1/scrobbles", user.token, object{"scrobbles": []object{
		{"artist": "Portishead", "title": "Roads", "album": "Dummy", "listened_at": 1_700_000_000},
	}}))
	enricher := enrich.New(s.App.App)
	for ticks := 0; ; ticks++ {
		worked, err := enricher.Tick(t.Context())
		if err != nil || ticks > 40 {
			t.Fatalf("still busy after %d rounds, %v", ticks, err)
		}
		if !worked {
			break
		}
	}

	get := func(path string, args ...any) response {
		t.Helper()
		return s.want(200, s.request(http.MethodGet, fmt.Sprintf(path, args...), ""))
	}
	track := parse[struct {
		Mbid        *string `json:"mbid"`
		DurationMs  *int64  `json:"duration_ms"`
		ReleaseYear *int64  `json:"release_year"`
		Genres      []struct {
			Name string `json:"name"`
		} `json:"genres"`
		Plays     int64 `json:"plays"`
		Listeners int64 `json:"listeners"`
	}](t, get("/v1/tracks/%d", s.Count("select id from tracks")))
	if track.ReleaseYear == nil || *track.ReleaseYear != 1994 || len(track.Genres) == 0 || track.Plays != 1 || track.Listeners != 1 {
		t.Errorf("the track is %+v", track)
	}
	if track.Mbid == nil || *track.Mbid != "8a49dba0-253a-4535-b87f-78bb035336ce" || track.DurationMs == nil || *track.DurationMs != 305173 {
		t.Errorf("the track is %+v", track)
	}

	artist := parse[struct {
		Name      string  `json:"name"`
		Country   *string `json:"country"`
		Plays     int64   `json:"plays"`
		Listeners int64   `json:"listeners"`
	}](t, get("/v1/artists/%d", s.Count("select id from artists where name = 'Portishead'")))
	if artist.Country == nil || *artist.Country != "GB" {
		t.Errorf("the artist is %+v", artist)
	}
	album := parse[struct {
		Title       string `json:"title"`
		ReleaseYear *int64 `json:"release_year"`
		Artist      struct {
			Name string `json:"name"`
		} `json:"artist"`
		Plays int64 `json:"plays"`
	}](t, get("/v1/albums/%d", s.Count("select id from albums")))
	equal(t, "Portishead", album.Artist.Name)
	s.want(404, s.request(http.MethodGet, "/v1/tracks/999999", ""))

	genres := parse[struct {
		Items []struct {
			Name  string `json:"name"`
			Plays int64  `json:"plays"`
		} `json:"items"`
	}](t, get("/v1/users/%s/top/genres", user.name)).Items
	equal(t, true, len(genres) > 0)
	for _, genre := range genres {
		equal(t, 1, genre.Plays)
	}
}
