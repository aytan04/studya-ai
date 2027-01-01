package main

import (
	"bytes"
	"context"
	"database/sql"
	"fmt"
	"io/fs"
	"math/rand/v2"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"github.com/pressly/goose/v3"
	"github.com/pressly/goose/v3/lock"

	"github.com/aytan04/studya/internal/testutil"
	"github.com/aytan04/studya/migrations"
)

// run refuses a wrong command line, and a missing DATABASE_URL, before it
// touches any database.
func TestRunRefusesBadArguments(t *testing.T) {
	ctx := context.Background()
	for _, c := range []struct {
		args []string
		url  string
		want string
	}{
		{nil, "postgres://x", "usage: migrate up|down|status|version"},
		{[]string{"up", "now"}, "postgres://x", "usage: migrate up|down|status|version"},
		{[]string{"sideways"}, "postgres://x", `unknown command "sideways"`},
		{[]string{"up"}, "", "DATABASE_URL is not set"},
	} {
		if err := run(ctx, c.args, c.url, &bytes.Buffer{}); err == nil || !strings.HasPrefix(err.Error(), c.want) {
			t.Errorf("run(%q, %q) = %v, want %q", c.args, c.url, err, c.want)
		}
	}
}

// A second migrate waits for the lock up to 5 minutes, asking every second:
// long enough for slow migrations, and it notices a free lock soon.
func TestLockWait(t *testing.T) {
	if lockRetry != 1 || lockTries != 300 {
		t.Errorf("the lock is asked for every %ds, %d times; want every 1s, for 5 minutes", lockRetry, lockTries)
	}
}

// A database that does not answer is an error of every command, which names
// the command.
func TestRunWithoutADatabase(t *testing.T) {
	for _, command := range []string{"up", "down", "status", "version"} {
		// Nothing listens on port 1.
		err := run(context.Background(), []string{command}, "postgres://nobody@127.0.0.1:1/none?connect_timeout=3", &bytes.Buffer{})
		if err == nil || !strings.HasPrefix(err.Error(), command+": ") {
			t.Errorf("run(%s) = %v, want an error that starts with the command", command, err)
		}
	}
}

// throwawayDB makes an empty database beside TEST_DATABASE_URL's, for one
// test, and drops it at the end. The tests go down to version 0, which
// drops every table: never on TEST_DATABASE_URL itself, which make test-db
// points at your database.
func throwawayDB(t *testing.T) string {
	t.Helper()
	admin := testutil.DB(t)
	name := "studya_migrate_test_" + strconv.FormatUint(rand.Uint64(), 36)
	if _, err := admin.Exec(context.Background(), "CREATE DATABASE "+name); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := admin.Exec(context.Background(), "DROP DATABASE IF EXISTS "+name+" WITH (FORCE)"); err != nil {
			t.Errorf("drop the throwaway database %s: %v", name, err)
		}
	})
	u, err := url.Parse(os.Getenv("TEST_DATABASE_URL"))
	if err != nil {
		t.Fatal(err)
	}
	u.Path = "/" + name
	return u.String()
}

// lastVersion is the number of the newest migration: 12 for 00012_….sql.
func lastVersion(t *testing.T) int64 {
	t.Helper()
	names, err := fs.Glob(migrations.FS, "*.sql")
	if err != nil || len(names) == 0 {
		t.Fatalf("the embedded migrations: %v, %v", names, err)
	}
	v, err := strconv.ParseInt(strings.SplitN(names[len(names)-1], "_", 2)[0], 10, 64)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

// mustRun runs one command and gives its output.
func mustRun(t *testing.T, dbURL string, args ...string) string {
	t.Helper()
	var out bytes.Buffer
	if err := run(context.Background(), args, dbURL, &out); err != nil {
		t.Fatalf("migrate %s: %v\n%s", strings.Join(args, " "), err, out.String())
	}
	return out.String()
}

// tableCount is how many tables the database has, goose's own table aside.
func tableCount(t *testing.T, dbURL string) int {
	t.Helper()
	db, err := sql.Open("pgx", dbURL)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var n int
	err = db.QueryRow(`SELECT count(*) FROM pg_tables WHERE schemaname = 'public' AND tablename <> 'goose_db_version'`).Scan(&n)
	if err != nil {
		t.Fatal(err)
	}
	return n
}

// up runs every migration on an empty database; down to 0 undoes them all
// (each Down undoes its Up); and up works again after that. A third up
// finds nothing left to do.
func TestUpDownToZeroAndUpAgain(t *testing.T) {
	dbURL := throwawayDB(t)
	last := lastVersion(t)

	out := mustRun(t, dbURL, "up")
	if !strings.Contains(out, "OK   00001_create_users.sql (") || !strings.HasSuffix(out, fmt.Sprintf("done: version %d\n", last)) {
		t.Errorf("up: %s", out)
	}
	if got := mustRun(t, dbURL, "version"); got != fmt.Sprintf("version %d\n", last) {
		t.Errorf("version after up: %q", got)
	}
	if got := mustRun(t, dbURL, "status"); strings.Count(got, "applied  ") != int(last) || strings.Contains(got, "pending") {
		t.Errorf("status after up: %s", got)
	}

	db, err := sql.Open("pgx", dbURL)
	if err != nil {
		t.Fatal(err)
	}
	p, err := newProvider(db)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.DownTo(context.Background(), 0); err != nil {
		t.Fatalf("down to 0: %v", err)
	}
	if err := p.Close(); err != nil {
		t.Fatal(err)
	}
	if got := mustRun(t, dbURL, "version"); got != "version 0\n" {
		t.Errorf("version after down to 0: %q", got)
	}
	if n := tableCount(t, dbURL); n != 0 {
		t.Errorf("%d tables left after down to 0, want none", n)
	}

	if out := mustRun(t, dbURL, "up"); !strings.HasSuffix(out, fmt.Sprintf("done: version %d\n", last)) {
		t.Errorf("up again: %s", out)
	}
	if out := mustRun(t, dbURL, "up"); out != fmt.Sprintf("the database is up to date: version %d\n", last) {
		t.Errorf("up with nothing to do: %q", out)
	}
}

// down rolls back the last migration only; up then runs it again. On a
// database without migrations, down has nothing to do, and that is fine.
func TestDownOneStep(t *testing.T) {
	dbURL := throwawayDB(t)
	last := lastVersion(t)
	if out := mustRun(t, dbURL, "down"); out != "no migration to roll back: version 0\n" {
		t.Errorf("down on an empty database: %q", out)
	}

	mustRun(t, dbURL, "up")
	out := mustRun(t, dbURL, "down")
	if !strings.HasPrefix(out, fmt.Sprintf("OK   %05d_", last)) || !strings.HasSuffix(out, fmt.Sprintf("done: version %d\n", last-1)) {
		t.Errorf("down: %s", out)
	}
	status := mustRun(t, dbURL, "status")
	if strings.Count(status, "applied  ") != int(last-1) || !strings.Contains(status, fmt.Sprintf("pending                    %05d_", last)) {
		t.Errorf("status after down: %s", status)
	}
	if out := mustRun(t, dbURL, "up"); !strings.HasPrefix(out, fmt.Sprintf("OK   %05d_", last)) ||
		!strings.HasSuffix(out, fmt.Sprintf("done: version %d\n", last)) {
		t.Errorf("up after down: %s", out)
	}
}

// While another session holds goose's advisory lock, as another migrate at
// work does, up waits; once the lock is free, up runs. So two migrates never
// run migrations at the same time.
func TestUpWaitsForTheLock(t *testing.T) {
	dbURL := throwawayDB(t)
	last := lastVersion(t)
	// version makes goose's table, so that only the lock can make up wait.
	mustRun(t, dbURL, "version")
	db, err := sql.Open("pgx", dbURL)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ctx := context.Background()
	other, err := db.Conn(ctx) // the session of "another migrate"
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	if _, err := other.ExecContext(ctx, "SELECT pg_advisory_lock($1)", lock.DefaultLockID); err != nil {
		t.Fatal(err)
	}

	var out bytes.Buffer
	done := make(chan error, 1)
	go func() { done <- run(ctx, []string{"up"}, dbURL, &out) }()
	select {
	case err := <-done:
		t.Fatalf("up ended while another session held the lock: %v\n%s", err, out.String())
	case <-time.After(2 * time.Second):
	}
	if _, err := other.ExecContext(ctx, "SELECT pg_advisory_unlock($1)", lock.DefaultLockID); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if err != nil || !strings.HasSuffix(out.String(), fmt.Sprintf("done: version %d\n", last)) {
			t.Errorf("up after the lock was free: %v\n%s", err, out.String())
		}
	case <-time.After(10 * time.Second):
		t.Fatal("up did not run once the lock was free")
	}
}

// Two migrates that start together on an empty database (two containers)
// both end well: one runs every migration, the other finds nothing left to
// do, and no migration runs twice. (On an empty database goose also retries
// the making of its own table, which both try at once.)
func TestTwoMigratesAtOnce(t *testing.T) {
	dbURL := throwawayDB(t)
	last := lastVersion(t)
	var wg sync.WaitGroup
	outs, errs := make([]bytes.Buffer, 2), make([]error, 2)
	for i := range 2 {
		wg.Go(func() { errs[i] = run(context.Background(), []string{"up"}, dbURL, &outs[i]) })
	}
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Fatalf("migrate %d: %v\n%s", i, err, outs[i].String())
		}
	}
	done := fmt.Sprintf("done: version %d\n", last)
	upToDate := fmt.Sprintf("the database is up to date: version %d\n", last)
	a, b := outs[0].String(), outs[1].String()
	if !(strings.HasSuffix(a, done) && b == upToDate) && !(strings.HasSuffix(b, done) && a == upToDate) {
		t.Errorf("want one that ran them all and one with nothing to do; got\n%s\nand\n%s", a, b)
	}

	db, err := sql.Open("pgx", dbURL)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var rows, versions int64
	if err := db.QueryRow(`SELECT count(*), count(DISTINCT version_id) FROM goose_db_version WHERE version_id > 0`).Scan(&rows, &versions); err != nil {
		t.Fatal(err)
	}
	if rows != last || versions != last {
		t.Errorf("goose_db_version has %d rows of %d versions, want %d of each", rows, versions, last)
	}
}

// When a migration fails, up says which one, and the ones before it stay
// applied.
func TestUpStopsAtTheFailingMigration(t *testing.T) {
	dbURL := throwawayDB(t)
	db, err := sql.Open("pgx", dbURL)
	if err != nil {
		t.Fatal(err)
	}
	p, err := goose.NewProvider(goose.DialectPostgres, db, fstest.MapFS{
		"00001_good.sql": {Data: []byte("-- +goose Up\nCREATE TABLE good (id int);\n-- +goose Down\nDROP TABLE good;\n")},
		"00002_bad.sql":  {Data: []byte("-- +goose Up\nCREATE TABLE bad (id nosuchtype);\n-- +goose Down\nDROP TABLE bad;\n")},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	var out bytes.Buffer
	err = up(context.Background(), p, &out)
	if err == nil || !strings.HasPrefix(err.Error(), "up: ") || !strings.Contains(err.Error(), "nosuchtype") {
		t.Errorf("up = %v, want the failing migration's error", err)
	}
	if got := out.String(); !strings.HasPrefix(got, "OK   00001_good.sql (") || !strings.HasSuffix(got, "FAIL 00002_bad.sql\n") {
		t.Errorf("up wrote %q", got)
	}
	if v, err := p.GetDBVersion(context.Background()); err != nil || v != 1 {
		t.Errorf("version %d, %v; want 1: the good migration stays", v, err)
	}
}
