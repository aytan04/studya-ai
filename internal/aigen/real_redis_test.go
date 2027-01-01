package aigen

import (
	"context"
	"log/slog"
	"math/rand/v2"
	"strconv"
	"testing"
	"time"

	"github.com/aytan04/studya/internal/testutil"
)

// The AI lock on the test Redis (TEST_REDIS_URL): SET NX gives it to one job
// at a time, for its TTL; the unlock, a Lua script, gives back only the job's
// own lock, never one that another job took after this one expired.
func TestLockOnRealRedis(t *testing.T) {
	rdb := testutil.Redis(t)
	key := "ai:lock:test:" + strconv.FormatUint(rand.Uint64(), 36)
	testutil.DeleteAtEnd(t, rdb, key)
	l := NewRedisLocker(rdb, slog.New(slog.DiscardHandler))
	ctx := context.Background()

	unlock, ok, err := l.Lock(ctx, key, time.Minute)
	if err != nil || !ok {
		t.Fatalf("Lock = %v, %v; want the lock", ok, err)
	}
	if _, ok, err := l.Lock(ctx, key, time.Minute); err != nil || ok {
		t.Errorf("a second Lock while the first is held = %v, %v; want false", ok, err)
	}
	if ttl := rdb.TTL(ctx, key).Val(); ttl <= 0 || ttl > time.Minute {
		t.Errorf("the lock lives %v, want up to 1 minute", ttl)
	}
	unlock()
	if n := rdb.Exists(ctx, key).Val(); n != 0 {
		t.Error("the unlock left the key")
	}

	unlock, ok, err = l.Lock(ctx, key, time.Minute)
	if err != nil || !ok {
		t.Fatalf("Lock after the unlock = %v, %v; want the lock", ok, err)
	}
	// As if this lock had expired, and another job had taken the key since.
	if err := rdb.Set(ctx, key, "another job's token", time.Minute).Err(); err != nil {
		t.Fatal(err)
	}
	unlock()
	if got := rdb.Get(ctx, key).Val(); got != "another job's token" {
		t.Errorf("the key holds %q after the old unlock: it deleted another job's lock", got)
	}
}
