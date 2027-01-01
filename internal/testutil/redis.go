package testutil

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"

	"github.com/aytan04/studya/internal/database"
)

// Redis returns a client of the test Redis, TEST_REDIS_URL. Without the
// variable it skips the test, as DB does without TEST_DATABASE_URL; when that
// Redis does not answer, it fails the test. The client closes when the test
// ends.
//
// Most tests use miniredis, a Redis inside the test. The tests that take
// Redis check what only the real one can show: its commands and its Lua
// scripts, as the server's Redis runs them. The test Redis may be your own
// (make test-db uses REDIS_URL), so such a test uses keys of its own, and
// deletes them (DeleteAtEnd).
func Redis(t testing.TB) *redis.Client {
	t.Helper()
	url := os.Getenv("TEST_REDIS_URL")
	if url == "" {
		t.Skip("TEST_REDIS_URL is not set; run make test-db")
	}
	rdb, err := database.NewRedis(context.Background(), url)
	if err != nil {
		t.Fatalf("connect to TEST_REDIS_URL: %v", err)
	}
	t.Cleanup(func() { _ = rdb.Close() })
	return rdb
}

// DeleteAtEnd deletes keys from rdb when the test ends. A delete that fails
// fails the test.
func DeleteAtEnd(t testing.TB, rdb *redis.Client, keys ...string) {
	t.Helper()
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := rdb.Del(ctx, keys...).Err(); err != nil {
			t.Errorf("delete the test's Redis keys %q: %v", keys, err)
		}
	})
}
