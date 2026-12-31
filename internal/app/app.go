// Package app holds what the whole process shares.
package app

import (
	"context"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/fmtracker/femme/internal/config"
	"github.com/fmtracker/femme/internal/db"
	"github.com/fmtracker/femme/internal/settings"
	"github.com/fmtracker/femme/internal/upstream"
)

// App is the state behind every request and the worker.
type App struct {
	Config   config.Config
	Pool     *pgxpool.Pool
	HTTP     *http.Client
	Settings *settings.Cache
	// PasswordSlots limits hashes at once, as each holds 19 MiB.
	PasswordSlots Slots
	// CoverSlots limits image uploads being stored, so that slow writes leave database connections
	// for everything else.
	CoverSlots Slots
	// ImportSlots lets one uploaded file be read at a time, as its entries take many times its size.
	ImportSlots Slots
}

// New returns an App on an open pool.
func New(c config.Config, pool *pgxpool.Pool) *App {
	return &App{
		Config: c, Pool: pool, HTTP: upstream.NewClient(), Settings: settings.NewCache(c, db.New(patient{pool, planned})),
		PasswordSlots: make(Slots, 4), CoverSlots: make(Slots, 4), ImportSlots: make(Slots, 1),
	}
}

// Values are the switches and limits that hold now.
func (a *App) Values() settings.Values { return a.Settings.Current() }

// Queries runs each query on a connection of its own.
func (a *App) Queries() *db.Queries { return db.New(patient{a.Pool, planned}) }

// Lookups is Queries for reading a few rows by their key, where planning takes most of the time and one
// plan is right for every value.
func (a *App) Lookups() *db.Queries { return db.New(patient{a.Pool, prepared}) }

// Acquire waits up to 10 seconds for a connection. The caller releases it.
func (a *App) Acquire(ctx context.Context) (*pgxpool.Conn, error) { return acquire(ctx, a.Pool) }

func acquire(ctx context.Context, pool *pgxpool.Pool) (*pgxpool.Conn, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	return pool.Acquire(ctx)
}

// Slots is a semaphore.
type Slots chan struct{}

// Wait takes a slot.
func (s Slots) Wait() { s <- struct{}{} }

// Post gives it back.
func (s Slots) Post() { <-s }
