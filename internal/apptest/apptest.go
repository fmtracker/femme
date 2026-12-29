// Package apptest gives tests an App on a database of their own, and stand-ins for the services we call.
package apptest

import (
	"context"
	"crypto/rand"
	"os"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/fmtracker/femme/internal/app"
	"github.com/fmtracker/femme/internal/config"
	"github.com/fmtracker/femme/internal/db"
)

// App is an App whose database goes away with the test.
type App struct {
	*app.App
	t testing.TB
}

// Start needs TEST_DATABASE_URL, which scripts/with-postgres.sh sets. change may be nil.
func Start(t testing.TB, change func(*config.Config)) *App {
	t.Helper()
	server := os.Getenv("TEST_DATABASE_URL")
	if server == "" {
		t.Fatal("TEST_DATABASE_URL is not set; run through scripts/with-postgres.sh")
	}
	name := "femme_t_" + strings.ToLower(rand.Text())
	// Database names cannot be parameters; this one is generated above.
	admin(t, server, "create database "+name)
	t.Cleanup(func() { admin(t, server, "drop database if exists "+name+" with (force)") })

	c := config.Default()
	c.DatabaseURL = server[:strings.LastIndexByte(server, '/')+1] + name
	c.MBMinIntervalMS = 0
	c.MBPublicURL, c.DeezerURL, c.ITunesURL, c.CAAURL = "http://127.0.0.1:1", "http://127.0.0.1:1", "http://127.0.0.1:1", "http://127.0.0.1:1"
	if change != nil {
		change(&c)
	}
	pool, err := app.Open(t.Context(), c.DatabaseURL, 8)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	if err := db.Migrate(t.Context(), pool, db.Migrations()); err != nil {
		t.Fatal(err)
	}
	return &App{App: app.New(c, pool), t: t}
}

func admin(t testing.TB, server, sql string) {
	t.Helper()
	ctx := context.Background() // that of the test has ended when this cleans up
	conn, err := pgx.Connect(ctx, server)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close(ctx) }()
	if _, err := conn.Exec(ctx, sql); err != nil {
		t.Fatal(err)
	}
}

// User creates a user directly and returns its id.
func (a *App) User(name string) int64 {
	a.t.Helper()
	return a.Count("insert into users (username, username_key, password_hash) values ($1, lower($1), 'unused') returning id", name)
}

// Exec runs a statement.
func (a *App) Exec(sql string, args ...any) {
	a.t.Helper()
	if _, err := a.Pool.Exec(a.t.Context(), sql, args...); err != nil {
		a.t.Fatal(err)
	}
}

// Count is the single integer a query returns.
func (a *App) Count(sql string, args ...any) int64 {
	a.t.Helper()
	var n int64
	if err := a.Pool.QueryRow(a.t.Context(), sql, args...).Scan(&n); err != nil {
		a.t.Fatal(err)
	}
	return n
}

// Expect fails the test unless the query returns want.
func (a *App) Expect(want int64, sql string, args ...any) {
	a.t.Helper()
	if got := a.Count(sql, args...); got != want {
		a.t.Errorf("got %d, want %d: %s", got, want, sql)
	}
}
