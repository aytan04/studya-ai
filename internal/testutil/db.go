// Package testutil holds what the tests of every package share: the test
// database (DB, Tx) and factories that put rows in it (NewUser,
// NewWorkspace, …), the test Redis (Redis), and helpers that send a request
// to a router and read its answer (Do, MustOK, …).
//
// It imports only packages at the bottom of the app (database, db,
// response, storage). The tests of a package are internal tests (package
// workspace, not workspace_test), and Go refuses an import cycle: if
// testutil imported workspace, workspace's tests could not import testutil.
// The real router is in package servertest, which imports every feature
// package through server.
//
// A test uses the database in one of two ways:
//
//   - Tx: one transaction, rolled back when the test ends. It is fast and
//     leaves nothing behind. Use it for queries and repositories.
//   - DB, the pool: what the test does is committed for real. Use it with
//     the real router (servertest), for requests at the same moment, and to
//     test "the second insert fails, so the first is undone": in a Tx, a
//     savepoint would undo even a statement that wrongly ran outside the
//     transaction, and hide the bug.
//
// Either way NewUser deletes its user when the test ends. Every row hangs
// off a user (every foreign key to users is ON DELETE CASCADE or SET NULL,
// and every workspace has an owner), so that deletes the rest too.
//
// The test database may be the developer's own (make test-db uses
// DATABASE_URL), and the tests of other packages run at the same time: a
// test must never count or change rows that it did not make.
package testutil

import (
	"context"
	"fmt"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// The tests of one package run in one program, the test binary, which
// opens one pool, once. Each package has a binary of its own.
var (
	poolOnce sync.Once
	pool     *pgxpool.Pool
	poolErr  error
)

// DB returns the pool of the test database, TEST_DATABASE_URL. Without the
// variable it skips the test; when the database does not answer, it fails
// the test. Every test of the package shares the pool, which is never
// closed: it ends with the test binary.
func DB(t testing.TB) *pgxpool.Pool {
	t.Helper()
	url := os.Getenv("TEST_DATABASE_URL")
	if url == "" {
		t.Skip("TEST_DATABASE_URL is not set; run make test-db")
	}
	poolOnce.Do(func() {
		pool, poolErr = connect(url)
	})
	if poolErr != nil {
		t.Fatalf("connect to TEST_DATABASE_URL: %v", poolErr)
	}
	return pool
}

// connect opens the pool as the app does (database.NewPostgres: at most 10
// connections, and a ping), but it closes a connection that has been idle
// for 2 seconds. The tests of many packages run at the same time, each
// package with a pool of its own, and Postgres takes only 100 connections:
// a pool that kept the 10 connections of one busy test would keep them from
// the other packages.
func connect(url string) (*pgxpool.Pool, error) {
	cfg, err := pgxpool.ParseConfig(url)
	if err != nil {
		return nil, fmt.Errorf("parse TEST_DATABASE_URL: %w", err)
	}
	cfg.MaxConns = 10
	cfg.MaxConnIdleTime = 2 * time.Second
	cfg.HealthCheckPeriod = time.Second // when the pool closes the idle connections
	p, err := pgxpool.NewWithConfig(context.Background(), cfg)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := p.Ping(ctx); err != nil {
		p.Close()
		return nil, fmt.Errorf("ping postgres (is docker compose up?): %w", err)
	}
	return p, nil
}

// Tx begins a transaction on the test database and rolls it back when the
// test ends, so the test leaves no rows behind. Code that runs its own
// transaction (database.WithTx) gets a savepoint inside this one.
//
// Everything in a Tx runs on one connection: now() is the same moment for
// every row, and no other session sees the rows. A test that needs either
// uses DB.
func Tx(t testing.TB) pgx.Tx {
	t.Helper()
	tx, err := DB(t).Begin(context.Background())
	if err != nil {
		t.Fatalf("begin a transaction: %v", err)
	}
	// A rollback fails only when the connection is gone, and then Postgres
	// has undone the transaction itself.
	t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
	return tx
}
