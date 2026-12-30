package taste_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/fmtracker/femme/internal/apptest"
	"github.com/fmtracker/femme/internal/catalog"
	"github.com/fmtracker/femme/internal/scrobbles"
	"github.com/fmtracker/femme/internal/taste"
)

// listen stores times recent plays of one track per artist name; the track is named after the artist.
func listen(t *testing.T, a *apptest.App, user int64, times int, artists ...string) {
	t.Helper()
	start := time.Now().Unix() - 100_000
	var items []catalog.Submission
	for _, artist := range artists {
		for i := range times {
			items = append(items, catalog.Submission{Artist: artist, Title: artist + " song", ListenedAt: start + int64(i)})
		}
	}
	if _, err := scrobbles.Submit(t.Context(), a.App, user, scrobbles.SourceNative, items); err != nil {
		t.Fatal(err)
	}
}

// catalogue creates the artist and its "<name> song", and gives both the genre.
func catalogue(t *testing.T, a *apptest.App, artist, genre string) {
	t.Helper()
	found, err := catalog.Resolve(t.Context(), a.Queries(), catalog.Submission{Artist: artist, Title: artist + " song"})
	if err != nil {
		t.Fatal(err)
	}
	a.Exec("insert into genres (name) values ($1) on conflict do nothing", genre)
	a.Exec("insert into track_genres select $1, id, 3 from genres where name = $2", found.TrackID, genre)
	a.Exec("insert into artist_genres select t.artist_id, g.id, 3 from tracks t, genres g where t.id = $1 and g.name = $2", found.TrackID, genre)
}

// xyz makes X and Y rock, and Z jazz.
func xyz(t *testing.T, a *apptest.App) {
	t.Helper()
	catalogue(t, a, "X", "rock")
	catalogue(t, a, "Y", "rock")
	catalogue(t, a, "Z", "jazz")
}

func refresh(t *testing.T, a *apptest.App, users ...int64) {
	t.Helper()
	for _, user := range users {
		if err := taste.Refresh(t.Context(), a.App, user); err != nil {
			t.Fatal(err)
		}
	}
}

func refreshDue(t *testing.T, a *apptest.App, want bool) {
	t.Helper()
	if got, err := taste.RefreshDue(t.Context(), a.App); err != nil || got != want {
		t.Fatalf("refreshed = %t, %v", got, err)
	}
}

// expectShared compares two users; want is below 0 for no percentage.
func expectShared(t *testing.T, a *apptest.App, one, other int64, want float64) {
	t.Helper()
	got, err := taste.Similarity(t.Context(), a.Queries(), one, other)
	if err != nil {
		t.Fatal(err)
	}
	if got == nil && want >= 0 || got != nil && *got != want {
		t.Errorf("shared taste = %v, want %v", got, want)
	}
}

func TestSharedTasteMatchesTheHandWorkedPercentages(t *testing.T) {
	a := apptest.Start(t, nil)
	xyz(t, a)
	one, two, twin, stranger := a.User("aaa"), a.User("bbb"), a.User("twin"), a.User("stranger")
	listen(t, a, one, 10, "X", "Y")
	listen(t, a, two, 10, "X", "Z")
	listen(t, a, twin, 10, "X", "Y")
	catalogue(t, a, "W", "polka")
	listen(t, a, stranger, 20, "W")

	// Artists: one of two shared, cosine 0.5. Genres: (rock) against (rock, jazz), cosine 0.7071.
	// 100 * (0.6 * 0.5 + 0.4 * 0.7071) = 58.3
	expectShared(t, a, one, two, 58.3)
	expectShared(t, a, two, one, 58.3)
	expectShared(t, a, one, twin, 100)
	expectShared(t, a, one, stranger, 0)

	refresh(t, a, one, two, twin, stranger, one)
	a.Expect(2, "select count(*) from user_neighbours where user_id = $1", one)
	a.Expect(1000, "select round(score::numeric, 1) * 10 from user_neighbours where user_id = $1 and neighbour_id = $2", one, twin)
	a.Expect(583, "select round(score::numeric, 1) * 10 from user_neighbours where user_id = $1 and neighbour_id = $2", one, two)
}

func TestWithoutGenresTheArtistsDecide(t *testing.T) {
	a := apptest.Start(t, nil)
	one, two, newcomer := a.User("cara"), a.User("cody"), a.User("new")
	listen(t, a, one, 10, "X", "Y")
	listen(t, a, two, 10, "X", "Z")
	listen(t, a, newcomer, 19, "X")
	expectShared(t, a, one, two, 50)
	// Under 20 plays there is no percentage.
	expectShared(t, a, one, newcomer, -1)
	expectShared(t, a, newcomer, two, -1)
}

func TestADirtyUserIsRefreshedAtMostOnceAnHour(t *testing.T) {
	a := apptest.Start(t, nil)
	user := a.User("emil")
	listen(t, a, user, 20, "X")
	refreshDue(t, a, true)
	a.Expect(1, "select count(*) from user_artist_taste")
	refreshDue(t, a, false)
	listen(t, a, user, 1, "Y")
	refreshDue(t, a, false)
	a.Exec("update users set taste_refreshed_at = now() - interval '61 minutes'")
	refreshDue(t, a, true)
	a.Expect(2, "select count(*) from user_artist_taste")
	if err := taste.Refresh(t.Context(), a.App, user+1); err != nil {
		t.Errorf("a user who is gone: %v", err)
	}
}

const recommended = `select count(*) from recommendations r left join artists a on r.kind = 'artists' and a.id = r.item_id
	left join tracks t on r.kind = 'tracks' and t.id = r.item_id where r.user_id = $1 and r.kind = $2 and coalesce(a.name, t.title) = $3 and r.score = $4::real`

func TestARockListenerIsOfferedTheUnheardRockArtist(t *testing.T) {
	a := apptest.Start(t, nil)
	catalogue(t, a, "Played", "rock")
	catalogue(t, a, "Unheard Jazz", "jazz")
	catalogue(t, a, "Unheard Rock", "rock")
	user := a.User("finn")
	listen(t, a, user, 20, "Played")
	refresh(t, a, user)
	a.Expect(2, "select count(*) from recommendations")
	a.Expect(1, recommended, user, "artists", "Unheard Rock", 1)
	a.Expect(1, recommended, user, "tracks", "Unheard Rock song", 1)
	a.Expect(2, "select count(*) from recommendations r join genres g on r.genre_ids = array[g.id] where g.name = 'rock'")
}

func TestNeighboursAddWhatTheyPlayUnlessTheyArePrivate(t *testing.T) {
	a := apptest.Start(t, nil)
	catalogue(t, a, "Shared", "rock")
	catalogue(t, a, "Theirs", "jazz")
	user, other := a.User("gwen"), a.User("hugo")
	listen(t, a, user, 20, "Shared")
	listen(t, a, other, 20, "Shared", "Theirs")
	refresh(t, a, other, user)
	// No genre in common, and the only neighbour's favourite: the mean of 0 and 1.
	a.Expect(2, "select count(*) from recommendations where user_id = $1", user)
	a.Expect(1, recommended, user, "artists", "Theirs", 0.5)
	a.Expect(1, recommended, user, "tracks", "Theirs song", 0.5)

	a.Exec("update users set is_private = true where id = $1", other)
	refresh(t, a, user)
	a.Expect(0, "select count(*) from recommendations where user_id = $1", user)
	a.Expect(0, "select count(*) from user_neighbours where user_id = $1", user)
	// A private user has no neighbours either.
	refresh(t, a, other)
	a.Expect(0, "select count(*) from user_neighbours")
}

func TestAUserWhoseRefreshFailsDoesNotHoldUpTheOthers(t *testing.T) {
	a := apptest.Start(t, nil)
	listen(t, a, a.User("mina"), 20, "X")
	a.Exec("create function boom() returns trigger language plpgsql as $$ begin raise exception 'boom'; end $$")
	a.Exec("create trigger boom before insert on user_artist_taste for each row execute function boom()")
	if done, err := taste.RefreshDue(t.Context(), a.App); done || err == nil {
		t.Fatalf("refreshed = %t, %v", done, err)
	}
	refreshDue(t, a, false)
}

func TestStoppingAWorkerDuringARefreshIsNotAFailedRefresh(t *testing.T) {
	a := apptest.Start(t, nil)
	user := a.User("hana")
	listen(t, a, user, 1, "X")
	// Setting a user aside after a failure breaks this rule; a refresh does not.
	a.Exec("alter table users add check (not taste_dirty or taste_refreshed_at is null)")
	// Holding the user's row stops the refresh midway.
	holder, err := a.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.Rollback(context.Background()) }()
	if _, err := holder.Exec(t.Context(), "select 1 from users where id = $1 for update", user); err != nil {
		t.Fatal(err)
	}
	ctx, stop := context.WithCancel(t.Context())
	refreshing := make(chan error)
	go func() {
		_, err := taste.RefreshDue(ctx, a.App)
		refreshing <- err
	}()
	for a.Count("select count(*) from pg_stat_activity where datname = current_database() and wait_event_type = 'Lock'") == 0 {
		time.Sleep(5 * time.Millisecond)
	}
	stop()
	if err := <-refreshing; !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v", err)
	}
	a.Expect(1, "select count(*) from users where taste_dirty and taste_refreshed_at is null")
}

func TestBadgesTellTheStepsReachedAndWhoWasEarly(t *testing.T) {
	a := apptest.Start(t, nil)
	xyz(t, a)
	first, late := a.User("first"), a.User("late")
	badge := "select coalesce(max(value), 0) from badges where user_id = $1 and kind = $2"
	// plays gives a user that many plays of the artist's song, one each day backwards.
	plays := func(user int64, artist string, times int) {
		t.Helper()
		a.Exec(`insert into scrobbles (user_id, track_id, listened_at, source)
			select $1, t.id, timestamptz '2020-06-01 12:00Z' - n * interval '1 day', 'native' from tracks t, generate_series(1, $3::int) n where t.title = $2 || ' song'`, user, artist, times)
	}
	plays(first, "X", 99)
	refresh(t, a, first)
	a.Expect(30, badge, first, "streak")
	plays(first, "Y", 100)
	refresh(t, a, first)
	a.Expect(100, badge, first, "streak")
	a.Expect(0, badge, first, "devoted")

	// 99 others are not enough, and a private one does not count.
	a.Exec("insert into users (username, username_key, password_hash, is_private) select 'fan' || n, 'fan' || n, 'unused', n = 100 from generate_series(1, 100) n")
	a.Exec(`insert into scrobbles (user_id, track_id, listened_at, source)
		select u.id, t.id, '2001-01-01', 'native' from users u, tracks t where u.username like 'fan%' and t.title = 'X song'`)
	refresh(t, a, first)
	a.Expect(0, badge, first, "early")
	a.Exec("update users set is_private = false")
	plays(late, "X", 600)
	refresh(t, a, first, late)
	// The others claim to have played it in 2001, but their plays arrived later.
	a.Expect(1, badge, first, "early")
	a.Expect(0, badge, late, "early")
	a.Expect(500, badge, late, "devoted")
	a.Expect(365, badge, late, "streak")
	a.Expect(1, "select count(*) from badges b join artists a on a.id = b.artist_id where b.kind = 'early' and a.name = 'X'")

	a.Exec("delete from scrobbles where user_id = $1", first)
	refresh(t, a, first)
	a.Expect(0, "select count(*) from badges where user_id = $1", first)
}
