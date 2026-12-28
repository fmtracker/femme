package enrich

import (
	"testing"
	"time"

	"github.com/fmtracker/femme/internal/apptest"
	"github.com/fmtracker/femme/internal/catalog"
)

var noGenres = apptest.Route{Match: "/ws/2/genre/all", Body: `{"genres":[],"genre-count":0}`}

// playedGenre is a play of the artist by a new user, whose track and artist have the genre and need no
// lookup.
func playedGenre(t *testing.T, a *apptest.App, user, artist, genre string) {
	t.Helper()
	a.Exec("insert into users (username, username_key, password_hash) values ($1, $1, 'unused')", user)
	found, err := catalog.Resolve(t.Context(), a.Queries(), catalog.Submission{Artist: artist, Title: artist + " song"})
	if err != nil {
		t.Fatal(err)
	}
	a.Exec("insert into scrobbles (user_id, track_id, listened_at, source) select id, $2, now(), 'native' from users where username = $1", user, found.TrackID)
	a.Exec("insert into genres (name) values ($1)", genre)
	a.Exec("insert into track_genres select $1, id, 3 from genres where name = $2", found.TrackID, genre)
	a.Exec("insert into artist_genres select t.artist_id, g.id, 3 from tracks t, genres g where t.id = $1 and g.name = $2", found.TrackID, genre)
	a.Exec("update tracks set enrich_state = 'done'")
}

func tick(t *testing.T, e *Enricher) bool {
	t.Helper()
	worked, err := e.Tick(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	return worked
}

func TestTheWorkerSeedsAPlayedGenreWithArtistsAndLeavesKnownOnesAlone(t *testing.T) {
	server := apptest.StartUpstream(t, noGenres, apptest.Route{Match: "/ws/2/artist?", Body: fixture(t, "search-tag-trip-hop")})
	a := start(t, server)
	playedGenre(t, a, "jill", "Portishead", "trip hop")

	e := New(a.App)
	if !tick(t, e) {
		t.Error("nothing was seeded")
	}
	if tick(t, e) {
		t.Error("there was more to do")
	}
	expectCount(t, server, "/ws/2/artist?query=tag%3A%22trip%20hop%22&limit=100", 1)
	a.Expect(1, "select count(*) from artists where name = 'Moby' and country = 'US' and enrich_state = 'done' and mbid = '8970d868-0723-483b-a75b-51088913d3d4'")
	a.Expect(1, "select count(*) from artist_genres ag join artists a on a.id = ag.artist_id join genres g on g.id = ag.genre_id where a.name = 'Moby' and g.name = 'trip hop'")
	a.Expect(1, "select count(*) from artists where name = 'Portishead' and country is null and mbid is null")
	a.Expect(1, "select count(*) from genres where seeded_at is not null")
}

func TestTheWorkerLooksForAGenreToSeedAtMostOnceAMinute(t *testing.T) {
	server := apptest.StartUpstream(t, noGenres, apptest.Route{Match: "/ws/2/artist?", Body: `{"artists":[]}`})
	a := start(t, server)
	playedGenre(t, a, "jon", "One", "rock")
	playedGenre(t, a, "joe", "Two", "jazz")

	e := New(a.App)
	for range 3 {
		tick(t, e)
	}
	expectCount(t, server, "/ws/2/artist?", 1)
	// As if the minute had passed.
	e.seedAfter = time.Now()
	tick(t, e)
	expectCount(t, server, "/ws/2/artist?", 2)
}
