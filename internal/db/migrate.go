// Package db holds the schema and every query, which sqlc turns into Go.
package db

//go:generate sqlc generate -f ../../sqlc.yaml

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"
	"github.com/pressly/goose/v3/database"

	"github.com/fmtracker/femme/internal/logx"
)

//go:embed migrations/*.sql
var embedded embed.FS

// Migrations are the files of the schema.
func Migrations() fs.FS {
	files, err := fs.Sub(embedded, "migrations")
	if err != nil {
		panic(err) // the directory is embedded above
	}
	return files
}

var (
	// ErrSchemaOutOfDate is a database that lacks a migration.
	ErrSchemaOutOfDate = errors.New("SchemaOutOfDate")
	// ErrMigrationChanged is an applied migration whose file is not the same any more.
	ErrMigrationChanged = errors.New("MigrationChanged")
)

// Migrate applies what the database lacks, one transaction per file.
func Migrate(ctx context.Context, pool *pgxpool.Pool, files fs.FS) error {
	conn := stdlib.OpenDBFromPool(pool)
	defer func() { _ = conn.Close() }()
	applied := &history{files: files}
	provider, err := goose.NewProvider("", conn, files,
		goose.WithStore(applied), goose.WithSessionLocker(advisoryLock{}), goose.WithAllowOutofOrder(true), goose.WithDisableGlobalRegistry(true))
	if err != nil {
		return err
	}
	results, err := provider.Up(ctx)
	if partial, ok := errors.AsType[*goose.PartialError](err); ok {
		results = partial.Applied
	}
	for _, result := range results {
		logx.Info("db", "applied migration %d %s", result.Source.Version, migrationName(result.Source.Path))
	}
	return err
}

// CheckSchema fails unless every migration is applied unchanged.
func CheckSchema(ctx context.Context, pool *pgxpool.Pool, files fs.FS) error {
	conn := stdlib.OpenDBFromPool(pool)
	defer func() { _ = conn.Close() }()
	history := &history{files: files}
	exists, err := history.TableExists(ctx, conn)
	if err != nil {
		return err
	}
	if !exists {
		return ErrSchemaOutOfDate
	}
	applied, err := history.ListMigrations(ctx, conn)
	if err != nil {
		return err
	}
	names, err := fs.Glob(files, "*.sql")
	if err != nil {
		return err
	}
	for _, name := range names {
		version, err := goose.NumericComponent(name)
		if err != nil {
			return err
		}
		found := false
		for _, migration := range applied {
			found = found || migration.Version == version
		}
		if !found {
			return ErrSchemaOutOfDate
		}
	}
	return nil
}

// advisoryLock makes processes that migrate at once wait for each other.
type advisoryLock struct{}

func (advisoryLock) SessionLock(ctx context.Context, conn *sql.Conn) error {
	for {
		// A query that waits for the lock has a snapshot, which an index that is built concurrently waits for in turn.
		var locked bool
		if err := conn.QueryRowContext(ctx, "select pg_try_advisory_lock(72177)").Scan(&locked); err != nil || locked {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(100 * time.Millisecond):
		}
	}
}

func (advisoryLock) SessionUnlock(ctx context.Context, conn *sql.Conn) error {
	_, err := conn.ExecContext(ctx, "select pg_advisory_unlock(72177)")
	return err
}

// history keeps goose's record in the table femme has always had, with a checksum per file, so
// that existing databases need no conversion.
type history struct{ files fs.FS }

var _ database.StoreExtender = (*history)(nil)

func (h *history) Tablename() string { return "schema_migrations" }

func (h *history) TableExists(ctx context.Context, conn database.DBTxConn) (bool, error) {
	var exists bool
	err := conn.QueryRowContext(ctx, "select to_regclass('schema_migrations') is not null").Scan(&exists)
	return exists, err
}

func (h *history) CreateVersionTable(ctx context.Context, conn database.DBTxConn) error {
	_, err := conn.ExecContext(ctx, `create table if not exists schema_migrations (
  version int primary key, name text not null, checksum bytea not null,
  applied_at timestamptz not null default now())`)
	return err
}

func (h *history) Insert(ctx context.Context, conn database.DBTxConn, req database.InsertRequest) error {
	if req.Version == 0 {
		return nil // goose marks a new table with it, but no file belongs to it
	}
	name, sum, err := h.file(req.Version)
	if err != nil {
		return err
	}
	_, err = conn.ExecContext(ctx, "insert into schema_migrations (version, name, checksum) values ($1, $2, $3)", req.Version, name, sum)
	return err
}

func (h *history) Delete(ctx context.Context, conn database.DBTxConn, version int64) error {
	_, err := conn.ExecContext(ctx, "delete from schema_migrations where version = $1", version)
	return err
}

func (h *history) GetMigration(ctx context.Context, conn database.DBTxConn, version int64) (*database.GetMigrationResult, error) {
	result := &database.GetMigrationResult{IsApplied: true}
	if version == 0 {
		return result, nil
	}
	err := conn.QueryRowContext(ctx, "select applied_at from schema_migrations where version = $1", version).Scan(&result.Timestamp)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, database.ErrVersionNotFound
	}
	return result, err
}

func (h *history) GetLatestVersion(ctx context.Context, conn database.DBTxConn) (int64, error) {
	var version int64
	err := conn.QueryRowContext(ctx, "select coalesce(max(version), 0) from schema_migrations").Scan(&version)
	return version, err
}

// ListMigrations also refuses files that changed since they were applied.
func (h *history) ListMigrations(ctx context.Context, conn database.DBTxConn) ([]*database.ListMigrationsResult, error) {
	rows, err := conn.QueryContext(ctx, "select version, checksum from schema_migrations order by version desc")
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []*database.ListMigrationsResult
	for rows.Next() {
		var version int64
		var stored []byte
		if err := rows.Scan(&version, &stored); err != nil {
			return nil, err
		}
		_, sum, err := h.file(version)
		if err == nil && !bytes.Equal(sum, stored) {
			return nil, ErrMigrationChanged
		}
		// A database can be ahead of this program.
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return nil, err
		}
		out = append(out, &database.ListMigrationsResult{Version: version, IsApplied: true})
	}
	return append(out, &database.ListMigrationsResult{IsApplied: true}), rows.Err()
}

func (h *history) file(version int64) (name string, checksum []byte, err error) {
	names, err := fs.Glob(h.files, fmt.Sprintf("%04d_*.sql", version))
	if err != nil {
		return "", nil, err
	}
	if len(names) != 1 {
		return "", nil, fs.ErrNotExist
	}
	text, err := fs.ReadFile(h.files, names[0])
	if err != nil {
		return "", nil, err
	}
	// The checksums in existing databases are of the SQL without goose's own lines.
	var plain strings.Builder
	for line := range strings.Lines(string(text)) {
		if !strings.HasPrefix(line, "-- +goose ") {
			plain.WriteString(line)
		}
	}
	sum := sha256.Sum256([]byte(plain.String()))
	return migrationName(names[0]), sum[:], nil
}

func migrationName(file string) string {
	_, name, _ := strings.Cut(strings.TrimSuffix(file, ".sql"), "_")
	return name
}
