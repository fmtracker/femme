package redirects_test

import (
	"testing"
	"time"

	"github.com/fmtracker/femme/internal/apptest"
	"github.com/fmtracker/femme/internal/catalog"
	"github.com/fmtracker/femme/internal/config"
	"github.com/fmtracker/femme/internal/corrections"
	"github.com/fmtracker/femme/internal/db"
	"github.com/fmtracker/femme/internal/enrich"
	"github.com/fmtracker/femme/internal/loves"
	"github.com/fmtracker/femme/internal/redirects"
	"github.com/fmtracker/femme/internal/scrobbles"
	"github.com/fmtracker/femme/internal/search"
)

const (
	kesha = "fab34286-0000-4000-8000-000000000001"
	other = "fab34286-0000-4000-8000-000000000002"
)

var aliases = []string{"KESHA", "Ke$ha", "Kesha Rose Sebert"}

func submit(t *testing.T, a *apptest.App, user int64, item catalog.Submission) {
	t.Helper()
	outcomes, err := scrobbles.Submit(t.Context(), a.App, user, scrobbles.SourceNative, []catalog.Submission{item})
	if err != nil {
		t.Fatal(err)
	}
	if outcomes[0] != scrobbles.OutcomeAccepted {
		t.Fatalf("%s - %s is %s", item.Artist, item.Title, outcomes[0])
	}
}

// play submits one play; an empty album is none.
func play(t *testing.T, a *apptest.App, user int64, artist, title, album string, at int64) {
	t.Helper()
	item := catalog.Submission{Artist: artist, Title: title, ListenedAt: at}
	if album != "" {
		item.Album = &album
	}
	submit(t, a, user, item)
}

func identify(a *apptest.App, name, mbid string) {
	a.Exec("update artists set mbid = $2 where name = $1", name, mbid)
}

func joinAs(t *testing.T, a *apptest.App, name string, others ...string) {
	t.Helper()
	conn, err := a.Acquire(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Release()
	if err := redirects.Join(t.Context(), conn, kesha, name, others); err != nil {
		t.Fatal(err)
	}
}

func join(t *testing.T, a *apptest.App) {
	t.Helper()
	joinAs(t, a, "Kesha", aliases...)
}

func split(t *testing.T, a *apptest.App, old int64, want bool) {
	t.Helper()
	conn, err := a.Acquire(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Release()
	if done, err := redirects.Split(t.Context(), conn, old); err != nil || done != want {
		t.Fatalf("split %t, %v, want %t", done, err, want)
	}
}

func correct(t *testing.T, a *apptest.App, user int64, kind catalog.Kind, from, to corrections.Name, want corrections.Outcome) {
	t.Helper()
	if _, outcome, err := corrections.Add(t.Context(), a.App, user, kind, from, to); err != nil || outcome != want {
		t.Fatalf("%v to %v: %s, %v, want %s", from, to, outcome, err, want)
	}
}

func artistID(a *apptest.App, name string) int64 {
	return a.Count("select id from artists where name = $1", name)
}

// plays are the names of the user's plays, oldest first, as "artist - title".
func plays(t *testing.T, a *apptest.App, user int64) string {
	t.Helper()
	var names string
	if err := a.Pool.QueryRow(t.Context(), `select coalesce(string_agg(a.name || ' - ' || t.title, ', ' order by s.listened_at, s.id), '')
		from scrobbles s join tracks t on t.id = s.track_id join artists a on a.id = t.artist_id where s.user_id = $1`, user).Scan(&names); err != nil {
		t.Fatal(err)
	}
	return names
}

func expectPlays(t *testing.T, a *apptest.App, user int64, want string) {
	t.Helper()
	if got := plays(t, a, user); got != want {
		t.Errorf("the plays are %q, want %q", got, want)
	}
}

func TestTwoNamesOfAnArtistBecomeOneForEveryoneWithEverythingTheyHad(t *testing.T) {
	a := apptest.Start(t, nil)
	ann, bob := a.User("ann"), a.User("bob")
	play(t, a, ann, "Ke$ha", "TiK ToK", "Animal", 1_700_000_000)
	play(t, a, ann, "Kesha", "Tik Tok", "Animal", 1_700_000_000)
	play(t, a, ann, "Kesha", "Praying", "", 1_700_001_000)
	play(t, a, bob, "Ke$ha", "TiK ToK", "Animal", 1_700_000_000)
	play(t, a, bob, "Ke$ha", "Blow", "", 1_700_002_000)
	play(t, a, bob, "Sasha", "Xpander", "", 1_700_003_000)
	old := artistID(a, "Ke$ha")
	blow := a.Count("select id from tracks where title = 'Blow'")
	a.Exec("insert into loves (user_id, kind, item_id) select $1::bigint, 'artists', id from artists where name in ('Ke$ha', 'Kesha')", ann)
	a.Exec("insert into loves (user_id, kind, item_id) select $1::bigint, 'tracks', id from tracks where title_key = 'tik tok'", bob)
	if err := scrobbles.SetNowPlaying(t.Context(), a.App, bob, catalog.Submission{Artist: "Ke$ha", Title: "TiK ToK"}); err != nil {
		t.Fatal(err)
	}
	identify(a, "Ke$ha", kesha)
	identify(a, "Kesha", kesha)
	a.Exec("insert into recommendations (user_id, kind, item_id, score, genre_ids) select $1::bigint, 'artists', id, 1, '{}' from artists", bob)
	a.Exec("insert into recommendations (user_id, kind, item_id, score, genre_ids) select $1::bigint, 'tracks', id, 1, '{}' from tracks where title_key in ('tik tok', 'xpander')", bob)
	a.Exec("update users set taste_dirty = false")
	join(t, a)
	// Kesha and Sasha; one Tik Tok and Xpander.
	a.Expect(2, "select count(*) from recommendations r join artists a on a.id = r.item_id where r.kind = 'artists'")
	a.Expect(2, "select count(*) from recommendations where kind = 'tracks'")

	// The play that ann had under both names counts once.
	expectPlays(t, a, ann, "Kesha - Tik Tok, Kesha - Praying")
	expectPlays(t, a, bob, "Kesha - Tik Tok, Kesha - Blow, Sasha - Xpander")
	a.Expect(1, "select count(*) from albums where title = 'Animal'")
	a.Expect(3, "select count(distinct s.album_id) + count(*) from scrobbles s where s.album_id is not null")
	a.Expect(1, "select count(*) from loves where kind = 'artists'")
	a.Expect(1, "select count(*) from loves where kind = 'tracks'")
	a.Expect(1, "select count(*) from now_playing p join tracks t on t.id = p.track_id join artists a on a.id = t.artist_id where a.name = 'Kesha'")
	a.Expect(2, "select count(*) from users where taste_dirty")
	a.Expect(blow, "select id from tracks where title = 'Blow'")

	// New plays and lookups by either name, and the old id.
	play(t, a, bob, "ke$HA", "Die Young", "", 1_700_004_000)
	a.Expect(0, "select count(*) from tracks t join artists a on a.id = t.artist_id where a.redirect_id is not null")
	right := artistID(a, "Kesha")
	if id, err := catalog.FollowArtist(t.Context(), a.Queries(), old); err != nil || id != right {
		t.Errorf("the old id leads to %d, %v, want %d", id, err, right)
	}
	for _, name := range []string{"Ke$ha", "kesha"} {
		if id, err := catalog.FindByName(t.Context(), a.Queries(), catalog.Artists, name, ""); err != nil || id == nil || *id != right {
			t.Errorf("%s leads to %v, %v, want %d", name, id, err, right)
		}
	}
	if id, err := catalog.FindByMbid(t.Context(), a.Queries(), catalog.Artists, kesha); err != nil || id == nil || *id != right {
		t.Errorf("the MusicBrainz id leads to %v, %v, want %d", id, err, right)
	}

	// Once joined, there is nothing left to do.
	join(t, a)
	expectPlays(t, a, ann, "Kesha - Tik Tok, Kesha - Praying")
	// Loving the artist by its old id loves the one that is left.
	conn, err := a.Acquire(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Release()
	if done, err := loves.Set(t.Context(), conn, bob, catalog.Artists, old, true, nil); err != nil || !done {
		t.Errorf("love refused: %v", err)
	}
	a.Expect(2, "select count(*) from loves l join artists a on a.id = l.item_id where l.kind = 'artists' and a.name = 'Kesha'")
}

func TestArtistsStayApartWithoutBothTheIDAndTheName(t *testing.T) {
	a := apptest.Start(t, nil)
	ann := a.User("ann")
	for i, artist := range []string{"Ke$ha", "Kesha", `Kesha "Rose" Sebert`, "Pitbull"} {
		play(t, a, ann, artist, "Song", "", 1_700_000_000+int64(i))
	}
	before := plays(t, a, ann)
	// An alias, but another artist. A shared id, but a name MusicBrainz does not list.
	identify(a, "Ke$ha", other)
	identify(a, "Kesha", kesha)
	identify(a, "Pitbull", kesha)
	join(t, a)
	expectPlays(t, a, ann, before)

	// The right name belongs to somebody else.
	a.Exec(`update artists set mbid = case when name = 'Kesha' then $1::uuid else $2::uuid end where name in ('Kesha', 'Ke$ha', 'Kesha "Rose" Sebert')`, other, kesha)
	join(t, a)
	expectPlays(t, a, ann, before)

	// Punctuation makes no difference to an alias.
	identify(a, "Kesha", kesha)
	identify(a, "Ke$ha", other)
	join(t, a)
	expectPlays(t, a, ann, "Ke$ha - Song, Kesha - Song, Kesha - Song, Pitbull - Song")
}

func TestTheRightNameIsAddedWhenOnlyOtherNamesAreHere(t *testing.T) {
	a := apptest.Start(t, nil)
	ann := a.User("ann")
	play(t, a, ann, "Ke$ha", "Blow", "", 1_700_000_000)
	identify(a, "Ke$ha", kesha)
	// One name alone is left as it is.
	join(t, a)
	expectPlays(t, a, ann, "Ke$ha - Blow")
	a.Exec("insert into artists (name, name_key, mbid) values ('K-e-s-h-a', 'k-e-s-h-a', $1)", kesha)
	join(t, a)
	expectPlays(t, a, ann, "Kesha - Blow")
}

func TestCorrectionsGoOnWorkingWhenTheirArtistIsJoined(t *testing.T) {
	a := apptest.Start(t, nil)
	ann, bob, eve := a.User("ann"), a.User("bob"), a.User("eve")
	users := []int64{ann, bob, eve}
	// Ann wants another name altogether, Bob the old one, and Eve another title.
	correct(t, a, ann, catalog.Artists, corrections.Name{Artist: "Ke$ha"}, corrections.Name{Artist: "K."}, "added")
	correct(t, a, bob, catalog.Artists, corrections.Name{Artist: "Kesha"}, corrections.Name{Artist: "Ke$ha"}, "added")
	correct(t, a, eve, catalog.Tracks, corrections.Name{Artist: "Ke$ha", Title: "Blow"}, corrections.Name{Artist: "Ke$ha", Title: "Blow!"}, "added")
	for _, user := range users {
		play(t, a, user, "Ke$ha", "Blow", "", 1_700_000_000)
		play(t, a, user, "Kesha", "Blow", "", 1_700_001_000)
	}
	identify(a, "Ke$ha", kesha)
	identify(a, "Kesha", kesha)
	join(t, a)
	expectPlays(t, a, ann, "K. - Blow, K. - Blow")
	expectPlays(t, a, bob, "Kesha - Blow, Kesha - Blow")
	expectPlays(t, a, eve, "Kesha - Blow!, Kesha - Blow!")
	// The same for whichever name a player sends.
	for _, user := range users {
		play(t, a, user, "Ke$ha", "Blow", "", 1_700_002_000)
		play(t, a, user, "Kesha", "Blow", "", 1_700_003_000)
	}
	expectPlays(t, a, ann, "K. - Blow, K. - Blow, K. - Blow, K. - Blow")
	expectPlays(t, a, bob, "Kesha - Blow, Kesha - Blow, Kesha - Blow, Kesha - Blow")
	expectPlays(t, a, eve, "Kesha - Blow!, Kesha - Blow!, Kesha - Blow!, Kesha - Blow!")
	// The two names are the same name now, and either can be corrected.
	correct(t, a, bob, catalog.Artists, corrections.Name{Artist: "Ke$ha"}, corrections.Name{Artist: "Kesha"}, "same_name")
	correct(t, a, bob, catalog.Artists, corrections.Name{Artist: "Ke$ha"}, corrections.Name{Artist: "Mine"}, "added")
	expectPlays(t, a, bob, "Mine - Blow, Mine - Blow, Mine - Blow, Mine - Blow")
}

func TestPlayNamedBeforeItsArtistWasJoinedIsNamedAgain(t *testing.T) {
	a := apptest.Start(t, nil)
	ann := a.User("ann")
	play(t, a, ann, "Ke$ha", "Song", "", 1_700_000_000)
	play(t, a, ann, "Kesha", "Song", "", 1_700_001_000)
	conn, err := a.Acquire(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Release()
	q := db.New(conn)
	load := func(user int64) corrections.State {
		t.Helper()
		rules, err := corrections.Load(t.Context(), q, user)
		if err != nil {
			t.Fatal(err)
		}
		return rules
	}
	expectLock := func(want bool, user int64, rules corrections.State, artists []int64) {
		t.Helper()
		if locked, err := corrections.Lock(t.Context(), q, user, rules, artists); err != nil || locked != want {
			t.Errorf("user %d: locked %t, %v, want %t", user, locked, err, want)
		}
	}
	anns := load(ann)
	expectLock(true, ann, anns, nil)
	// Bob is about to store his first play of it, and Cat has a rule for the right name.
	bob, cat := a.User("bob"), a.User("cat")
	bobs := load(bob)
	ids, err := catalog.Resolve(t.Context(), q, catalog.Submission{Artist: "Ke$ha", Title: "Song"})
	if err != nil {
		t.Fatal(err)
	}
	expectLock(true, bob, bobs, ids.Artists[:])
	a.Exec("insert into corrections (user_id, kind, from_artist, from_title, to_artist, to_title) values ($1, 'artists', 'Kesha', '', 'K', '')", cat)
	cats := load(cat)
	identify(a, "Ke$ha", kesha)
	identify(a, "Kesha", kesha)
	join(t, a)
	expectLock(false, ann, anns, nil)
	expectLock(false, bob, bobs, ids.Artists[:])
	expectLock(false, cat, cats, nil)
}

func TestJoiningArtistsHoldsUpNobodyWhoHasNothingOfThem(t *testing.T) {
	a := apptest.Start(t, nil)
	ann, bob := a.User("ann"), a.User("bob")
	play(t, a, ann, "Ke$ha", "Song", "", 1_700_000_000)
	play(t, a, ann, "Kesha", "Song", "", 1_700_001_000)
	identify(a, "Ke$ha", kesha)
	identify(a, "Kesha", kesha)
	// Stops the join halfway.
	holder, err := a.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Rollback(t.Context())
	if _, err := holder.Exec(t.Context(), "select 1 from scrobbles for update"); err != nil {
		t.Fatal(err)
	}
	joined := make(chan error)
	go func() {
		conn, err := a.Acquire(t.Context())
		if err == nil {
			err = redirects.Join(t.Context(), conn, kesha, "Kesha", aliases)
			conn.Release()
		}
		joined <- err
	}()
	for a.Count("select count(*) from pg_stat_activity where datname = current_database() and wait_event_type = 'Lock'") == 0 {
		time.Sleep(5 * time.Millisecond)
	}
	if _, err := a.Pool.Exec(t.Context(), "select 1 from users where id = $1 for update nowait", ann); err == nil {
		t.Error("ann is free")
	}
	if _, err := a.Pool.Exec(t.Context(), "select 1 from users where id = $1 for update nowait", bob); err != nil {
		t.Error(err)
	} else {
		play(t, a, bob, "Sasha", "Xpander", "", 1_700_002_000)
	}
	if err := holder.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := <-joined; err != nil {
		t.Fatal(err)
	}
	expectPlays(t, a, ann, "Kesha - Song, Kesha - Song")
}

func TestPlaysSentWhileArtistsAreJoinedDoNotStayBehind(t *testing.T) {
	a := apptest.Start(t, nil)
	ann := a.User("ann")
	play(t, a, ann, "Ke$ha", "Song 0", "", 1_600_000_000)
	play(t, a, ann, "Kesha", "Song 0", "", 1_600_000_001)
	sent := make(chan struct{})
	go func() {
		defer close(sent)
		for i := range int64(60) {
			if _, err := scrobbles.Submit(t.Context(), a.App, ann, scrobbles.SourceNative, []catalog.Submission{
				{Artist: "Ke$ha", Title: "Song 0", ListenedAt: 1_700_000_000 + i},
				{Artist: "Ke$ha", Title: "Song 1", ListenedAt: 1_700_100_000 + i},
			}); err != nil {
				t.Error(err)
			}
		}
	}()
	time.Sleep(40 * time.Millisecond)
	identify(a, "Ke$ha", kesha)
	identify(a, "Kesha", kesha)
	join(t, a)
	<-sent
	a.Expect(122, "select count(*) from scrobbles")
	a.Expect(122, "select count(*) from scrobbles s join tracks t on t.id = s.track_id join artists a on a.id = t.artist_id where a.name = 'Kesha'")
}

func enricher(t *testing.T, routes ...apptest.Route) (*apptest.App, func(ticks int)) {
	server := apptest.StartUpstream(t, append([]apptest.Route{{Match: "/ws/2/genre/all", Body: `{"genres":[],"genre-count":0}`}}, routes...)...)
	a := apptest.Start(t, func(c *config.Config) { c.MBPublicURL = server.URL })
	e := enrich.New(a.App)
	return a, func(ticks int) {
		t.Helper()
		for range ticks {
			if _, err := e.Tick(t.Context()); err != nil {
				t.Fatal(err)
			}
		}
	}
}

func TestAliasesOfMusicBrainzJoinArtistsAsTheyAreLookedUp(t *testing.T) {
	a, tick := enricher(t,
		apptest.Route{Match: "/ws/2/artist/" + kesha + "?inc=aliases+genres&", Body: `{"id":"` + kesha + `","name":"Kesha","country":"US","genres":[{"name":"dance-pop","count":3}],"aliases":[{"name":"Ke$ha","type":"Artist name"}]}`},
		// Merged into the other one on MusicBrainz.
		apptest.Route{Match: "/ws/2/artist/" + other, Body: `{"id":"` + kesha + `","name":"Kesha","country":"US","genres":[],"aliases":[{"name":"Ke$ha"},{"name":"Kesha Rose Sebert"}]}`},
	)
	ann := a.User("ann")
	play(t, a, ann, "Ke$ha", "Blow", "", 1_700_000_000)
	play(t, a, ann, "Kesha", "Praying", "", 1_700_001_000)
	play(t, a, ann, "Kesha Rose Sebert", "Demo", "", 1_700_002_000)
	a.Exec("update tracks set enrich_state = 'done'")
	a.Exec("update artists set enrich_state = 'pending', mbid = case when name = 'Kesha Rose Sebert' then $2::uuid else $1::uuid end", kesha, other)
	tick(8)
	expectPlays(t, a, ann, "Kesha - Blow, Kesha - Praying, Kesha - Demo")
	a.Expect(1, "select count(*) from artists where redirect_id is null and country = 'US' and enrich_state = 'done'")
	a.Expect(0, "select count(*) from artists where enrich_state <> 'done'")
}

func TestArtistsJoinedByMistakeCanBeSplitForGood(t *testing.T) {
	a, tick := enricher(t, apptest.Route{Match: "/ws/2/artist/", Body: `{"id":"` + kesha + `","name":"Kesha","genres":[],"aliases":[{"name":"Ke$ha"}]}`})
	ann, bob := a.User("ann"), a.User("bob")
	play(t, a, ann, "Ke$ha", "Both", "Album", 1_700_000_000)
	play(t, a, ann, "Ke$ha", "Old", "Album", 1_700_001_000)
	play(t, a, ann, "Kesha", "Both", "Album", 1_700_002_000)
	play(t, a, bob, "Kesha", "New", "", 1_700_003_000)
	play(t, a, bob, "Ke$ha", "Both", "", 1_700_004_000)
	a.Exec("insert into loves (user_id, kind, item_id) select $1::bigint, 'artists', id from artists where name = 'Ke$ha'", ann)
	a.Exec("insert into loves (user_id, kind, item_id) select $1::bigint, 'tracks', t.id from tracks t join artists a on a.id = t.artist_id where a.name = 'Ke$ha'", ann)
	a.Exec("update tracks set enrich_state = 'done'")
	a.Exec("update artists set enrich_state = 'pending', mbid = $1", kesha)
	old := artistID(a, "Ke$ha")
	tick(5)
	expectPlays(t, a, ann, "Kesha - Both, Kesha - Old, Kesha - Both")
	play(t, a, ann, "Ke$ha", "Old", "Album", 1_700_005_000)
	// Bob moves one of his elsewhere.
	a.Exec("update scrobbles set track_id = (select id from tracks where title = 'New') where user_id = $1 and listened_at = to_timestamp(1700004000)", bob)

	split(t, a, old, true)
	split(t, a, old, false)
	const apart = "Ke$ha - Both, Ke$ha - Old, Kesha - Both, Kesha - Old"
	expectPlays(t, a, ann, apart)
	expectPlays(t, a, bob, "Kesha - New, Kesha - New")
	// The last came later and stays.
	a.Expect(2, "select count(*) from scrobbles s join albums al on al.id = s.album_id join artists a on a.id = al.artist_id where a.name = 'Ke$ha'")
	a.Expect(3, "select count(*) from loves l left join tracks t on l.kind = 'tracks' and t.id = l.item_id join artists a on a.id = coalesce(t.artist_id, l.item_id) where a.name = 'Ke$ha'")
	play(t, a, bob, "Ke$ha", "Both", "", 1_700_006_000)

	// Neither the worker nor the other artist joins them again.
	a.Exec("update tracks set enrich_state = 'done'")
	a.Exec("update artists set enrich_state = 'pending', enrich_after = now()")
	tick(5)
	a.Expect(0, "select count(*) from artists where enrich_state <> 'done' or redirect_id is not null")
	expectPlays(t, a, ann, apart)
	expectPlays(t, a, bob, "Kesha - New, Kesha - New, Ke$ha - Both")
}

func TestEachOfSeveralJoinedNamesGetsItsOwnPlaysBackInAnyOrder(t *testing.T) {
	// The second time, one name is joined to the other before both are joined to the third.
	for _, steps := range []bool{false, true} {
		for _, order := range [][]string{{"Ke$ha", "K3sha"}, {"K3sha", "Ke$ha"}} {
			a := apptest.Start(t, nil)
			ann, bob, eve := a.User("ann"), a.User("bob"), a.User("eve")
			play(t, a, ann, "Ke$ha", "Blow", "Animal", 1_700_000_000)
			play(t, a, bob, "K3sha", "Blow", "", 1_700_000_000)
			play(t, a, eve, "Kesha", "Blow", "Animal", 1_700_000_000)
			// Its track and its album came under two different names.
			submit(t, a, eve, catalog.Submission{Artist: "Ke$ha", Title: "Blow", Album: new("Animal"), AlbumArtist: new("K3sha"), ListenedAt: 1_700_001_000})
			ids := []int64{artistID(a, order[0]), artistID(a, order[1])}
			a.Exec("update artists set mbid = $1", kesha)
			if steps {
				joinAs(t, a, "K3sha", "Ke$ha")
			}
			joinAs(t, a, "Kesha", "Ke$ha", "K3sha")
			expectPlays(t, a, ann, "Kesha - Blow")
			expectPlays(t, a, bob, "Kesha - Blow")

			for _, old := range ids {
				split(t, a, old, true)
			}
			expectPlays(t, a, ann, "Ke$ha - Blow")
			expectPlays(t, a, bob, "K3sha - Blow")
			expectPlays(t, a, eve, "Kesha - Blow, Ke$ha - Blow")
			for _, name := range []string{"Ke$ha", "K3sha", "Kesha"} {
				a.Expect(1, "select count(*) from scrobbles s join albums al on al.id = s.album_id join artists a on a.id = al.artist_id where a.name = $1", name)
			}

			// Not even when MusicBrainz makes one of them the right name.
			joinAs(t, a, "Ke$ha", "Kesha", "K3sha")
			a.Expect(0, "select count(*) from artists where redirect_id is not null")
		}
	}
}

func TestRuleForTheRightNameReachesThePlaysThatComeFromTheOtherOne(t *testing.T) {
	a := apptest.Start(t, nil)
	ann, bob := a.User("ann"), a.User("bob")
	correct(t, a, ann, catalog.Artists, corrections.Name{Artist: "Kesha"}, corrections.Name{Artist: "K."}, "added")
	correct(t, a, bob, catalog.Tracks, corrections.Name{Artist: "Kesha", Title: "Blow"}, corrections.Name{Artist: "Kesha", Title: "Blow!"}, "added")
	play(t, a, ann, "Ke$ha", "Blow", "", 1_700_000_000)
	play(t, a, bob, "Ke$ha", "Blow", "", 1_700_000_000)
	a.Exec("insert into artists (name, name_key) values ('Kesha', 'kesha') on conflict do nothing")
	a.Exec("update artists set mbid = $1", kesha)
	join(t, a)
	expectPlays(t, a, ann, "K. - Blow")
	expectPlays(t, a, bob, "Kesha - Blow!")
	// As if it had been cut short before the rules were applied.
	a.Exec("update scrobbles set track_id = (select t.id from tracks t join artists a on a.id = t.artist_id where a.name = 'Kesha' and t.title = 'Blow') where user_id = $1", ann)
	expectPlays(t, a, ann, "Kesha - Blow")
	join(t, a)
	expectPlays(t, a, ann, "K. - Blow")
}

func TestOldNameAndIDAreFollowedWhenSearchingAndDeleting(t *testing.T) {
	a := apptest.Start(t, nil)
	ann := a.User("ann")
	play(t, a, ann, "Ke$ha", "Blow", "Animal", 1_700_000_000)
	play(t, a, ann, "Kesha", "Blow", "", 1_700_000_000)
	play(t, a, ann, "Ke$ha Tribute", "Cover", "", 1_700_001_000)
	old := artistID(a, "Ke$ha")
	identify(a, "Ke$ha", kesha)
	identify(a, "Kesha", kesha)
	join(t, a)
	// The one play kept has the album that only the other had.
	a.Expect(1, "select count(*) from scrobbles where album_id is not null")
	hits, err := search.Search(t.Context(), a.Queries(), catalog.Artists, "Ke$ha", nil, 1, 0)
	if err != nil || len(hits) != 1 || hits[0].Name != "Kesha" {
		t.Errorf("found %v, %v", hits, err)
	}
	// A play that was named while the artists were joined can leave this behind.
	a.Exec("insert into tracks (artist_id, title, title_key) values ($1, 'Blow', 'blow')", old)
	if hits, err = search.Search(t.Context(), a.Queries(), catalog.Tracks, "blow", nil, 10, 0); err != nil || len(hits) != 1 {
		t.Errorf("found %v, %v", hits, err)
	}
	if n, err := scrobbles.Delete(t.Context(), a.App, ann, scrobbles.Filter{Artist: &old}); err != nil || n != 1 {
		t.Errorf("deleted %d, %v", n, err)
	}
	expectPlays(t, a, ann, "Ke$ha Tribute - Cover")
}

func TestSplitGivesBackThePlaysThatAUsersOwnRulesRenamed(t *testing.T) {
	for _, rule := range []struct {
		kind     catalog.Kind
		from, to corrections.Name
	}{
		{catalog.Artists, corrections.Name{Artist: "Kesha"}, corrections.Name{Artist: "K."}},
		{catalog.Tracks, corrections.Name{Artist: "Kesha", Title: "Blow"}, corrections.Name{Artist: "Kesha", Title: "Blow (clean)"}},
		{catalog.Albums, corrections.Name{Artist: "Kesha", Title: "Animal"}, corrections.Name{Artist: "Kesha", Title: "Animal (Deluxe)"}},
	} {
		a := apptest.Start(t, nil)
		ann := a.User("ann")
		correct(t, a, ann, rule.kind, rule.from, rule.to, "added")
		play(t, a, ann, "Ke$ha", "Blow", "Animal", 1_700_000_000)
		old := artistID(a, "Ke$ha")
		a.Exec("insert into artists (name, name_key) values ('Kesha', 'kesha') on conflict do nothing")
		a.Exec("update artists set mbid = $1", kesha)
		join(t, a)
		split(t, a, old, true)
		expectPlays(t, a, ann, "Ke$ha - Blow")
		a.Expect(1, "select count(*) from scrobbles s join albums al on al.id = s.album_id join artists a on a.id = al.artist_id where a.name = 'Ke$ha' and al.title = 'Animal'")
	}
}
