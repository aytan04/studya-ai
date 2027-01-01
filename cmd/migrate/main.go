// Command migrate runs the database migrations, which are inside it
// (package migrations): the Docker image runs it before the API, and the
// Makefile's migrate targets run it with go run. It uses goose as a library,
// so no goose tool needs to be installed.
//
//	migrate up        run every migration that the database does not have yet
//	migrate down      roll back the last migration that ran (one step)
//	migrate status    list every migration: applied (and when), or pending
//	migrate version   print the database's version: the last migration that ran
//
// It reads DATABASE_URL, from .env too as the API does, and exits with 1 on
// an error. While it works, it holds a Postgres advisory lock: two migrates
// that start together on one database take turns, so no migration runs twice.
package main

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"
	"time"

	_ "github.com/jackc/pgx/v5/stdlib" // the database/sql driver "pgx", which goose uses
	"github.com/joho/godotenv"
	"github.com/pressly/goose/v3"
	"github.com/pressly/goose/v3/lock"

	"github.com/aytan04/studya/migrations"
)

const usage = `usage: migrate up|down|status|version

  up       run every migration that the database does not have yet
  down     roll back the last migration that ran (one step)
  status   list every migration: applied (and when), or pending
  version  print the database's version: the last migration that ran`

// How a second migrate waits while another one holds the lock: it asks for
// it again every lockRetry seconds, up to lockTries times (5 minutes).
const (
	lockRetry = 1
	lockTries = 300
)

func main() {
	// .env is for local development, as for the API; in the Docker image the
	// settings come from the environment.
	_ = godotenv.Load()
	// Ctrl+C or docker stop: the migration that runs is rolled back (each one
	// runs in a transaction), and the lock is given back.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	err := run(ctx, os.Args[1:], os.Getenv("DATABASE_URL"), os.Stdout)
	stop()
	if err != nil {
		fmt.Fprintln(os.Stderr, "migrate:", err)
		os.Exit(1)
	}
}

// run runs the command in args on the database at dbURL, and writes what
// it did to out.
func run(ctx context.Context, args []string, dbURL string, out io.Writer) error {
	if len(args) != 1 {
		return errors.New(usage)
	}
	command := args[0]
	switch command {
	case "up", "down", "status", "version":
	default:
		return fmt.Errorf("unknown command %q\n%s", command, usage)
	}
	if dbURL == "" {
		return errors.New("DATABASE_URL is not set")
	}
	db, err := sql.Open("pgx", dbURL)
	if err != nil {
		return err
	}
	provider, err := newProvider(db)
	if err != nil {
		_ = db.Close()
		return err
	}
	defer provider.Close() // it closes db too

	switch command {
	case "up":
		return up(ctx, provider, out)
	case "down":
		return down(ctx, provider, out)
	case "status":
		return status(ctx, provider, out)
	default:
		return version(ctx, provider, out)
	}
}

// newProvider gives goose's Provider of our migrations on db. Its session
// locker takes a Postgres advisory lock (pg_try_advisory_lock) for up and
// down, and gives it back when they end; Postgres gives it back too when the
// connection ends, so a migrate that crashes does not keep it.
func newProvider(db *sql.DB) (*goose.Provider, error) {
	locker, err := lock.NewPostgresSessionLocker(lock.WithLockTimeout(lockRetry, lockTries))
	if err != nil {
		return nil, err
	}
	return goose.NewProvider(goose.DialectPostgres, db, migrations.FS, goose.WithSessionLocker(locker))
}

// up runs every migration that the database does not have yet, in order,
// and says which ran. When one fails, the ones before it stay applied.
func up(ctx context.Context, p *goose.Provider, out io.Writer) error {
	results, err := p.Up(ctx)
	if err != nil {
		var partial *goose.PartialError
		if errors.As(err, &partial) {
			for _, r := range partial.Applied {
				printResult(out, r)
			}
			fmt.Fprintf(out, "FAIL %s\n", partial.Failed.Source.Path)
		}
		return fmt.Errorf("up: %w", err)
	}
	for _, r := range results {
		printResult(out, r)
	}
	v, err := p.GetDBVersion(ctx)
	if err != nil {
		return fmt.Errorf("up: %w", err)
	}
	if len(results) == 0 {
		fmt.Fprintf(out, "the database is up to date: version %d\n", v)
	} else {
		fmt.Fprintf(out, "done: version %d\n", v)
	}
	return nil
}

// down rolls back the last migration that ran. A database with none has
// nothing to roll back, which is not an error.
func down(ctx context.Context, p *goose.Provider, out io.Writer) error {
	result, err := p.Down(ctx)
	if errors.Is(err, goose.ErrNoNextVersion) {
		fmt.Fprintln(out, "no migration to roll back: version 0")
		return nil
	}
	if err != nil {
		return fmt.Errorf("down: %w", err)
	}
	printResult(out, result)
	v, err := p.GetDBVersion(ctx)
	if err != nil {
		return fmt.Errorf("down: %w", err)
	}
	fmt.Fprintf(out, "done: version %d\n", v)
	return nil
}

// status lists every migration, oldest first: "applied" with the time it
// ran (UTC), or "pending".
func status(ctx context.Context, p *goose.Provider, out io.Writer) error {
	statuses, err := p.Status(ctx)
	if err != nil {
		return fmt.Errorf("status: %w", err)
	}
	for _, s := range statuses {
		if s.State == goose.StateApplied {
			fmt.Fprintf(out, "applied  %s  %s\n", s.AppliedAt.UTC().Format("2006-01-02 15:04"), s.Source.Path)
		} else {
			fmt.Fprintf(out, "pending  %-16s  %s\n", "", s.Source.Path)
		}
	}
	return nil
}

// version prints the database's version: the number of the last migration
// that ran, 0 when none has.
func version(ctx context.Context, p *goose.Provider, out io.Writer) error {
	v, err := p.GetDBVersion(ctx)
	if err != nil {
		return fmt.Errorf("version: %w", err)
	}
	fmt.Fprintf(out, "version %d\n", v)
	return nil
}

// printResult writes one migration that ran, the way goose's tool does:
// "OK   00001_create_users.sql (12ms)".
func printResult(out io.Writer, r *goose.MigrationResult) {
	fmt.Fprintf(out, "OK   %s (%v)\n", r.Source.Path, r.Duration.Round(time.Millisecond))
}
