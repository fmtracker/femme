package app_test

import (
	"context"
	"testing"
	"time"

	"github.com/fmtracker/femme/internal/apptest"
)

func TestNothingWaitsLongForAConnection(t *testing.T) {
	t.Parallel()
	a := apptest.Start(t, nil)
	for range a.Pool.Config().MaxConns {
		conn, err := a.Acquire(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(conn.Release) // after the parallel tests below
	}
	for name, read := range map[string]func(context.Context) error{
		"a query":      a.Queries().Ping,
		"the settings": a.Settings.Read,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
			defer cancel()
			if err := read(ctx); err == nil {
				t.Error("got an answer without a connection")
			}
			if ctx.Err() != nil {
				t.Error("still waited after 20 seconds")
			}
		})
	}
}
