// Package worker is `femme worker`: the only process that talks to MusicBrainz. It also stores
// imports, reads the plays of connected accounts and looks after the bucket.
package worker

import (
	"context"
	"time"

	"github.com/fmtracker/femme/internal/app"
	"github.com/fmtracker/femme/internal/connections"
	"github.com/fmtracker/femme/internal/db"
	"github.com/fmtracker/femme/internal/enrich"
	"github.com/fmtracker/femme/internal/imports"
	"github.com/fmtracker/femme/internal/logx"
	"github.com/fmtracker/femme/internal/objects"
	"github.com/fmtracker/femme/internal/taste"
)

// Options are the pauses of the worker.
type Options struct {
	// Idle is the sleep when there is nothing to do.
	Idle time.Duration
	// LockRetry is the time between attempts while another worker holds the lock.
	LockRetry time.Duration
}

// Defaults are the pauses outside of tests.
var Defaults = Options{Idle: 5 * time.Second, LockRetry: 30 * time.Second}

// repeat calls next for a few seconds or until it has nothing left, then lets the other work have
// its turn.
func repeat(ctx context.Context, a *app.App, next func(context.Context, *app.App) (bool, error)) (bool, error) {
	start := time.Now()
	worked := false
	for {
		more, err := next(ctx, a)
		if err != nil {
			return false, err
		}
		if !more {
			return worked, nil
		}
		worked = true
		if time.Since(start) > 5*time.Second {
			return true, nil
		}
	}
}

// Run runs until ctx ends, or until the connection holding the lock drops.
func Run(ctx context.Context, a *app.App, options Options) (err error) {
	// A query under way when ctx ends fails with an error of PostgreSQL, which would look like a fault.
	defer func() {
		if err != nil && ctx.Err() != nil {
			err = ctx.Err()
		}
	}()
	// Held for the whole run, so only one worker calls MusicBrainz.
	conn, err := a.Acquire(ctx)
	if err != nil {
		return err
	}
	defer conn.Release()
	lock := db.New(conn)
	for {
		locked, err := lock.WorkerLock(ctx)
		if err != nil {
			return err
		}
		if locked {
			break
		}
		if err := app.Sleep(ctx, options.LockRetry); err != nil {
			return err
		}
	}
	// The pool keeps the session open, so the lock must be given back explicitly.
	defer func() {
		if err := lock.WorkerUnlock(context.WithoutCancel(ctx)); err != nil {
			logx.Warn("worker", "unlock failed: %v", err)
		}
	}()

	if a.Config.ConnectionsKey == nil {
		logx.Warn("worker", "FEMME_CONNECTIONS_KEY is not set, so no plays of connected accounts are read")
	}

	enricher := enrich.New(a)
	var tidier objects.Tidier
	for {
		// Fails once the lock's session is gone, and another worker may have taken over.
		if err := lock.WorkerCheckLock(ctx); err != nil {
			return err
		}
		a.Settings.Refresh(ctx)
		worked := false
		try := func(failure string, work func() (bool, error)) error {
			did, err := work()
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if err != nil {
				logx.Warn("worker", "%s: %v", failure, err)
			}
			worked = worked || did && err == nil
			return nil
		}
		// First, as lookups at MusicBrainz are slow.
		if err := try("connections", func() (bool, error) { return repeat(ctx, a, connections.ReadNext) }); err != nil {
			return err
		}
		ticked, err := enricher.Tick(ctx)
		if err != nil {
			return err
		}
		worked = worked || ticked
		if err := try("taste refresh failed", func() (bool, error) { return taste.RefreshDue(ctx, a) }); err != nil {
			return err
		}
		if err := try("genre counts failed", func() (bool, error) { return taste.CountGenres(ctx, a) }); err != nil {
			return err
		}
		if err := try("import failed", func() (bool, error) { return repeat(ctx, a, imports.StoreNext) }); err != nil {
			return err
		}
		if err := try("bucket", func() (bool, error) { return tidier.Tick(ctx, a) }); err != nil {
			return err
		}
		if !worked {
			if err := app.Sleep(ctx, options.Idle); err != nil {
				return err
			}
		}
	}
}
