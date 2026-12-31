package scrobbles_test

import (
	"errors"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/fmtracker/femme/internal/apptest"
	"github.com/fmtracker/femme/internal/catalog"
	"github.com/fmtracker/femme/internal/corrections"
	"github.com/fmtracker/femme/internal/scrobbles"
)

func submit(t *testing.T, a *apptest.App, user int64, items ...catalog.Submission) []scrobbles.Outcome {
	t.Helper()
	outcomes, err := scrobbles.Submit(t.Context(), a.App, user, scrobbles.SourceNative, items)
	if err != nil {
		t.Fatal(err)
	}
	return outcomes
}

func expect(t *testing.T, got []scrobbles.Outcome, want ...scrobbles.Outcome) {
	t.Helper()
	if !slices.Equal(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
}

func TestPlayCountsAfterHalfTheTrackOrFourMinutesAndNeverFor30SecondsOrLess(t *testing.T) {
	a := apptest.Start(t, nil)
	user := a.User("ann")
	for i, c := range []struct {
		duration, played *int32
		want             scrobbles.Outcome
	}{
		{new(int32(30_000)), new(int32(30_000)), "too_short"},
		{new(int32(30_001)), new(int32(15_000)), "too_short"},
		{new(int32(30_001)), new(int32(15_001)), "accepted"},
		{new(int32(600_000)), new(int32(239_999)), "too_short"},
		{new(int32(600_000)), new(int32(240_000)), "accepted"},
		// With either duration unknown the player has already decided.
		{nil, new(int32(1)), "accepted"},
		{new(int32(10_000)), nil, "accepted"},
	} {
		expect(t, submit(t, a, user, catalog.Submission{Artist: "A", Title: "T", ListenedAt: 1_700_000_000 + int64(i), DurationMs: c.duration, PlayedMs: c.played}), c.want)
	}
	expect(t, submit(t, a, user, catalog.Submission{Artist: "A", Title: "T", ListenedAt: 1_700_000_100, DurationMs: new(int32(600_000)), PlayedMs: new(int32(1)), Rule: catalog.RuleClient}), "accepted")
}

func TestBadNamesAndImpossibleTimesAreReportedPerItem(t *testing.T) {
	a := apptest.Start(t, nil)
	now := time.Now().Unix()
	expect(t, submit(t, a, a.User("ben"),
		catalog.Submission{Artist: "  ", Title: "T", ListenedAt: 1_700_000_000},
		catalog.Submission{Artist: "A", Title: "line\nbreak", ListenedAt: 1_700_000_000},
		catalog.Submission{Artist: "A", Title: "\xff", ListenedAt: 1_700_000_000},
		catalog.Submission{Artist: "A", Title: strings.Repeat("x", 801), ListenedAt: 1_700_000_000},
		catalog.Submission{Artist: "A", Title: "T", ListenedAt: 1_033_430_399},
		catalog.Submission{Artist: "A", Title: "T", ListenedAt: 1_033_430_400},
		catalog.Submission{Artist: "A", Title: "T", ListenedAt: now + 700},
		catalog.Submission{Artist: "A", Title: "T", ListenedAt: now + 500},
	), "bad_artist", "bad_track", "bad_track", "bad_track", "too_old", "accepted", "too_new", "accepted")
	a.Expect(2, "select count(*) from scrobbles")
}

func TestInvalidOptionalValuesAreStoredAsNull(t *testing.T) {
	a := apptest.Start(t, nil)
	expect(t, submit(t, a, a.User("cat"), catalog.Submission{
		Artist: "A", Title: "T", Album: new(" "), ListenedAt: 1_700_000_000, DurationMs: new(int32(0)), PlayedMs: new(int32(86_400_001)), RecordingMbid: new("not-a-uuid"),
	}), "accepted")
	a.Expect(1, "select count(*) from scrobbles where duration_ms is null and played_ms is null and album_id is null")
	a.Expect(1, "select count(*) from tracks where mbid is null")
}

func TestPlaysOfOneBatchAreComparedWithTheOnesBeforeThem(t *testing.T) {
	a := apptest.Start(t, nil)
	user := a.User("dee")
	at := func(title string, seconds int64, slack int32) catalog.Submission {
		return catalog.Submission{Artist: "A", Title: title, ListenedAt: 1_700_000_000 + seconds, SlackS: slack}
	}
	expect(t, submit(t, a, user, at("One", 0, 0), at("Two", 0, 0), at("One", 0, 0), at("One", 20, 0)),
		"accepted", "accepted", "duplicate", "accepted")
	// The one at 1020 is not stored, so the one at 1040 is close to nothing.
	expect(t, submit(t, a, user, at("One", 1000, 29), at("One", 1020, 29), at("Two", 1020, 29), at("One", 1040, 29), at("One", 1011, 29)),
		"accepted", "duplicate", "accepted", "accepted", "duplicate")
	a.Expect(6, "select count(*) from scrobbles")
}

func TestSendingABatchAgainAddsNothing(t *testing.T) {
	a := apptest.Start(t, nil)
	user := a.User("dan")
	batch := []catalog.Submission{
		{Artist: "A", Title: "One", ListenedAt: 1_700_000_000},
		{Artist: "A", Title: "Two", ListenedAt: 1_700_000_300},
	}
	expect(t, submit(t, a, user, batch...), "accepted", "accepted")
	expect(t, submit(t, a, user, batch...), "duplicate", "duplicate")
	a.Expect(2, "select count(*) from scrobbles")
	a.Expect(1, "select count(*) from users where taste_dirty")
}

func TestDatabaseErrorInTheMiddleOfABatchStoresNothing(t *testing.T) {
	a := apptest.Start(t, nil)
	user := a.User("eve")
	a.Exec("create function boom() returns trigger language plpgsql as $$ begin raise exception 'boom'; end $$")
	a.Exec("create trigger boom before insert on scrobbles for each row when (new.client = 'boom') execute function boom()")
	if _, err := scrobbles.Submit(t.Context(), a.App, user, scrobbles.SourceNative, []catalog.Submission{
		{Artist: "A", Title: "One", ListenedAt: 1_700_000_000},
		{Artist: "A", Title: "Two", ListenedAt: 1_700_000_300, Client: new("boom")},
	}); err == nil {
		t.Error("no error")
	}
	a.Expect(0, "select count(*) from scrobbles")
	a.Expect(0, "select count(*) from users where taste_dirty")
}

func TestNowPlayingExpiresWithTheTrackWithinLimits(t *testing.T) {
	a := apptest.Start(t, nil)
	user := a.User("fay")
	for _, c := range []struct {
		duration *int32
		seconds  int64
	}{{new(int32(90_000)), 90}, {nil, 600}, {new(int32(86_400_000)), 21_600}} {
		if err := scrobbles.SetNowPlaying(t.Context(), a.App, user, catalog.Submission{Artist: "A", Title: "T", DurationMs: c.duration}); err != nil {
			t.Fatal(err)
		}
		a.Expect(c.seconds, "select round(extract(epoch from expires_at - started_at))::bigint from now_playing")
	}
	a.Expect(1, "select count(*) from now_playing")
	if err := scrobbles.SetNowPlaying(t.Context(), a.App, user, catalog.Submission{Artist: "", Title: "T"}); !errors.Is(err, scrobbles.ErrBadArtist) {
		t.Errorf("got %v", err)
	}
}

const waiting = "select count(*) from pg_stat_activity where datname = current_database() and wait_event_type = 'Lock'"

func TestPlaySentWhileACorrectionIsMadeDoesNotEscapeIt(t *testing.T) {
	a := apptest.Start(t, nil)
	user := a.User("rio")
	// Holding the user's row stops the batch after it looked up its names.
	holder, err := a.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Rollback(t.Context())
	exec := func(sql string) {
		t.Helper()
		if _, err := holder.Exec(t.Context(), sql, user); err != nil {
			t.Fatal(err)
		}
	}
	exec("select 1 from users where id = $1 for update")
	done := make(chan []scrobbles.Outcome)
	go func() {
		outcomes, err := scrobbles.Submit(t.Context(), a.App, user, scrobbles.SourceNative, []catalog.Submission{{Artist: "Old", Title: "T", ListenedAt: 1_700_000_000}})
		if err != nil {
			t.Error(err)
		}
		done <- outcomes
	}()
	for a.Count(waiting) == 0 {
		time.Sleep(5 * time.Millisecond)
	}
	// What corrections.Add does while it has the row.
	exec("insert into corrections (user_id, kind, from_artist, from_title, to_artist, to_title) values ($1, 'artists', 'Old', '', 'New', '')")
	exec("update users set corrections_version = corrections_version + 1 where id = $1")
	if err := holder.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	expect(t, <-done, "accepted")
	a.Expect(1, "select count(*) from scrobbles s join tracks t on t.id = s.track_id join artists a on a.id = t.artist_id where a.name = 'New'")
	a.Expect(0, "select count(*) from pg_locks where locktype = 'advisory' and database = (select oid from pg_database where datname = current_database())")
}

func TestBatchGetsItsTurnWhileCorrectionsKeepComing(t *testing.T) {
	a := apptest.Start(t, nil)
	user := a.User("tao")
	var done atomic.Bool
	var made atomic.Int32
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		for !done.Load() && made.Load() < 2000 {
			if _, _, err := corrections.Add(t.Context(), a.App, user, catalog.Artists, corrections.Name{Artist: "Old"}, corrections.Name{Artist: "New"}); err != nil {
				t.Error(err)
				return
			}
			made.Add(1)
		}
	}()
	items := make([]catalog.Submission, 500)
	for i := range items {
		items[i] = catalog.Submission{Artist: "Old", Title: "T", ListenedAt: 1_700_000_000 + int64(i)}
	}
	for made.Load() == 0 && !t.Failed() {
		time.Sleep(time.Millisecond)
	}
	outcomes, err := scrobbles.Submit(t.Context(), a.App, user, scrobbles.SourceNative, items)
	if n := made.Load(); n >= 2000 {
		t.Errorf("%d corrections went first", n)
	}
	done.Store(true)
	<-ended
	if err != nil {
		t.Fatal(err)
	}
	if i := slices.IndexFunc(outcomes, func(o scrobbles.Outcome) bool { return o != scrobbles.OutcomeAccepted }); i >= 0 {
		t.Errorf("item %d is %s", i, outcomes[i])
	}
	a.Expect(500, "select count(*) from scrobbles s join tracks t on t.id = s.track_id join artists a on a.id = t.artist_id where a.name = 'New'")
}

func TestAnEmptyListOfIDsDeletesNothing(t *testing.T) {
	a := apptest.Start(t, nil)
	user := a.User("uma")
	submit(t, a, user, catalog.Submission{Artist: "A", Title: "T", ListenedAt: 1_700_000_000})
	var none []int64
	if n, err := scrobbles.Delete(t.Context(), a.App, user, scrobbles.Filter{IDs: &none}); n != 0 || err != nil {
		t.Errorf("deleted %d, %v", n, err)
	}
	a.Expect(1, "select count(*) from scrobbles")
}
