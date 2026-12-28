package loves_test

import (
	"testing"
	"time"

	"github.com/fmtracker/femme/internal/apptest"
	"github.com/fmtracker/femme/internal/catalog"
	"github.com/fmtracker/femme/internal/loves"
	"github.com/fmtracker/femme/internal/scrobbles"
	"github.com/fmtracker/femme/internal/taste"
)

func set(t *testing.T, a *apptest.App, user int64, kind catalog.Kind, id int64, loved bool, at *int64, want bool) {
	t.Helper()
	conn, err := a.Acquire(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Release()
	if done, err := loves.Set(t.Context(), conn, user, kind, id, loved, at); err != nil || done != want {
		t.Errorf("%s %d: %t, %v, want %t", kind, id, done, err, want)
	}
}

func resolve(t *testing.T, a *apptest.App, item catalog.Submission) catalog.Resolved {
	t.Helper()
	ids, err := catalog.Resolve(t.Context(), a.Queries(), item)
	if err != nil {
		t.Fatal(err)
	}
	return ids
}

func TestArtistsAlbumsAndTracksCanBeLovedAndUnloved(t *testing.T) {
	a := apptest.Start(t, nil)
	user := a.User("ana")
	ids := resolve(t, a, catalog.Submission{Artist: "Portishead", Title: "Roads", Album: new("Dummy")})
	a.Exec("update users set taste_dirty = false")
	set(t, a, user, catalog.Artists, ids.Artists[0], true, nil, true)
	set(t, a, user, catalog.Albums, *ids.AlbumID, true, nil, true)
	set(t, a, user, catalog.Tracks, ids.TrackID, true, new(int64(1_700_000_000)), true)
	// Loving it again keeps the first date.
	set(t, a, user, catalog.Tracks, ids.TrackID, true, nil, true)
	a.Expect(3, "select count(*) from loves")
	a.Expect(1_700_000_000, "select extract(epoch from loved_at)::bigint from loves where kind = 'tracks'")
	a.Expect(1, "select count(*) from users where taste_dirty")

	for range 2 {
		set(t, a, user, catalog.Tracks, ids.TrackID, false, nil, true)
	}
	a.Expect(0, "select count(*) from loves where kind = 'tracks'")
	set(t, a, user, catalog.Tracks, 99, true, nil, false)
	set(t, a, user, catalog.Tracks, 99, false, nil, true)
	a.Expect(2, "select count(*) from loves")
}

func TestLovesShapeRecommendationsAndAreNeverRecommendedThemselves(t *testing.T) {
	a := apptest.Start(t, nil)
	user := a.User("elif")
	// Artists 1 to 4, each with one track of the same id.
	for _, entry := range [][2]string{{"Loved Rock", "rock"}, {"New Rock", "rock"}, {"New Jazz", "jazz"}, {"Loved Jazz", "jazz"}} {
		ids := resolve(t, a, catalog.Submission{Artist: entry[0], Title: "Song"})
		a.Exec("insert into genres (name) values ($1) on conflict do nothing", entry[1])
		a.Exec("insert into track_genres select $1::bigint, id, 3 from genres where name = $2", ids.TrackID, entry[1])
		a.Exec("insert into artist_genres select t.artist_id, g.id, 3 from tracks t, genres g where t.id = $1 and g.name = $2", ids.TrackID, entry[1])
	}
	set(t, a, user, catalog.Artists, 1, true, nil, true)
	if worked, err := taste.RefreshDue(t.Context(), a.App); err != nil || !worked {
		t.Fatal(worked, err)
	}
	a.Expect(1, "select count(*) from recommendations where kind = 'artists'")
	a.Expect(2, "select item_id from recommendations where kind = 'artists'")

	set(t, a, user, catalog.Artists, 2, true, nil, true)
	set(t, a, user, catalog.Tracks, 4, true, nil, true)
	if err := taste.Refresh(t.Context(), a.App, user); err != nil {
		t.Fatal(err)
	}
	a.Expect(3, "select count(*) from recommendations where kind = 'tracks'")
	a.Expect(0, "select count(*) from recommendations where kind = 'tracks' and item_id = 4")
}

func TestLoveCountsAsTenPlaysOfSharedTaste(t *testing.T) {
	a := apptest.Start(t, nil)
	played, loving := a.User("fred"), a.User("gina")
	now := time.Now().Unix() - 100_000
	for _, user := range []int64{played, loving} {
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
		if _, err := scrobbles.Submit(t.Context(), a.App, user, scrobbles.SourceNative, items); err != nil {
			t.Fatal(err)
		}
	}
	similarity := func() float64 {
		t.Helper()
		value, err := taste.Similarity(t.Context(), a.Queries(), played, loving)
		if err != nil || value == nil {
			t.Fatal(value, err)
		}
		return *value
	}
	if before := similarity(); before >= 100 {
		t.Errorf("shared taste is %v before the love", before)
	}
	set(t, a, loving, catalog.Tracks, a.Count("select t.id from tracks t join artists a on a.id = t.artist_id where a.name = 'Y'"), true, nil, true)
	if after := similarity(); after != 100 {
		t.Errorf("shared taste is %v after the love", after)
	}
}
