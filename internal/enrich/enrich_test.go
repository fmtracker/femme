package enrich

import (
	"context"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/fmtracker/femme/internal/apptest"
	"github.com/fmtracker/femme/internal/catalog"
	"github.com/fmtracker/femme/internal/compat"
	"github.com/fmtracker/femme/internal/config"
	"github.com/fmtracker/femme/internal/loves"
	"github.com/fmtracker/femme/internal/scrobbles"
	"github.com/fmtracker/femme/internal/upstream"
)

func fixture(t *testing.T, name string) string {
	t.Helper()
	data, err := os.ReadFile("../../tests/fixtures/musicbrainz/" + name + ".json")
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

const roadsID = "8a49dba0-253a-4535-b87f-78bb035336ce"

// roads are real responses; see scripts/record-musicbrainz.sh. Routes given come before them.
func roads(t *testing.T, first ...apptest.Route) *apptest.Upstream {
	t.Helper()
	return apptest.StartUpstream(t, append(first,
		apptest.Route{Match: "/ws/2/genre/all?limit=100&offset=0&", Body: fixture(t, "genres")},
		// Any other genre page.
		apptest.Route{Match: "/ws/2/genre/all", Body: `{"genres":[],"genre-count":2232}`},
		apptest.Route{Match: "/ws/2/recording/" + roadsID, Body: fixture(t, "recording-roads")},
		apptest.Route{Match: "/ws/2/recording?", Body: fixture(t, "search-roads-dummy")},
		apptest.Route{Match: "/ws/2/artist/8f6bd1e4-fbe1-4f50-aa9b-94c450ec0f11", Body: fixture(t, "artist-portishead")},
		apptest.Route{Match: "/ws/2/artist?", Body: fixture(t, "search-tag-trip-hop")},
	)...)
}

func start(t *testing.T, musicbrainz *apptest.Upstream) *apptest.App {
	t.Helper()
	return apptest.Start(t, func(c *config.Config) { c.MBPublicURL = musicbrainz.URL })
}

// played is a play of Roads by a new user.
func played(t *testing.T, a *apptest.App, change func(*catalog.Submission)) {
	t.Helper()
	item := catalog.Submission{Artist: "Portishead", Title: "Roads", Album: new("Dummy"), ListenedAt: 1_700_000_000}
	if change != nil {
		change(&item)
	}
	if _, err := scrobbles.Submit(t.Context(), a.App, a.User("mel"), scrobbles.SourceNative, []catalog.Submission{item}); err != nil {
		t.Fatal(err)
	}
}

func settle(t *testing.T, e *Enricher) {
	t.Helper()
	for range 40 {
		worked, err := e.Tick(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if !worked {
			return
		}
	}
	t.Fatal("the worker is never idle")
}

func expectCount(t *testing.T, server *apptest.Upstream, match string, want int) {
	t.Helper()
	if got := server.Count(match); got != want {
		t.Errorf("%d requests for %q, want %d", got, match, want)
	}
}

func TestRecordedSearchPicksTheAlbumVersionNotTheTopHit(t *testing.T) {
	a := apptest.Start(t, nil)
	var found recordingSearch
	if err := compat.Unmarshal([]byte(fixture(t, "search-hyperballad-post")), &found); err != nil {
		t.Fatal(err)
	}
	// The first result is a 1995 BBC live take with score 100.
	if found.Recordings[0].ID != "7fb3ad99-7c1e-4cb5-81d5-32021ebecf4d" {
		t.Fatalf("the first result is %s", found.Recordings[0].ID)
	}
	picked, err := pickFrom(t.Context(), a.Queries(), wanted{artist: "Björk", title: "Hyperballad", album: new("Post")}, found.Recordings)
	if err != nil || found.Recordings[picked].ID != "0c2d646a-83c2-4a46-adb0-3f89e9670768" {
		t.Errorf("picked %d, %v", picked, err)
	}
}

func TestScrobbleGainsItsYearDurationCountryAndGenres(t *testing.T) {
	server := roads(t)
	a := start(t, server)
	played(t, a, nil)
	a.Exec("update users set taste_dirty = false")
	settle(t, New(a.App))

	a.Expect(1, "select count(*) from tracks where enrich_state = 'done' and mbid = '"+roadsID+"' and release_year = 1994 and duration_ms = 305173")
	a.Expect(1, "select count(*) from artists where name = 'Portishead' and enrich_state = 'done' and mbid = '8f6bd1e4-fbe1-4f50-aa9b-94c450ec0f11' and country = 'GB'")
	a.Expect(1, "select count(*) from albums where title = 'Dummy' and mbid = '48140466-cff6-3222-bd55-63c27e43190d' and release_year = 1994")
	a.Expect(1, "select count(*) from track_genres tg join genres g on g.id = tg.genre_id where g.name = 'trip hop' and tg.votes > 0")
	if n := a.Count("select count(*) from track_genres"); n > 10 {
		t.Errorf("%d genres", n)
	}
	a.Expect(1, "select count(*) from users where taste_dirty")
	expectCount(t, server, "/ws/2/recording?", 1)
	for _, seen := range server.Requests() {
		if seen.UserAgent != "femme/0.1.0 ( https://github.com/fmtracker/femme )" {
			t.Errorf("we call ourselves %q", seen.UserAgent)
		}
	}
	// Artists of the genre, to have something to recommend.
	if n := a.Count("select count(*) from artists where name <> 'Portishead'"); n == 0 {
		t.Error("no artist was seeded")
	}
}

func TestClientsRecordingIDCountsOnlyWithTheRightArtistAndItsLengthNever(t *testing.T) {
	theirs := "0f1bd5d1-8c5f-4c5b-9d5b-6d0e3f3f5a11"
	server := roads(t, apptest.Route{Match: "/ws/2/recording/" + theirs, Body: `{"id":"` + theirs + `","title":"Roads","length":1000,"artist-credit":[{"name":"Somebody Else","artist":{"id":"` + theirs + `","name":"Somebody Else"}}],"genres":[{"name":"polka","count":9}]}`})
	a := start(t, server)
	played(t, a, func(item *catalog.Submission) { item.DurationMs, item.RecordingMbid = new(int32(86_400_000)), &theirs })
	e := New(a.App)
	settle(t, e)
	expectCount(t, server, "/ws/2/recording/"+theirs, 1)
	right := "select count(*) from tracks where mbid = '" + roadsID + "' and duration_ms = 305173"
	a.Expect(1, right)
	a.Expect(0, "select count(*) from genres where name = 'polka'")

	// The right id is taken without a search, and puts a wrong length right.
	a.Exec("update tracks set enrich_state = 'pending', enrich_after = now(), duration_ms = 86400000")
	searches := server.Count("/ws/2/recording?")
	settle(t, e)
	expectCount(t, server, "/ws/2/recording?", searches)
	a.Expect(1, right)
}

func TestGenresThatArriveLaterReachUsersWhoOnlyLoveTheMusic(t *testing.T) {
	a := start(t, roads(t))
	played(t, a, nil)
	conn, err := a.Acquire(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	for name, kind := range map[string]catalog.Kind{"by-track": catalog.Tracks, "by-album": catalog.Albums, "by-artist": catalog.Artists} {
		if loved, err := loves.Set(t.Context(), conn, a.User(name), kind, 1, true, nil); err != nil || !loved {
			t.Fatal(loved, err)
		}
	}
	conn.Release()
	a.User("nobody")
	a.Exec("update users set taste_dirty = false")
	settle(t, New(a.App))
	a.Expect(3, "select count(*) from users where taste_dirty and username like 'by-%'")
	a.Expect(0, "select count(*) from users where taste_dirty and username = 'nobody'")
}

func TestBusyMusicBrainzIsTriedAgainLater(t *testing.T) {
	a := start(t, roads(t, apptest.Route{Match: "/ws/2/recording?", Status: 503, Times: 5}))
	played(t, a, nil)
	e := New(a.App)
	settle(t, e)
	a.Expect(1, "select count(*) from tracks where enrich_state = 'pending' and enrich_attempts = 1 and enrich_after > now() + interval '2 seconds' and enrich_after < now() + interval '1 minute'")

	a.Exec("update tracks set enrich_after = now()")
	settle(t, e)
	a.Expect(1, "select count(*) from tracks where enrich_state = 'done' and enrich_attempts = 0")
}

func TestFailureBetweenTheFetchAndTheCommitLeavesTheTrackPending(t *testing.T) {
	a := start(t, roads(t))
	played(t, a, nil)
	a.Exec("create function boom() returns trigger language plpgsql as $$ begin raise exception 'boom'; end $$")
	a.Exec("create trigger boom before insert on track_genres for each row execute function boom()")
	settle(t, New(a.App))
	a.Expect(1, "select count(*) from tracks where enrich_state = 'pending' and mbid is null and release_year is null and enrich_after > now()")
}

func TestUnmatchedTrackIsSetAsideFor90Days(t *testing.T) {
	server := apptest.StartUpstream(t,
		apptest.Route{Match: "/ws/2/genre/all", Body: `{"genres":[],"genre-count":0}`},
		apptest.Route{Match: "/ws/2/recording?", Body: `{"recordings":[]}`},
	)
	a := start(t, server)
	played(t, a, nil)
	settle(t, New(a.App))
	a.Expect(1, "select count(*) from tracks where enrich_state = 'no_match' and enrich_after > now() + interval '89 days'")
	// With the album, then without it.
	expectCount(t, server, "/ws/2/recording?", 2)
}

func TestInterruptedGenreImportResumesWhereItStopped(t *testing.T) {
	server := apptest.StartUpstream(t,
		apptest.Route{Match: "offset=0&", Body: `{"genre-count":4,"genres":[{"id":"00000000-0000-0000-0000-000000000001","name":"a"},{"id":"00000000-0000-0000-0000-000000000002","name":"b"}]}`},
		apptest.Route{Match: "offset=2&", Status: 503, Times: 5},
		apptest.Route{Match: "offset=2&", Body: `{"genre-count":4,"genres":[{"id":"00000000-0000-0000-0000-000000000003","name":"c"},{"id":"00000000-0000-0000-0000-000000000004","name":"d"}]}`},
	)
	a := start(t, server)
	e := New(a.App)
	if _, err := e.Tick(t.Context()); err != nil {
		t.Fatal(err)
	}
	a.Expect(2, "select count(*) from genres")
	a.Expect(0, "select count(*) from sync_state")
	// As if the retry delay had passed.
	e.genresAfter = time.Time{}
	if worked, err := e.Tick(t.Context()); err != nil || !worked {
		t.Fatal(worked, err)
	}
	a.Expect(4, "select count(*) from genres")
	a.Expect(1, "select count(*) from sync_state")
	expectCount(t, server, "offset=0&", 1)
}

func TestCancellingEndsATickWithoutPuttingAnythingOff(t *testing.T) {
	a := start(t, roads(t))
	played(t, a, nil)
	ctx, cancel := context.WithCancel(t.Context())
	e := New(a.App)
	e.client.MinInterval = time.Hour
	cancel()
	if _, err := e.Tick(ctx); err == nil {
		t.Error("a cancelled tick should fail")
	}
	a.Expect(1, "select count(*) from tracks where enrich_attempts = 0")
}

func TestLookupsOnlyTakeIDs(t *testing.T) {
	for _, bad := range []string{"", "x", "../../../../../../../../../../../../", roadsID + "0"} {
		if path, err := lookupPath("recording", bad, ""); err != upstream.ErrBadResponse {
			t.Errorf("%q became %q", bad, path)
		}
	}
	if got := searchPath("recording", phrase("recording", `a "b" \`), "25"); got != `/ws/2/recording?query=recording%3A%22a%20%5C%22b%5C%22%20%5C%5C%22&limit=25&fmt=json` {
		t.Error(got)
	}
	years := []*int16{year("1994-08-22"), year("199"), year("0000"), year("????-01")}
	if years[0] == nil || *years[0] != 1994 || slices.ContainsFunc(years[1:], func(y *int16) bool { return y != nil }) {
		t.Error("years")
	}
}
