package db_test

import (
	"errors"
	"sync"
	"testing"
	"testing/fstest"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/fmtracker/femme/internal/app"
	"github.com/fmtracker/femme/internal/apptest"
	"github.com/fmtracker/femme/internal/db"
)

func migration(sql string) *fstest.MapFile {
	return &fstest.MapFile{Data: []byte("-- +goose Up\n" + sql + ";\n")}
}

var steps = fstest.MapFS{
	"0001_one.sql": migration("create table one (id int); insert into one values (1)"),
	"0002_two.sql": migration("create table two (id int)"),
}

// empty is an App whose database has nothing in it, not even the record of migrations.
func empty(t *testing.T) *apptest.App {
	t.Helper()
	t.Parallel()
	a := apptest.Start(t, nil)
	a.Exec("drop schema public cascade")
	a.Exec("create schema public")
	return a
}

func wantError(t *testing.T, want, got error) {
	t.Helper()
	if !errors.Is(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

func TestMigratingTwiceAppliesEachFileOnce(t *testing.T) {
	a := empty(t)
	ctx := t.Context()

	wantError(t, db.ErrSchemaOutOfDate, db.CheckSchema(ctx, a.Pool, steps))
	wantError(t, nil, db.Migrate(ctx, a.Pool, fstest.MapFS{"0001_one.sql": steps["0001_one.sql"]}))
	wantError(t, db.ErrSchemaOutOfDate, db.CheckSchema(ctx, a.Pool, steps))
	wantError(t, nil, db.Migrate(ctx, a.Pool, steps))
	wantError(t, nil, db.Migrate(ctx, a.Pool, steps))
	wantError(t, nil, db.CheckSchema(ctx, a.Pool, steps))

	a.Expect(1, "select count(*) from one")
	a.Expect(2, "select count(*) from schema_migrations")
}

func TestTwoProcessesMigratingAtOnceBothSucceedAndApplyEachFileOnce(t *testing.T) {
	a := empty(t)
	var pools [2]*pgxpool.Pool
	for i := range pools {
		pool, err := app.Open(t.Context(), a.Config.DatabaseURL, 2)
		if err != nil {
			t.Fatal(err)
		}
		defer pool.Close()
		pools[i] = pool
	}

	var failures [2]error
	var both sync.WaitGroup
	for i, pool := range pools {
		both.Go(func() { failures[i] = db.Migrate(t.Context(), pool, steps) })
	}
	both.Wait()
	wantError(t, nil, failures[0])
	wantError(t, nil, failures[1])
	a.Expect(1, "select count(*) from one")
}

func TestAnAppliedMigrationThatChangedIsRefused(t *testing.T) {
	a := empty(t)
	wantError(t, nil, db.Migrate(t.Context(), a.Pool, steps))
	changed := fstest.MapFS{"0001_one.sql": migration("create table one (id bigint)")}
	wantError(t, db.ErrMigrationChanged, db.Migrate(t.Context(), a.Pool, changed))
}
