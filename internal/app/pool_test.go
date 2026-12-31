package app_test

import (
	"context"
	"testing"
	"time"

	"github.com/fmtracker/femme/internal/apptest"
)

func TestAnAbandonedQueryKeepsItsConnection(t *testing.T) {
	t.Parallel()
	a := apptest.Start(t, nil)
	conn, err := a.Acquire(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Release()
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	began := time.Now()
	if _, err := conn.Exec(ctx, "select pg_sleep(30)"); err == nil || time.Since(began) > 10*time.Second {
		t.Fatalf("ended after %s with %v", time.Since(began), err)
	}
	if _, err := conn.Exec(t.Context(), "select 1"); err != nil {
		t.Fatal(err)
	}
}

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
