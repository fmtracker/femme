package app

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgconn/ctxwatch"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Open connects to the database and fails when it does not answer.
func Open(ctx context.Context, url string, size int32) (*pgxpool.Pool, error) {
	c, err := pgxpool.ParseConfig(url)
	if err != nil {
		return nil, err
	}
	c.MaxConns = size
	// A new connection answers its first queries many times slower, so those at hand are kept for a day.
	c.MaxConnLifetime, c.MaxConnIdleTime = 24*time.Hour, 24*time.Hour
	c.ConnConfig.DefaultQueryExecMode = planned
	// A read whose client left is cancelled at the server. By default pgx closes the connection instead.
	c.ConnConfig.BuildContextWatcherHandler = func(conn *pgconn.PgConn) ctxwatch.Handler {
		return &pgconn.CancelRequestContextWatcherHandler{Conn: conn, DeadlineDelay: 5 * time.Second}
	}
	// Compiling a search takes PostgreSQL longer than running it. A pooler may refuse this as a parameter of
	// the connection.
	c.AfterConnect = func(ctx context.Context, conn *pgx.Conn) error {
		_, err := conn.Exec(ctx, "set jit = off")
		return err
	}
	pool, err := pgxpool.NewWithConfig(ctx, c)
	if err != nil {
		return nil, err
	}
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		return nil, err
	}
	return pool, nil
}

const (
	// planned has PostgreSQL plan a query for its values each time, since someone's 200,000 plays need
	// another plan than someone's 20. Nothing stays prepared, so that migrations can run meanwhile. The
	// first use of a query on a connection takes two round trips, so a pooler in between must pool
	// sessions, not transactions.
	planned = pgx.QueryExecModeCacheDescribe
	// prepared keeps the statement and soon its plan. A migration that changes the type of a column it
	// returns makes it fail once on each connection.
	prepared = pgx.QueryExecModeCacheStatement
)

// patient is a pool that gives up on a free connection after 10 seconds, without limiting the query.
type patient struct {
	pool *pgxpool.Pool
	mode pgx.QueryExecMode
}

func (p patient) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	conn, err := acquire(ctx, p.pool)
	if err != nil {
		return pgconn.CommandTag{}, err
	}
	defer conn.Release()
	return conn.Exec(ctx, sql, append([]any{p.mode}, args...)...)
}

func (p patient) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	conn, err := acquire(ctx, p.pool)
	if err != nil {
		return nil, err
	}
	rows, err := conn.Query(ctx, sql, append([]any{p.mode}, args...)...)
	if err != nil {
		conn.Release()
		return nil, err
	}
	return &releasing{Rows: rows, conn: conn}, nil
}

func (p patient) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	rows, err := p.Query(ctx, sql, args...)
	return firstRow{rows, err}
}

type releasing struct {
	pgx.Rows
	conn *pgxpool.Conn
}

func (r *releasing) Next() bool {
	more := r.Rows.Next()
	if !more {
		r.Close()
	}
	return more
}

func (r *releasing) Close() {
	r.Rows.Close()
	if r.conn != nil {
		r.conn.Release()
		r.conn = nil
	}
}

type firstRow struct {
	rows pgx.Rows
	err  error
}

func (r firstRow) Scan(dest ...any) error {
	if r.err != nil {
		return r.err
	}
	defer r.rows.Close()
	if !r.rows.Next() {
		if err := r.rows.Err(); err != nil {
			return err
		}
		return pgx.ErrNoRows
	}
	if err := r.rows.Scan(dest...); err != nil {
		return err
	}
	r.rows.Close()
	return r.rows.Err()
}

// Sleep waits unless ctx ends first.
func Sleep(ctx context.Context, d time.Duration) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(d):
		return nil
	}
}
