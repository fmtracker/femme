package worker_test

import (
	"bytes"
	"context"
	"errors"
	"net/url"
	"testing"
	"time"

	"github.com/fmtracker/femme/internal/apptest"
	"github.com/fmtracker/femme/internal/catalog"
	"github.com/fmtracker/femme/internal/config"
	"github.com/fmtracker/femme/internal/connections"
	"github.com/fmtracker/femme/internal/imports"
	"github.com/fmtracker/femme/internal/scrobbles"
	"github.com/fmtracker/femme/internal/worker"
)

const lockHolders = "select count(*) from pg_locks where locktype = 'advisory' and objid = 72178 and granted and database = (select oid from pg_database where datname = current_database())"

// run starts a worker. stop cancels it; ended gets what Run returned.
func run(t *testing.T, a *apptest.App) (stop func(), ended <-chan error) {
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	done := make(chan error, 1)
	go func() {
		done <- worker.Run(ctx, a.App, worker.Options{Idle: 10 * time.Millisecond, LockRetry: 10 * time.Millisecond})
	}()
	return cancel, done
}

func until(t *testing.T, what string, done func() bool) {
	t.Helper()
	for deadline := time.Now().Add(20 * time.Second); !done(); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("waited too long until %s", what)
		}
	}
}

func outcome(t *testing.T, ended <-chan error) error {
	t.Helper()
	select {
	case err := <-ended:
		return err
	case <-time.After(20 * time.Second):
		t.Fatal("the worker does not end")
		return nil
	}
}

func play(t *testing.T, a *apptest.App, user int64) {
	t.Helper()
	if _, err := scrobbles.Submit(t.Context(), a.App, user, scrobbles.SourceNative, []catalog.Submission{{Artist: "Portishead", Title: "Roads", ListenedAt: 1_600_000_000}}); err != nil {
		t.Fatal(err)
	}
}

func TestASecondWorkerWaitsWhileAnotherHoldsTheLock(t *testing.T) {
	musicbrainz := apptest.StartUpstream(t)
	a := apptest.Start(t, func(c *config.Config) { c.MBPublicURL = musicbrainz.URL })
	play(t, a, a.User("mel"))
	first, err := a.Pool.Acquire(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer first.Release()
	if _, err := first.Exec(t.Context(), "select pg_advisory_lock(72178)"); err != nil {
		t.Fatal(err)
	}

	stop, ended := run(t, a)
	// The pattern is a parameter, so this query does not find itself.
	lastTry := func() int64 {
		return a.Count("select coalesce(max(extract(epoch from query_start) * 1000000), 0)::bigint from pg_stat_activity where datname = current_database() and query like $1", "%pg_try_advisory_lock(72178)%")
	}
	for seen := int64(0); seen < 3; seen++ {
		before := lastTry()
		until(t, "it tries again", func() bool { return lastTry() > before })
	}
	if asked := musicbrainz.Requests(); len(asked) != 0 {
		t.Errorf("it did not wait, but asked %v", asked)
	}
	a.Expect(1, lockHolders)

	if _, err := first.Exec(t.Context(), "select pg_advisory_unlock(72178)"); err != nil {
		t.Fatal(err)
	}
	until(t, "it takes over", func() bool { return musicbrainz.Count("/ws/2/") > 0 })
	stop()
	if err := outcome(t, ended); !errors.Is(err, context.Canceled) {
		t.Errorf("the worker ended with %v", err)
	}
	// The pool keeps the session open, so the lock was given back explicitly.
	a.Expect(0, lockHolders)
}

func TestTheWorkerDoesItsRounds(t *testing.T) {
	services := apptest.StartUpstream(t,
		apptest.Route{Match: "/api/token", Body: `{"access_token":"a1","expires_in":3600,"refresh_token":"r1"}`},
		apptest.Route{Match: "recently-played", Body: `{"items":[{"played_at":"2023-11-14T22:16:40Z","track":{"name":"Connected","duration_ms":200000,"artists":[{"name":"A"}]}}]}`},
		apptest.Route{Match: "/v1/me", Body: `{"id":"ada-s"}`},
		apptest.Route{Match: "/ws/2/genre/all", Body: `{"genres":[],"genre-count":0}`},
		apptest.Route{Match: "/ws/2/recording?", Body: `{"recordings":[]}`},
	)
	a := apptest.Start(t, func(c *config.Config) {
		c.WebURL, c.ConnectionsKey = "https://fm.test", (*[32]byte)(bytes.Repeat([]byte{7}, 32))
		c.SpotifyAuthURL, c.SpotifyAPIURL, c.MBPublicURL = services.URL, services.URL, services.URL
		c.S3 = &config.Bucket{Endpoint: services.URL, Name: "images", Region: "us-east-1", AccessKey: "id", SecretKey: "secret"}
	})
	user := a.User("ada")
	play(t, a, user)
	address, err := connections.Start(t.Context(), a.App, user, connections.Spotify, "0123456789abcdef0123456789abcdef")
	if err != nil {
		t.Fatal(err)
	}
	sent, err := url.Parse(address)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := connections.Finish(t.Context(), a.App, user, connections.Spotify, sent.Query().Get("state"), "c"); err != nil || got != connections.Connected {
		t.Fatal(got, err)
	}
	file := `[{"ts":"2020-01-01T00:03:20Z","ms_played":200000,"master_metadata_track_name":"Imported","master_metadata_album_artist_name":"A","master_metadata_album_album_name":"B"}]`
	if _, got, err := imports.Queue(t.Context(), a.App, user, []byte(file)); err != nil || got != imports.OutcomeQueued {
		t.Fatal(got, err)
	}
	// A route no one matches is a 404, which is as good as deleted.
	a.Exec("insert into unused_objects (name, delete_after) values ('covers/x', now())")

	stop, ended := run(t, a)
	for what, query := range map[string]string{
		"the connected account is read": "select count(*) from scrobbles s join tracks t on t.id = s.track_id where s.source = 'connection' and t.title = 'Connected'",
		"MusicBrainz was asked":         "select count(*) from tracks where title = 'Roads' and enrich_state = 'no_match'",
		"the taste is refreshed":        "select count(*) from users where taste_refreshed_at is not null",
		"the import is stored":          "select count(*) from scrobbles s join tracks t on t.id = s.track_id, imports i where t.title = 'Imported' and i.finished_at is not null",
		"the bucket is tidied":          "select count(*) from (select 1) one where not exists (select 1 from unused_objects)",
	} {
		until(t, what, func() bool { return a.Count(query) == 1 })
	}
	if n := services.Count("/images/covers/x"); n != 1 {
		t.Errorf("the bucket was asked %d times", n)
	}
	// And again.
	if n := services.Count("recently-played"); n != 1 {
		t.Errorf("the account was read %d times", n)
	}
	a.Exec("update connections set next_check_at = now()")
	until(t, "the next round", func() bool { return services.Count("recently-played") == 2 })
	stop()
	if err := outcome(t, ended); !errors.Is(err, context.Canceled) {
		t.Errorf("the worker ended with %v", err)
	}
}

func TestTheWorkerStopsWhenTheConnectionHoldingTheLockIsTerminated(t *testing.T) {
	musicbrainz := apptest.StartUpstream(t)
	a := apptest.Start(t, func(c *config.Config) { c.MBPublicURL = musicbrainz.URL })
	_, ended := run(t, a)
	until(t, "it has the lock", func() bool { return a.Count(lockHolders) == 1 })
	a.Exec("select pg_terminate_backend(pid) from pg_locks where locktype = 'advisory' and objid = 72178 and database = (select oid from pg_database where datname = current_database())")
	if err := outcome(t, ended); err == nil || errors.Is(err, context.Canceled) {
		t.Errorf("the worker ended with %v", err)
	}
	// Another one takes over.
	stop, ended := run(t, a)
	until(t, "another one has the lock", func() bool { return a.Count(lockHolders) == 1 })
	stop()
	if err := outcome(t, ended); !errors.Is(err, context.Canceled) {
		t.Errorf("the worker ended with %v", err)
	}
}

func TestAWorkerThatIsStoppedDuringAQueryEndsAsStopped(t *testing.T) {
	musicbrainz := apptest.StartUpstream(t)
	a := apptest.Start(t, func(c *config.Config) { c.MBPublicURL = musicbrainz.URL })
	tx, err := a.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(t.Context()) }()
	if _, err := tx.Exec(t.Context(), "lock table tracks"); err != nil {
		t.Fatal(err)
	}
	stop, ended := run(t, a)
	until(t, "a query waits", func() bool {
		return a.Count("select count(*) from pg_stat_activity where datname = current_database() and wait_event_type = 'Lock'") == 1
	})
	stop()
	if err := outcome(t, ended); !errors.Is(err, context.Canceled) {
		t.Errorf("the worker ended with %v", err)
	}
}
