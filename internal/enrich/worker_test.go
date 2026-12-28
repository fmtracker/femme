package enrich_test

import (
	"context"
	"errors"
	"os"
	"testing"
	"time"

	"github.com/fmtracker/femme/internal/apptest"
	"github.com/fmtracker/femme/internal/catalog"
	"github.com/fmtracker/femme/internal/config"
	"github.com/fmtracker/femme/internal/scrobbles"
	"github.com/fmtracker/femme/internal/worker"
)

func TestTwoWorkersMakeOneSetOfCalls(t *testing.T) {
	var routes []apptest.Route
	for _, route := range [][2]string{
		{"/ws/2/genre/all?limit=100&offset=0&", "genres"},
		{"/ws/2/recording/8a49dba0-253a-4535-b87f-78bb035336ce", "recording-roads"},
		{"/ws/2/recording?", "search-roads-dummy"},
		{"/ws/2/artist/8f6bd1e4-fbe1-4f50-aa9b-94c450ec0f11", "artist-portishead"},
		{"/ws/2/artist?", "search-tag-trip-hop"},
	} {
		body, err := os.ReadFile("../../tests/fixtures/musicbrainz/" + route[1] + ".json")
		if err != nil {
			t.Fatal(err)
		}
		routes = append(routes, apptest.Route{Match: route[0], Body: string(body)})
	}
	routes = append(routes, apptest.Route{Match: "/ws/2/genre/all", Body: `{"genres":[],"genre-count":2232}`})
	server := apptest.StartUpstream(t, routes...)
	a := apptest.Start(t, func(c *config.Config) { c.MBPublicURL = server.URL })
	if _, err := scrobbles.Submit(t.Context(), a.App, a.User("mel"), scrobbles.SourceNative, []catalog.Submission{
		{Artist: "Portishead", Title: "Roads", Album: new("Dummy"), ListenedAt: 1_700_000_000},
	}); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	done := make(chan error)
	for range 2 {
		go func() {
			done <- worker.Run(ctx, a.App, worker.Options{Idle: 20 * time.Millisecond, LockRetry: 20 * time.Millisecond})
		}()
	}
	for ctx.Err() == nil && a.Count("select count(*) from artists where enrich_state = 'done' and country = 'GB'") == 0 {
		time.Sleep(20 * time.Millisecond)
	}
	time.Sleep(200 * time.Millisecond)
	cancel()
	for range 2 {
		if err := <-done; !errors.Is(err, context.Canceled) {
			t.Errorf("a worker ended with %v", err)
		}
	}
	for _, call := range []string{"/ws/2/genre/all?limit=100&offset=0&", "/ws/2/recording?", "/ws/2/artist/"} {
		if n := server.Count(call); n != 1 {
			t.Errorf("%d calls of %s", n, call)
		}
	}
}
