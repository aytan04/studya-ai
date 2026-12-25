package database_test

import (
	"context"
	"strings"
	"testing"

	"github.com/alicebob/miniredis/v2"

	"github.com/aytan04/studya/internal/database"
)

// NewRedis gives a client for a Redis that answers. A REDIS_URL that does
// not parse, and a Redis that does not answer, are errors that say which:
// main stops at startup with them.
func TestNewRedis(t *testing.T) {
	ctx := context.Background()
	mr := miniredis.RunT(t)
	rdb, err := database.NewRedis(ctx, "redis://"+mr.Addr()+"/0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rdb.Close() }()
	if err := rdb.Set(ctx, "key", "value", 0).Err(); err != nil || !mr.Exists("key") {
		t.Errorf("the client cannot write: %v", err)
	}

	if _, err := database.NewRedis(ctx, "http://localhost:6379"); err == nil || !strings.HasPrefix(err.Error(), "parse REDIS_URL: ") {
		t.Errorf("a URL that is not redis://: %v", err)
	}
	gone := miniredis.RunT(t)
	addr := gone.Addr()
	gone.Close() // nothing listens there any more
	_, err = database.NewRedis(ctx, "redis://"+addr+"/0?max_retries=-1")
	if err == nil || !strings.HasPrefix(err.Error(), "ping redis (is docker compose up?): ") {
		t.Errorf("a Redis that does not answer: %v", err)
	}
}

// NewPostgres refuses a DATABASE_URL that does not parse, and a database
// that does not answer, with errors that say which. (testPool shows that it
// connects to one that answers.)
func TestNewPostgresErrors(t *testing.T) {
	ctx := context.Background()
	if _, err := database.NewPostgres(ctx, "postgres://%zz"); err == nil || !strings.HasPrefix(err.Error(), "parse DATABASE_URL: ") {
		t.Errorf("a URL that does not parse: %v", err)
	}
	// Nothing listens on port 1.
	_, err := database.NewPostgres(ctx, "postgres://nobody@127.0.0.1:1/none?connect_timeout=3")
	if err == nil || !strings.HasPrefix(err.Error(), "ping postgres (is docker compose up?): ") {
		t.Errorf("a database that does not answer: %v", err)
	}
}
