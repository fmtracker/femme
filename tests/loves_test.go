package tests

import (
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/fmtracker/femme/internal/auth"
	"github.com/fmtracker/femme/internal/catalog"
	"github.com/fmtracker/femme/internal/scrobbles"
	"github.com/fmtracker/femme/internal/taste"
)

type loveList struct {
	Items []struct {
		ID      int64   `json:"id"`
		Name    string  `json:"name"`
		Artist  *string `json:"artist" femme:"required"`
		LovedAt int64   `json:"loved_at"`
	} `json:"items"`
	Next *string `json:"next" femme:"required"`
}

func resolveSong(s *server, item catalog.Submission) catalog.Resolved {
	s.t.Helper()
	ids, err := catalog.Resolve(s.t.Context(), s.Queries(), item)
	if err != nil {
		s.t.Fatal(err)
	}
	return ids
}

// loveCatalogue stores Portishead with Dummy and Roads, each with id 1, and Glory Box with id 2.
func loveCatalogue(s *server) {
	s.t.Helper()
	resolveSong(s, catalog.Submission{Artist: "Portishead", Title: "Roads", Album: new("Dummy")})
	resolveSong(s, catalog.Submission{Artist: "Portishead", Title: "Glory Box"})
}

func lovesAt(s *server, path string) loveList {
	s.t.Helper()
	return parse[loveList](s.t, s.want(200, s.request(http.MethodGet, path, "")))
}

// lastfmWrite is a signed-in `/2.0` write, as Pano Scrobbler sends it.
func lastfmWrite(s *server, key, parameters string) response {
	s.t.Helper()
	return s.request(http.MethodPost, "/2.0/", "api_key=any&format=json&sk="+key+"&"+parameters, "Content-Type: application/x-www-form-urlencoded")
}

func TestArtistsAlbumsAndTracksCanBeLovedListedAndUnloved(t *testing.T) {
	s := start(t, nil)
	user := s.user("ana")
	loveCatalogue(s)
	for _, item := range []string{"artists/1", "albums/1", "tracks/1", "tracks/2", "tracks/1"} {
		s.want(204, s.json(http.MethodPut, "/v1/me/loves/"+item, user.token, nil))
	}
	// Loving Roads again kept its first date, so Glory Box is still the latest.
	first := lovesAt(s, "/v1/users/ana/loves?kind=tracks&limit=1")
	equal(t, "Glory Box", first.Items[0].Name)
	equalPtr(t, "Portishead", first.Items[0].Artist)
	second := lovesAt(s, "/v1/users/ana/loves?kind=tracks&limit=1&before="+*first.Next)
	equal(t, "Roads", second.Items[0].Name)
	equal(t, nil, second.Next)
	equal(t, "Dummy", lovesAt(s, "/v1/users/ana/loves?kind=albums").Items[0].Name)
	artists := lovesAt(s, "/v1/users/ana/loves?kind=artists")
	equal(t, "Portishead", artists.Items[0].Name)
	equal(t, nil, artists.Items[0].Artist)

	for range 2 {
		s.want(204, s.json(http.MethodDelete, "/v1/me/loves/tracks/2", user.token, nil))
	}
	equal(t, "Roads", lovesAt(s, "/v1/users/ana/loves?kind=tracks").Items[0].Name)

	for _, item := range []string{"tracks/99", "genres/1", "tracks/x"} {
		s.want(404, s.json(http.MethodPut, "/v1/me/loves/"+item, user.token, nil))
	}
	s.want(401, s.json(http.MethodPut, "/v1/me/loves/tracks/1", "", nil))
	for _, query := range []string{"", "?kind=genres", "?kind=tracks&limit=0", "?kind=tracks&before=x"} {
		s.want(400, s.request(http.MethodGet, "/v1/users/ana/loves"+query, ""))
	}
}

func TestLovesOfAPrivateUserAreHiddenFromEveryoneElse(t *testing.T) {
	s := start(t, nil)
	user, other := s.user("bea"), s.user("cleo")
	loveCatalogue(s)
	s.want(204, s.json(http.MethodPut, "/v1/me/loves/tracks/1", user.token, nil))
	s.Exec("update users set is_private = true where username = 'bea'")
	s.want(404, s.json(http.MethodGet, "/v1/users/bea/loves?kind=tracks", other.token, nil))
	s.want(200, s.json(http.MethodGet, "/v1/users/bea/loves?kind=tracks", user.token, nil))
	s.want(400, s.request(http.MethodGet, "/2.0/?api_key=any&format=json&method=user.getLovedTracks&user=bea", ""))
}

func TestLastfmAppsLoveTracksAndSeeThemMarked(t *testing.T) {
	s := start(t, nil)
	key := s.newToken(s.user("Dana").id, auth.TokenLastfm)
	// Nobody has played this one yet.
	equal(t, "{}", s.want(200, lastfmWrite(s, key, "method=track.love&artist=Bj%C3%B6rk&track=J%C3%B3ga")).body)
	s.want(200, lastfmWrite(s, key, "method=track.scrobble&artist=Bj%C3%B6rk&track=J%C3%B3ga&timestamp=1700000000"))
	s.want(200, lastfmWrite(s, key, "method=track.scrobble&artist=Bj%C3%B6rk&track=Hunter&timestamp=1700000300"))

	listed := parse[struct {
		LovedTracks struct {
			Track []struct {
				Name   string `json:"name"`
				Artist struct {
					Name string `json:"name"`
				} `json:"artist"`
				Date struct {
					UTS string `json:"uts"`
				} `json:"date"`
			} `json:"track"`
			Attr struct {
				Total string `json:"total"`
			} `json:"@attr"`
		} `json:"lovedtracks"`
	}](t, s.request(http.MethodGet, "/2.0/?api_key=any&format=json&method=user.getLovedTracks&user=dana", "")).LovedTracks
	equal(t, 1, len(listed.Track))
	equal(t, "Jóga", listed.Track[0].Name)
	equal(t, "Björk", listed.Track[0].Artist.Name)
	equal(t, "1", listed.Attr.Total)

	extended := parse[struct {
		RecentTracks struct {
			Track []struct {
				Name  string  `json:"name"`
				Loved *string `json:"loved"`
			} `json:"track"`
		} `json:"recenttracks"`
	}](t, s.request(http.MethodGet, "/2.0/?api_key=any&format=json&method=user.getRecentTracks&user=dana&extended=1", "")).RecentTracks.Track
	equal(t, "Hunter", extended[0].Name)
	equalPtr(t, "0", extended[0].Loved)
	equalPtr(t, "1", extended[1].Loved)

	const info = "/2.0/?api_key=any&format=json&method=track.getInfo&artist=bj%C3%B6rk&track=j%C3%B3ga"
	loved := func(path string) *string {
		t.Helper()
		return parse[struct {
			Track struct {
				UserLoved *string `json:"userloved"`
			} `json:"track"`
		}](t, s.request(http.MethodGet, path, "")).Track.UserLoved
	}
	equalPtr(t, "1", loved(info+"&username=dana"))
	equal(t, nil, loved(info))
	history := parse[struct {
		Scrobbles []struct {
			Track struct {
				Title string `json:"title"`
				Loved bool   `json:"loved"`
			} `json:"track"`
		} `json:"scrobbles"`
	}](t, s.request(http.MethodGet, "/v1/users/dana/scrobbles", "")).Scrobbles
	equal(t, false, history[0].Track.Loved)
	equal(t, true, history[1].Track.Loved)

	s.want(200, lastfmWrite(s, key, "method=track.unlove&artist=Bj%C3%B6rk&track=J%C3%B3ga"))
	// Unloving something unknown is no error and stores nothing.
	s.want(200, lastfmWrite(s, key, "method=track.unlove&artist=Nobody&track=Nothing"))
	s.Expect(0, "select count(*) from loves")
	s.Expect(0, "select count(*) from artists where name = 'Nobody'")
	s.want(400, lastfmWrite(s, key, "method=track.love&artist=Bj%C3%B6rk"))
	s.want(403, lastfmWrite(s, "00000000000000000000000000000000", "method=track.love&artist=A&track=B"))
}

func TestLovesShapeRecommendationsAndAreNeverRecommendedThemselves(t *testing.T) {
	s := start(t, nil)
	user := s.user("elif")
	// Artists 1 to 4, each with one track of the same id.
	for _, entry := range [][2]string{{"Loved Rock", "rock"}, {"New Rock", "rock"}, {"New Jazz", "jazz"}, {"Loved Jazz", "jazz"}} {
		ids := resolveSong(s, catalog.Submission{Artist: entry[0], Title: "Song"})
		s.Exec("insert into genres (name) values ($1) on conflict do nothing", entry[1])
		s.Exec("insert into track_genres select $1::bigint, id, 3 from genres where name = $2", ids.TrackID, entry[1])
		s.Exec("insert into artist_genres select t.artist_id, g.id, 3 from tracks t, genres g where t.id = $1 and g.name = $2", ids.TrackID, entry[1])
	}
	type recommendations struct {
		Status string `json:"status"`
		Items  []struct {
			Item struct {
				Name   string  `json:"name"`
				Artist *string `json:"artist"`
			} `json:"item"`
		} `json:"items"`
	}
	recommended := func(kind string) recommendations {
		t.Helper()
		return parse[recommendations](t, s.json(http.MethodGet, "/v1/me/recommendations?kind="+kind, user.token, nil))
	}
	love := func(method, item string) {
		t.Helper()
		s.want(204, s.json(method, "/v1/me/loves/"+item, user.token, nil))
	}

	love(http.MethodPut, "artists/1")
	if worked, err := taste.RefreshDue(t.Context(), s.App.App); err != nil || !worked {
		t.Fatal(worked, err)
	}
	artists := recommended("artists")
	equal(t, "ready", artists.Status)
	equal(t, 1, len(artists.Items))
	equal(t, "New Rock", artists.Items[0].Item.Name)

	// Loved since the last refresh, by one of its tracks or itself: gone at once.
	love(http.MethodPut, "tracks/2")
	equal(t, 0, len(recommended("artists").Items))
	love(http.MethodDelete, "tracks/2")
	love(http.MethodPut, "artists/2")
	equal(t, 0, len(recommended("artists").Items))

	love(http.MethodPut, "tracks/4")
	if err := taste.Refresh(t.Context(), s.App.App, user.id); err != nil {
		t.Fatal(err)
	}
	tracks := recommended("tracks").Items
	equal(t, 3, len(tracks))
	for _, entry := range tracks {
		if entry.Item.Artist == nil || *entry.Item.Artist == "Loved Jazz" {
			t.Errorf("recommended %q", entry.Item.Name)
		}
	}
}

func TestALoveCountsAsTenPlaysOfSharedTaste(t *testing.T) {
	s := start(t, nil)
	played, loving := s.user("fred"), s.user("gina")
	now := time.Now().Unix() - 100_000
	for _, user := range []user{played, loving} {
		var items []catalog.Submission
		for i := range int64(20) {
			items = append(items, catalog.Submission{Artist: "X", Title: "T", ListenedAt: now + i})
		}
		// Fred plays Y ten times. Gina loves a track of it instead.
		if user == played {
			for i := range int64(10) {
				items = append(items, catalog.Submission{Artist: "Y", Title: "T", ListenedAt: now + i})
			}
		}
		if _, err := scrobbles.Submit(t.Context(), s.App.App, user.id, scrobbles.SourceNative, items); err != nil {
			t.Fatal(err)
		}
	}
	shared := func() float64 {
		t.Helper()
		r := s.json(http.MethodGet, "/v1/users/gina/similarity", played.token, nil)
		taste := parse[struct {
			SharedTaste *float `json:"shared_taste"`
		}](t, r).SharedTaste
		if taste == nil {
			t.Fatal(fmt.Sprint("no shared taste in ", r.body))
		}
		return float64(*taste)
	}
	if before := shared(); before >= 100 {
		t.Errorf("shared taste is %v before the love", before)
	}
	s.want(200, lastfmWrite(s, s.newToken(loving.id, auth.TokenLastfm), "method=track.love&artist=Y&track=T"))
	equal(t, 100, shared())
}
