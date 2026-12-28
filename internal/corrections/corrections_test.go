package corrections_test

import (
	"fmt"
	"math/rand/v2"
	"testing"

	"github.com/fmtracker/femme/internal/apptest"
	"github.com/fmtracker/femme/internal/catalog"
	"github.com/fmtracker/femme/internal/corrections"
	"github.com/fmtracker/femme/internal/db"
	"github.com/fmtracker/femme/internal/scrobbles"
)

func TestAfterAnyCorrectionsOnePassOfTheRulesGivesTheNamesThatAreStored(t *testing.T) {
	a := apptest.Start(t, nil)
	random := rand.New(rand.NewPCG(12, 0))
	artists := []string{"A", "B", "C", "D"}
	titles := []string{"t", "u", "v"}
	for i := range 12 {
		user := a.User(fmt.Sprintf("any%d", i))
		for step := range 14 {
			items := make([]catalog.Submission, 12)
			for n := range items {
				items[n] = catalog.Submission{Artist: artists[n/3], Title: titles[n%3], Album: &titles[(n+step)%3], ListenedAt: 1_700_000_000 + int64(step*1000+n)}
			}
			outcomes, err := scrobbles.Submit(t.Context(), a.App, user, scrobbles.SourceNative, items)
			if err != nil {
				t.Fatal(err)
			}
			for n, outcome := range outcomes {
				if outcome != scrobbles.OutcomeAccepted {
					t.Fatalf("play %d is %s", n, outcome)
				}
			}
			kinds := catalog.Artists.Names()
			kind := catalog.Kind(kinds[random.IntN(len(kinds))])
			name := func() corrections.Name {
				name := corrections.Name{Artist: artists[random.IntN(4)]}
				if kind != catalog.Artists {
					name.Title = titles[random.IntN(3)]
				}
				return name
			}
			from, to := name(), name()
			if _, _, err := corrections.Add(t.Context(), a.App, user, kind, from, to); err != nil {
				t.Fatal(err)
			}

			// No rule leads to a replaced name, and titles go by artists that are not replaced.
			a.Expect(0, "select count(*) from corrections r join corrections s on r.user_id = s.user_id and r.kind = s.kind and r.to_artist = s.from_artist and r.to_title = s.from_title")
			a.Expect(0, "select count(*) from corrections r join corrections s on r.user_id = s.user_id and r.kind <> 'artists' and s.kind = 'artists' and s.from_artist in (r.from_artist, r.to_artist)")
			// Nothing stored has a replaced name.
			a.Expect(0, `select count(*) from scrobbles p join tracks x on x.id = p.track_id join artists a on a.id = x.artist_id left join albums al on al.id = p.album_id left join artists aa on aa.id = al.artist_id join corrections c on c.user_id = p.user_id
				and ((c.kind = 'artists' and c.from_artist in (a.name, aa.name)) or (c.kind = 'tracks' and c.from_artist = a.name and c.from_title = x.title) or (c.kind = 'albums' and c.from_artist = aa.name and c.from_title = al.title))`)
			if t.Failed() {
				t.Fatalf("after %s %v to %v", kind, from, to)
			}
		}
		a.Expect(14*12, "select count(*) from scrobbles where user_id = $1", user)
	}
}

func TestPlaySentWhileACorrectionIsDeletedIsNamedAgain(t *testing.T) {
	a := apptest.Start(t, nil)
	user := a.User("rio")
	other := a.User("sue")
	id, outcome, err := corrections.Add(t.Context(), a.App, user, catalog.Artists, corrections.Name{Artist: "Old"}, corrections.Name{Artist: "New"})
	if err != nil || outcome != corrections.OutcomeAdded {
		t.Fatal(outcome, err)
	}
	conn, err := a.Acquire(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Release()
	q := db.New(conn)
	rules, err := corrections.Load(t.Context(), q, user)
	if err != nil {
		t.Fatal(err)
	}
	for _, step := range []struct {
		user            int64
		removed, before bool
	}{{other, false, true}, {user, true, true}, {user, false, false}} {
		if locked, err := corrections.Lock(t.Context(), q, user, rules, nil); err != nil || locked != step.before {
			t.Errorf("locked %t, %v, want %t", locked, err, step.before)
		}
		if removed, err := corrections.Remove(t.Context(), conn, step.user, id); err != nil || removed != step.removed {
			t.Errorf("removed %t, %v, want %t", removed, err, step.removed)
		}
	}
}

func TestLimitCountsNewRulesOnly(t *testing.T) {
	a := apptest.Start(t, nil)
	user := a.User("ann")
	a.Exec("insert into corrections (user_id, kind, from_artist, from_title, to_artist, to_title) select $1, 'artists', 'From ' || n, '', 'To ' || n, '' from generate_series(1, $2::int) as n", user, int(a.Values().CorrectionsPerUser))
	for _, c := range []struct {
		from, to string
		want     corrections.Outcome
	}{
		{"another", "name", corrections.OutcomeFull},
		{"from 1", "Else", corrections.OutcomeAdded},
		{"SAME ", "same", corrections.OutcomeSameName},
	} {
		if _, outcome, err := corrections.Add(t.Context(), a.App, user, catalog.Artists, corrections.Name{Artist: c.from}, corrections.Name{Artist: c.to}); err != nil || outcome != c.want {
			t.Errorf("%s to %s: %s, %v, want %s", c.from, c.to, outcome, err, c.want)
		}
	}
}
