// Every expected number below is worked out by hand from the four plays in seed.
package stats_test

import (
	"fmt"
	"testing"
	"time"

	"github.com/fmtracker/femme/internal/apptest"
	"github.com/fmtracker/femme/internal/catalog"
	"github.com/fmtracker/femme/internal/scrobbles"
	"github.com/fmtracker/femme/internal/stats"
)

const (
	newYear = 1_767_225_600 // 2026-01-01T00:00:00Z
	day     = 86_400
)

func submit(t *testing.T, a *apptest.App, user int64, items ...catalog.Submission) {
	t.Helper()
	outcomes, err := scrobbles.Submit(t.Context(), a.App, user, scrobbles.SourceNative, items)
	if err != nil {
		t.Fatal(err)
	}
	for _, outcome := range outcomes {
		if outcome != scrobbles.OutcomeAccepted {
			t.Fatalf("outcomes = %v", outcomes)
		}
	}
}

// seed stores 2026-01-01 23:30 and 01-02 00:10 Björk Hyperballad; 01-02 12:00 Roads; 01-04 12:00
// Glory Box (no duration).
func seed(t *testing.T, a *apptest.App) int64 {
	t.Helper()
	user := a.User("fox")
	submit(t, a, user,
		catalog.Submission{Artist: "Björk", Title: "Hyperballad", Album: new("Post"), ListenedAt: newYear + 23*3600 + 1800, DurationMs: new(int32(321_000))},
		catalog.Submission{Artist: "Björk", Title: "Hyperballad", Album: new("Post"), ListenedAt: newYear + day + 600, DurationMs: new(int32(321_000))},
		catalog.Submission{Artist: "Portishead", Title: "Roads", Album: new("Dummy"), ListenedAt: newYear + day + 12*3600, DurationMs: new(int32(305_000))},
		catalog.Submission{Artist: "Portishead", Title: "Glory Box", Album: new("Dummy"), ListenedAt: newYear + 3*day + 12*3600})
	return user
}

func summarize(t *testing.T, a *apptest.App, user int64, span stats.Range) stats.Summary {
	t.Helper()
	span.TZ = "UTC"
	summary, err := stats.Summarize(t.Context(), a.Queries(), user, span)
	if err != nil {
		t.Fatal(err)
	}
	return summary
}

func TestSummaryAddsUpTheHistory(t *testing.T) {
	a := apptest.Start(t, nil)
	user := seed(t, a)
	got := summarize(t, a, user, stats.Range{})
	if got.FirstAt == nil || *got.FirstAt != newYear+23*3600+1800 || got.LastAt == nil || *got.LastAt != newYear+3*day+12*3600 {
		t.Errorf("first %v, last %v", got.FirstAt, got.LastAt)
	}
	got.FirstAt, got.LastAt = nil, nil
	if want := (stats.Summary{Plays: 4, ListeningMs: 947_000, UnknownDurationPlays: 1, Artists: 2, Albums: 2, Tracks: 3, LongestStreakDays: 2}); got != want {
		t.Errorf("got %+v, want %+v", got, want)
	}
	totals, err := stats.Totals(t.Context(), a.Queries(), user, stats.Range{})
	if err != nil || totals.Plays != 4 || totals.ListeningMs != 947_000 || totals.UnknownDurationPlays != 1 {
		t.Errorf("totals = %+v, %v", totals, err)
	}

	// The range includes its start and excludes its end.
	got = summarize(t, a, user, stats.Range{From: new(int64(newYear + day + 600)), To: new(int64(newYear + 3*day + 12*3600))})
	if got.Plays != 2 || got.ListeningMs != 626_000 || got.UnknownDurationPlays != 0 {
		t.Errorf("in range: %+v", got)
	}
	if got = summarize(t, a, user, stats.Range{To: new(int64(1000))}); got != (stats.Summary{}) {
		t.Errorf("before all: %+v", got)
	}
}

func TestTheCurrentStreakHasToReachYesterday(t *testing.T) {
	a := apptest.Start(t, nil)
	user := a.User("hen")
	now := time.Now().Unix()
	noon := now - now%day + 12*3600 // noon UTC today, so a day is never crossed
	play := func(at int64) catalog.Submission {
		return catalog.Submission{Artist: "A", Title: "T", ListenedAt: at}
	}
	submit(t, a, user, play(noon-3*day), play(noon-2*day))
	if got := summarize(t, a, user, stats.Range{}); got.CurrentStreakDays != 0 {
		t.Errorf("current = %d", got.CurrentStreakDays)
	}
	submit(t, a, user, play(noon-day))
	if got := summarize(t, a, user, stats.Range{}); got.CurrentStreakDays != 3 {
		t.Errorf("current = %d", got.CurrentStreakDays)
	}
}

func TestTopListsOrderByPlaysThenName(t *testing.T) {
	a := apptest.Start(t, nil)
	user := seed(t, a)
	// Unknown countries and years are left out.
	a.Exec("update artists set country = 'IS' where name = 'Björk'")
	a.Exec("update tracks set release_year = 1994 where title = 'Roads'")
	a.Exec("insert into genres (name) values ('trip hop'), ('electronic')")
	a.Exec("insert into track_genres (track_id, genre_id, votes) select t.id, g.id, 1 from tracks t, genres g where t.title <> 'Hyperballad' or g.name = 'electronic'")
	for kind, want := range map[stats.Kind]string{
		stats.Artists:   "Björk - 2 642000 0, Portishead - 2 305000 1, ",
		stats.Albums:    "Dummy Portishead 2 305000 1, Post Björk 2 642000 0, ",
		stats.Tracks:    "Hyperballad Björk 2 642000 0, Glory Box Portishead 1 0 1, Roads Portishead 1 305000 0, ",
		stats.Genres:    "electronic - 4 947000 1, trip hop - 2 305000 1, ",
		stats.Countries: "IS - 2 642000 0, ",
		stats.Years:     "1994 - 1 305000 0, ",
	} {
		items, err := stats.Top(t.Context(), a.Queries(), user, stats.Range{}, kind, 50, 0)
		if err != nil {
			t.Fatal(err)
		}
		got := ""
		for _, item := range items {
			artist := "-"
			if item.Artist != nil {
				artist = *item.Artist
			}
			got += fmt.Sprintf("%s %s %d %d %d, ", item.Name, artist, item.Plays, item.ListeningMs, item.UnknownDurationPlays)
			if (item.ID == nil) != (kind == stats.Countries) || kind == stats.Years && *item.ID != 1994 {
				t.Errorf("%s: id = %v", kind, item.ID)
			}
		}
		if got != want {
			t.Errorf("%s: got %q, want %q", kind, got, want)
		}
	}
	second, err := stats.Top(t.Context(), a.Queries(), user, stats.Range{}, stats.Tracks, 1, 1)
	if err != nil || len(second) != 1 || second[0].Name != "Glory Box" {
		t.Errorf("second = %+v, %v", second, err)
	}
}

func TestActivityIsBucketedInTheRequestedTimeZone(t *testing.T) {
	a := apptest.Start(t, nil)
	user := seed(t, a)
	for _, one := range []struct {
		kind     stats.BucketKind
		tz, want string
	}{
		{stats.Day, "UTC", "2026-01-01 1 321000 0, 2026-01-02 2 626000 0, 2026-01-04 1 0 1, "},
		{stats.Day, "America/Los_Angeles", "2026-01-01 2 642000 0, 2026-01-02 1 305000 0, 2026-01-04 1 0 1, "},
		// 2026-01-01 is a Thursday, so all four plays fall in the week of Monday 2025-12-29.
		{stats.Week, "UTC", "2025-12-29 4 947000 1, "},
		{stats.Month, "UTC", "2026-01 4 947000 1, "},
		{stats.HourOfDay, "UTC", "00 1 321000 0, 12 2 305000 1, 23 1 321000 0, "},
		{stats.Weekday, "UTC", "4 1 321000 0, 5 2 626000 0, 7 1 0 1, "},
	} {
		buckets, err := stats.Activity(t.Context(), a.Queries(), user, stats.Range{TZ: one.tz}, one.kind)
		if err != nil {
			t.Fatal(err)
		}
		got := ""
		for _, bucket := range buckets {
			got += fmt.Sprintf("%s %d %d %d, ", bucket.Bucket, bucket.Plays, bucket.ListeningMs, bucket.UnknownDurationPlays)
		}
		if got != one.want {
			t.Errorf("%s in %s: got %q, want %q", one.kind, one.tz, got, one.want)
		}
	}
}
