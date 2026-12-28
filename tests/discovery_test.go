package tests

import (
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/fmtracker/femme/internal/catalog"
	"github.com/fmtracker/femme/internal/scrobbles"
	"github.com/fmtracker/femme/internal/taste"
)

// listen stores times recent plays of one track per artist name; the track is named after the artist.
func (s *server) listen(user user, times int, artists ...string) {
	s.t.Helper()
	begin := time.Now().Unix() - 100_000
	var items []catalog.Submission
	for _, artist := range artists {
		for i := range times {
			items = append(items, catalog.Submission{Artist: artist, Title: artist + " song", ListenedAt: begin + int64(i)})
		}
	}
	if _, err := scrobbles.Submit(s.t.Context(), s.App.App, user.id, scrobbles.SourceNative, items); err != nil {
		s.t.Fatal(err)
	}
}

// catalogue creates the artist and its "<name> song", and gives both the genre.
func (s *server) catalogue(artist, genre string) {
	s.t.Helper()
	found, err := catalog.Resolve(s.t.Context(), s.Queries(), catalog.Submission{Artist: artist, Title: artist + " song"})
	if err != nil {
		s.t.Fatal(err)
	}
	s.Exec("insert into genres (name) values ($1) on conflict do nothing", genre)
	s.Exec("insert into track_genres select $1, id, 3 from genres where name = $2", found.TrackID, genre)
	s.Exec("insert into artist_genres select t.artist_id, g.id, 3 from tracks t, genres g where t.id = $1 and g.name = $2", found.TrackID, genre)
}

func (s *server) refreshTaste(users ...user) {
	s.t.Helper()
	for _, user := range users {
		if err := taste.Refresh(s.t.Context(), s.App.App, user.id); err != nil {
			s.t.Fatal(err)
		}
	}
}

type neighbour struct {
	Username      string   `json:"username"`
	SharedTaste   float    `json:"shared_taste"`
	SharedArtists []string `json:"shared_artists"`
	SharedGenres  []string `json:"shared_genres"`
}

func (s *server) neighbours(user user) []neighbour {
	s.t.Helper()
	return parse[[]neighbour](s.t, s.want(200, s.json(http.MethodGet, "/v1/me/neighbours", user.token, nil)))
}

// expectSimilarity compares user with who has the name; want is "null" for no percentage.
func (s *server) expectSimilarity(user user, name, want string) {
	s.t.Helper()
	r := s.want(200, s.json(http.MethodGet, "/v1/users/"+name+"/similarity", user.token, nil))
	equal(s.t, `{"username":"`+name+`","shared_taste":`+want+`}`, r.body)
}

func TestSharedTasteMatchesTheHandWorkedPercentagesInBothDirections(t *testing.T) {
	s := start(t, nil)
	// X and Y are rock, Z is jazz.
	s.catalogue("X", "rock")
	s.catalogue("Y", "rock")
	s.catalogue("Z", "jazz")
	a, b, twin, stranger := s.user("aaa"), s.user("bbb"), s.user("twin"), s.user("stranger")
	s.listen(a, 10, "X", "Y")
	s.listen(b, 10, "X", "Z")
	s.listen(twin, 10, "X", "Y")
	s.catalogue("W", "polka")
	s.listen(stranger, 20, "W")

	// Artists: one of two shared, cosine 0.5. Genres: (rock) against (rock, jazz), cosine 0.7071.
	// 100 * (0.6 * 0.5 + 0.4 * 0.7071) = 58.3
	s.expectSimilarity(a, "bbb", "58.3")
	s.expectSimilarity(b, "aaa", "58.3")
	s.expectSimilarity(a, "twin", "100")
	s.expectSimilarity(a, "stranger", "0")

	s.refreshTaste(a, b, twin, stranger, a)
	found := s.neighbours(a)
	equal(t, 2, len(found))
	equal(t, "twin", found[0].Username)
	equal(t, "{bbb 58.3 [X] [rock]}", fmt.Sprint(found[1]))
}

func TestWithoutGenresTheArtistsDecideAndUnder20PlaysThereIsNoPercentage(t *testing.T) {
	s := start(t, nil)
	a, b, newcomer := s.user("cara"), s.user("cody"), s.user("new")
	s.listen(a, 10, "X", "Y")
	s.listen(b, 10, "X", "Z")
	s.listen(newcomer, 19, "X")
	s.expectSimilarity(a, "cody", "50")
	s.expectSimilarity(a, "new", "null")
	s.expectSimilarity(newcomer, "cody", "null")
}

func TestPrivateUsersAreNeverCompared(t *testing.T) {
	s := start(t, nil)
	a, b := s.user("dora"), s.user("dick")
	s.listen(a, 20, "X")
	s.listen(b, 20, "X")
	s.refreshTaste(b, a)
	equal(t, 1, len(s.neighbours(a)))

	s.Exec("update users set is_private = true where username = 'dick'")
	// Takes effect before any refresh.
	equal(t, 0, len(s.neighbours(a)))
	s.want(404, s.json(http.MethodGet, "/v1/users/dick/similarity", a.token, nil))
	s.want(404, s.json(http.MethodGet, "/v1/users/dora/similarity", b.token, nil))
	s.refreshTaste(a)
	s.Expect(0, "select count(*) from user_neighbours where user_id = $1", a.id)
}

func TestARockListenerIsOfferedTheUnheardRockArtistNeverAPlayedOne(t *testing.T) {
	s := start(t, nil)
	s.catalogue("Played", "rock")
	s.catalogue("Unheard Jazz", "jazz")
	s.catalogue("Unheard Rock", "rock")
	user := s.user("finn")
	type recommendations struct {
		Status string `json:"status"`
		Items  []struct {
			Item struct {
				ID   int64  `json:"id"`
				Name string `json:"name"`
			} `json:"item"`
			Score         float    `json:"score"`
			BecauseGenres []string `json:"because_genres"`
		} `json:"items"`
	}
	offered := func(kind string) recommendations {
		t.Helper()
		return parse[recommendations](t, s.want(200, s.json(http.MethodGet, "/v1/me/recommendations?kind="+kind, user.token, nil)))
	}
	empty := offered("artists")
	equal(t, "not_enough_data", empty.Status)
	equal(t, 0, len(empty.Items))

	s.listen(user, 20, "Played")
	s.refreshTaste(user)
	artists := offered("artists")
	equal(t, "ready", artists.Status)
	equal(t, 1, len(artists.Items))
	equal(t, "Unheard Rock", artists.Items[0].Item.Name)
	equal(t, "rock", artists.Items[0].BecauseGenres[0])
	equal(t, 1, artists.Items[0].Score)
	tracks := offered("tracks")
	equal(t, 1, len(tracks.Items))
	equal(t, "Unheard Rock song", tracks.Items[0].Item.Name)

	// Heard since the last refresh: gone at once.
	s.listen(user, 1, "Unheard Rock")
	equal(t, 0, len(offered("artists").Items))
	for _, query := range []string{"", "?kind=albums", "?kind=artists&limit=101"} {
		s.want(400, s.json(http.MethodGet, "/v1/me/recommendations"+query, user.token, nil))
	}
}

func TestGenrePagesListTopArtistsAndGenresThatShareAtLeastThreeArtists(t *testing.T) {
	s := start(t, nil)
	for _, artist := range []string{"A", "B", "C"} {
		s.catalogue(artist, "rock")
		s.catalogue(artist, "indie")
	}
	for _, artist := range []string{"A", "B"} {
		s.catalogue(artist, "pop")
	}
	s.listen(s.user("iris"), 2, "C")

	found := parse[struct {
		Genres []struct {
			ID   int64  `json:"id"`
			Name string `json:"name"`
		} `json:"genres"`
	}](t, s.want(200, s.request(http.MethodGet, "/v1/genres?q=RO", ""))).Genres
	equal(t, 1, len(found))
	equal(t, "rock", found[0].Name)
	page := parse[struct {
		Name       string `json:"name"`
		TopArtists []struct {
			Name  string `json:"name"`
			Plays int64  `json:"plays"`
		} `json:"top_artists"`
		Related []struct {
			Name  string `json:"name"`
			Score float  `json:"score"`
		} `json:"related"`
	}](t, s.want(200, s.request(http.MethodGet, fmt.Sprintf("/v1/genres/%d", found[0].ID), "")))
	equal(t, "rock", page.Name)
	equal(t, 3, len(page.TopArtists))
	equal(t, "C", page.TopArtists[0].Name)
	equal(t, 2, page.TopArtists[0].Plays)
	// pop shares only two artists with rock.
	equal(t, 1, len(page.Related))
	equal(t, "indie", page.Related[0].Name)
	equal(t, 1, page.Related[0].Score)
	s.want(404, s.request(http.MethodGet, "/v1/genres/999999", ""))
}
