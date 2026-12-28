// Command femme is fmtracker's API.
package main

import (
	"context"
	"errors"
	"fmt"
	"os"

	"github.com/fmtracker/femme/internal/api"
	"github.com/fmtracker/femme/internal/app"
	"github.com/fmtracker/femme/internal/auth"
	"github.com/fmtracker/femme/internal/compat"
	"github.com/fmtracker/femme/internal/config"
	"github.com/fmtracker/femme/internal/db"
	"github.com/fmtracker/femme/internal/logx"
	"github.com/fmtracker/femme/internal/redirects"
	"github.com/fmtracker/femme/internal/worker"
)

var (
	errNotJoined  = errors.New("NotJoined")
	errNoSuchUser = errors.New("NoSuchUser")
)

func main() {
	command, ok := parseCommand(os.Args[1:])
	if !ok {
		fmt.Fprintln(os.Stderr, "usage: femme <serve|migrate|worker|split ARTIST_ID|admin USERNAME>")
		os.Exit(2)
	}
	c, err := config.FromEnv(os.Getenv)
	if err != nil {
		fmt.Fprintf(os.Stderr, "configuration error: %v\n", err)
		os.Exit(2)
	}
	if err := run(context.Background(), command, c); err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		os.Exit(1)
	}
}

// command is the name of one, with an artist id for split and a username for admin.
type command struct {
	name     string
	artistID int64  // of split
	username string // of admin
}

// parseCommand reads the arguments without the program name.
func parseCommand(args []string) (command, bool) {
	switch {
	case len(args) == 2 && args[0] == "split":
		id, ok := compat.ParseInt(args[1], 64)
		return command{name: "split", artistID: id}, ok
	case len(args) == 2 && args[0] == "admin":
		return command{name: "admin", username: args[1]}, auth.ValidUsername(args[1])
	case len(args) == 1 && (args[0] == "serve" || args[0] == "migrate" || args[0] == "worker"):
		return command{name: args[0]}, true
	}
	return command{}, false
}

// run runs one command to completion; serve and worker only return on failure.
func run(ctx context.Context, command command, c config.Config) error {
	size := int32(2) // the worker holds one connection for its lock and works on another
	if command.name == "serve" {
		size = int32(c.DBPool)
	}
	pool, err := app.Open(ctx, c.DatabaseURL, size)
	if err != nil {
		return err
	}
	defer pool.Close()
	if command.name == "migrate" {
		return db.Migrate(ctx, pool, db.Migrations())
	}
	if err := db.CheckSchema(ctx, pool, db.Migrations()); err != nil {
		return err
	}
	a := app.New(c, pool)
	switch command.name {
	case "split":
		conn, err := a.Acquire(ctx)
		if err != nil {
			return err
		}
		defer conn.Release()
		if split, err := redirects.Split(ctx, conn, command.artistID); err != nil {
			return err
		} else if !split {
			return errNotJoined
		}
		logx.Info("", "artist %d is on its own again", command.artistID)
	case "admin":
		// Also the way back when every owner is suspended.
		if updated, err := a.Queries().RootAdmin(ctx, command.username); err != nil {
			return err
		} else if updated != 1 {
			return errNoSuchUser
		}
		logx.Info("", "%s is an admin", command.username)
	case "worker":
		if err := a.Settings.Read(ctx); err != nil {
			return err
		}
		return worker.Run(ctx, a, worker.Defaults)
	case "serve":
		// Before the first request, which must not find a switch in the wrong place.
		if err := a.Settings.Read(ctx); err != nil {
			return err
		}
		return api.Listen(ctx, a)
	}
	return nil
}
