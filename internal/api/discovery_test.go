package api

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/fmtracker/femme/internal/apptest"
	"github.com/fmtracker/femme/internal/auth"
	"github.com/fmtracker/femme/internal/catalog"
	"github.com/fmtracker/femme/internal/scrobbles"
	"github.com/fmtracker/femme/internal/taste"
)

// tasteApp serves an App whose users have a taste.
type tasteApp struct {
	*apptest.App
	t   *testing.T
	url string
	// start is when the first play of each listen was. It stays the same, so that listening again repeats plays.
	start int64
}

type tasteUser struct {
	id    int64
	token string
}

func startTaste(t *testing.T) *tasteApp {
	a := apptest.Start(t, nil)
	server := httptest.NewServer(New(a.App).Handler)
	t.Cleanup(server.Close)
	return &tasteApp{a, t, server.URL, time.Now().Unix() - 100_000}
}

func (a *tasteApp) user(name string) tasteUser {
	a.t.Helper()
	id := a.User(name)
	token, err := auth.CreateToken(a.t.Context(), a.Queries(), id, auth.TokenSession, nil)
	if err != nil {
		a.t.Fatal(err)
	}
	return tasteUser{id, token.Text}
}

func (a *tasteApp) request(user tasteUser, method, path, body string) (int, string) {
	request, err := http.NewRequest(method, a.url+path, strings.NewReader(body))
	if err != nil {
		a.t.Error(err)
		return 0, ""
	}
	request.Header.Set("Authorization", "Bearer "+user.token)
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		a.t.Error(err)
		return 0, ""
	}
	defer func() { _ = response.Body.Close() }()
	data, err := io.ReadAll(response.Body)
	if err != nil {
		a.t.Error(err)
	}
	return response.StatusCode, string(data)
}

func (a *tasteApp) expect(user tasteUser, path string, status int, want string) {
	a.t.Helper()
	if got, body := a.request(user, http.MethodGet, path, ""); got != status || body != want {
		a.t.Errorf("%s: %d %s, want %d %s", path, got, body, status, want)
	}
}

// goPrivate can run beside other work.
func (a *tasteApp) goPrivate(user tasteUser) int {
	status, _ := a.request(user, http.MethodPatch, "/v1/me", `{"is_private":true}`)
	return status
}

// listen stores plays of the song of each artist.
func (a *tasteApp) listen(user tasteUser, times int, artists ...string) {
	a.t.Helper()
	var items []catalog.Submission
	for _, artist := range artists {
		for i := range times {
			items = append(items, catalog.Submission{Artist: artist, Title: artist + " song", ListenedAt: a.start + int64(i)})
		}
	}
	if _, err := scrobbles.Submit(a.t.Context(), a.App.App, user.id, scrobbles.SourceNative, items); err != nil {
		a.t.Fatal(err)
	}
}

// catalogue creates the artist and its song, and gives both the genre.
func (a *tasteApp) catalogue(artist, genre string) {
	a.t.Helper()
	found, err := catalog.Resolve(a.t.Context(), a.Queries(), catalog.Submission{Artist: artist, Title: artist + " song"})
	if err != nil {
		a.t.Fatal(err)
	}
	a.Exec("insert into genres (name) values ($1) on conflict do nothing", genre)
	a.Exec("insert into track_genres select $1, id, 3 from genres where name = $2", found.TrackID, genre)
	a.Exec("insert into artist_genres select t.artist_id, g.id, 3 from tracks t, genres g where t.id = $1 and g.name = $2", found.TrackID, genre)
}

func (a *tasteApp) refresh(users ...tasteUser) {
	a.t.Helper()
	for _, user := range users {
		if err := taste.Refresh(a.t.Context(), a.App.App, user.id); err != nil {
			a.t.Fatal(err)
		}
	}
}

// gate makes every row written by event wait until the test releases advisory lock 1, which this
// takes. The answer releases it.
func (a *tasteApp) gate(event string) func() {
	a.t.Helper()
	a.Exec("create function gate() returns trigger language plpgsql as $$ begin perform pg_advisory_xact_lock_shared(1); return coalesce(new, old); end $$")
	a.Exec("create trigger gate " + event + " for each row execute function gate()")
	holder, err := a.Pool.Acquire(a.t.Context())
	if err != nil {
		a.t.Fatal(err)
	}
	a.t.Cleanup(holder.Release)
	run := func(sql string) {
		if _, err := holder.Exec(a.t.Context(), sql); err != nil {
			a.t.Fatal(err)
		}
	}
	run("select pg_advisory_lock(1)")
	return func() { run("select pg_advisory_unlock(1)") }
}

// awaitBlocked waits up to two seconds for count sessions of this database to be queued on advisory locks.
func (a *tasteApp) awaitBlocked(count int64) {
	a.t.Helper()
	for range 100 {
		if a.Count(`select count(*) from pg_locks where locktype = 'advisory' and not granted
			and database = (select oid from pg_database where datname = current_database())`) >= count {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
}

const (
	recommendedArtists = "/v1/me/recommendations?kind=artists"
	nothingRecommended = `{"status":"ready","items":[]}`
)

func TestRecommendationsLeaveOutWhatWasHeardSince(t *testing.T) {
	a := startTaste(t)
	a.catalogue("Played", "rock")
	a.catalogue("Unheard Rock", "rock")
	user := a.user("finn")
	a.expect(user, recommendedArtists, 200, `{"status":"not_enough_data","items":[]}`)
	a.listen(user, 20, "Played")
	a.refresh(user)
	a.expect(user, recommendedArtists, 200, `{"status":"ready","items":[{"item":{"id":2,"name":"Unheard Rock"},"score":1,"because_genres":["rock"]}]}`)
	a.expect(user, "/v1/me/recommendations?kind=tracks", 200,
		`{"status":"ready","items":[{"item":{"id":2,"name":"Unheard Rock song","artist":"Unheard Rock"},"score":1,"because_genres":["rock"]}]}`)
	a.listen(user, 1, "Unheard Rock")
	a.expect(user, recommendedArtists, 200, nothingRecommended)
}

func TestTurningPrivateTakesEffectBeforeAnyRefresh(t *testing.T) {
	a := startTaste(t)
	a.catalogue("Shared", "rock")
	a.catalogue("Theirs", "jazz")
	user, other := a.user("kurt"), a.user("lena")
	a.listen(user, 20, "Shared")
	a.listen(other, 20, "Shared", "Theirs")
	a.refresh(other, user)
	a.expect(user, recommendedArtists, 200, `{"status":"ready","items":[{"item":{"id":2,"name":"Theirs"},"score":0.5,"because_genres":[]}]}`)
	// Artists: cosine 0.7071. Genres: the same.
	a.expect(user, "/v1/me/neighbours", 200,
		`[{"username":"lena","display_name":null,"avatar":null,"shared_taste":70.7,"shared_artists":["Shared"],"shared_genres":["rock"]}]`)
	a.expect(user, "/v1/users/lena/similarity", 200, `{"username":"lena","shared_taste":70.7}`)

	if status := a.goPrivate(other); status != 200 {
		t.Fatalf("status = %d", status)
	}
	a.expect(user, recommendedArtists, 200, nothingRecommended)
	a.expect(user, "/v1/me/neighbours", 200, "[]")
	missing := `{"error":{"code":"not_found","message":"no such user"}}`
	a.expect(user, "/v1/users/lena/similarity", 404, missing)
	a.expect(other, "/v1/users/kurt/similarity", 404, missing)
	// And the other user is due for a recomputation without waiting an hour.
	if due, err := taste.RefreshDue(t.Context(), a.App.App); err != nil || !due {
		t.Errorf("due = %t, %v", due, err)
	}
}

func TestTurningPrivateWhileANeighbourIsRecomputedStillWithdrawsThePlays(t *testing.T) {
	a := startTaste(t)
	a.catalogue("Shared", "rock")
	a.catalogue("Theirs", "jazz")
	user, other := a.user("nora"), a.user("omar")
	a.listen(user, 20, "Shared")
	a.listen(other, 20, "Shared", "Theirs")
	a.refresh(other)
	release := a.gate("before insert on recommendations")

	// Stops after choosing its neighbours, before it commits them.
	recomputed, patched := make(chan error, 1), make(chan int, 1)
	go func() { recomputed <- taste.Refresh(t.Context(), a.App.App, user.id) }()
	a.awaitBlocked(1)
	go func() { patched <- a.goPrivate(other) }()
	a.awaitBlocked(2)
	release()
	if err := <-recomputed; err != nil {
		t.Error(err)
	}
	if status := <-patched; status != 200 {
		t.Errorf("status = %d", status)
	}
	a.expect(user, recommendedArtists, 200, nothingRecommended)
}

func TestTwoNeighboursTurningPrivateAtOnceBothSucceed(t *testing.T) {
	a := startTaste(t)
	one, two := a.user("pia"), a.user("quin")
	a.listen(one, 20, "X")
	a.listen(two, 20, "X")
	a.refresh(one, two, one)
	a.Expect(2, "select count(*) from user_neighbours")
	release := a.gate("after update of is_private on users")
	patched := make(chan int, 2)
	go func() { patched <- a.goPrivate(one) }()
	go func() { patched <- a.goPrivate(two) }()
	a.awaitBlocked(2)
	release()
	for range 2 {
		if status := <-patched; status != 200 {
			t.Errorf("status = %d", status)
		}
	}
}

func (a *tasteApp) countGenres() {
	a.t.Helper()
	if counted, err := taste.CountGenres(a.t.Context(), a.App.App); err != nil || !counted {
		a.t.Fatalf("counted = %t, %v", counted, err)
	}
}

func genrePage(plays, other int) string {
	return fmt.Sprintf(`{"id":1,"name":"rock","top_artists":[{"id":1,"name":"One","plays":%d},{"id":2,"name":"Two","plays":%d}],"related":[]}`, plays, other)
}

func TestGenrePlaysAreRightBeforeAndAfterTheWorkerCounts(t *testing.T) {
	a := startTaste(t)
	a.catalogue("One", "rock")
	a.catalogue("Two", "rock")
	user, other := a.user("rosa"), a.user("sami")
	a.listen(user, 5, "One")
	a.listen(other, 4, "One", "Two")
	page := "/v1/genres/1"
	a.expect(user, page, 200, genrePage(9, 4))
	a.countGenres()
	a.expect(user, page, 200, genrePage(9, 4))
	if counted, err := taste.CountGenres(t.Context(), a.App.App); err != nil || counted {
		t.Errorf("counted = %t, %v", counted, err)
	}

	// What comes after the count shows at once.
	a.listen(user, 7, "One")
	a.expect(user, page, 200, genrePage(11, 4))
	a.listen(other, 5, "One")
	a.expect(user, page, 200, genrePage(12, 4))
	if status := a.goPrivate(other); status != 200 {
		t.Fatalf("status = %d", status)
	}
	a.expect(user, page, 200, genrePage(7, 0))
	if status, _ := a.request(other, http.MethodPatch, "/v1/me", `{"is_private":false}`); status != 200 {
		t.Fatalf("status = %d", status)
	}
	a.expect(user, page, 200, genrePage(12, 4))
	a.Exec("delete from users where id = $1", other.id)
	a.expect(user, page, 200, genrePage(7, 0))

	// Deleted plays wait for the next count.
	a.Exec("delete from scrobbles")
	a.Exec("update sync_state set done_at = now() - interval '11 minutes' where key = 'artist_plays'")
	a.countGenres()
	a.expect(user, page, 200, genrePage(0, 0))
}

func TestTurningPrivateWhileTheWorkerCountsStillWithdrawsThePlays(t *testing.T) {
	a := startTaste(t)
	a.catalogue("One", "rock")
	a.catalogue("Two", "rock")
	user, other := a.user("tara"), a.user("ugo")
	a.listen(user, 5, "One")
	a.listen(other, 4, "One", "Two")
	release := a.gate("before insert on artist_plays")

	counted, patched := make(chan error, 1), make(chan int, 1)
	go func() {
		_, err := taste.CountGenres(t.Context(), a.App.App)
		counted <- err
	}()
	a.awaitBlocked(1)
	go func() { patched <- a.goPrivate(other) }()
	a.awaitBlocked(2)
	release()
	if err := <-counted; err != nil {
		t.Error(err)
	}
	if status := <-patched; status != 200 {
		t.Errorf("status = %d", status)
	}
	a.expect(user, "/v1/genres/1", 200, genrePage(5, 0))
}

func TestStoredRelatedGenresEqualTheLiveOnes(t *testing.T) {
	a := startTaste(t)
	user := a.user("vera")
	a.Exec("insert into artists (name, name_key) select 'a' || i, 'a' || i from generate_series(1, 6) i")
	a.Exec("insert into genres (name) values ('rock'), ('jazz'), ('folk')")
	a.Exec("insert into artist_genres select id, 1, id from artists")
	a.Exec("insert into artist_genres select id, 2, 2 from artists where id > 2")
	a.Exec("insert into artist_genres select id, 3, 1 from artists where id < 3")
	_, live := a.request(user, http.MethodGet, "/v1/genres/1", "")
	if !strings.Contains(live, `"related":[{"id":2,"name":"jazz","score":0.9435}]`) {
		t.Fatal(live)
	}
	a.countGenres()
	a.Expect(2, "select count(*) from genre_related")
	a.expect(user, "/v1/genres/1", 200, live)
}

func TestDeletingAnAccountWhileSomeoneWithItsThemeTurnsPrivate(t *testing.T) {
	for name, remove := range map[string]func(a *tasteApp, gone, owner tasteUser) int{
		"by its user": func(a *tasteApp, gone, _ tasteUser) int {
			status, _ := a.request(gone, http.MethodDelete, "/v1/me", `{"password":"correct horse"}`)
			return status
		},
		"by an owner": func(a *tasteApp, _, owner tasteUser) int {
			status, _ := a.request(owner, http.MethodDelete, "/v1/admin/users/wim", "")
			return status
		},
	} {
		t.Run(name, func(t *testing.T) {
			a := startTaste(t)
			gone, fan, owner := a.user("wim"), a.user("xena"), a.user("yara")
			a.Exec("update users set password_hash = $2 where id = $1", gone.id, auth.HashPassword(a.App.App, "correct horse"))
			a.Exec("update users set theme_by = $2 where id = $1", fan.id, gone.id)
			a.Exec("update users set role = 'owner' where id = $1", owner.id)
			// The account's tokens go before the theme of others is changed.
			release := a.gate("before delete on tokens")
			removed, patched := make(chan int, 1), make(chan int, 1)
			go func() { removed <- remove(a, gone, owner) }()
			a.awaitBlocked(1)
			go func() { patched <- a.goPrivate(fan) }()
			a.awaitBlocked(2)
			release()
			if status := <-removed; status != 204 {
				t.Errorf("deletion: status = %d", status)
			}
			if status := <-patched; status != 200 {
				t.Errorf("privacy: status = %d", status)
			}
		})
	}
}
