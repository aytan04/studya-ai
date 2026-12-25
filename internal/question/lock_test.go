package question

import (
	"bytes"
	"context"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
)

// newTestLocker is a RedisLocker on miniredis, which runs its Lua script.
// Its warnings go to logs.
func newTestLocker(t *testing.T) (*RedisLocker, *miniredis.Miniredis, *bytes.Buffer) {
	t.Helper()
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = rdb.Close() })
	logs := &bytes.Buffer{}
	return NewRedisLocker(rdb, slog.New(slog.NewTextHandler(logs, nil))), mr, logs
}

// lock takes the workbench's lock, and fails the test unless ok is want.
func lock(t *testing.T, l *RedisLocker, workbenchID int64, want bool) func() {
	t.Helper()
	unlock, ok, err := l.Lock(context.Background(), workbenchID)
	if err != nil || ok != want {
		t.Fatalf("Lock(%d) = %v, %v; want %v", workbenchID, ok, err, want)
	}
	return unlock
}

// One generation per workbench: a second Lock waits for the first one's
// unlock, and another workbench has a lock of its own. The key expires by
// itself after lockTTL.
func TestRedisLockerLocksOneWorkbench(t *testing.T) {
	l, mr, _ := newTestLocker(t)
	unlock := lock(t, l, 12, true)
	if ttl := mr.TTL("ai:gen:workbench:12"); ttl != lockTTL {
		t.Errorf("TTL = %v, want %v", ttl, lockTTL)
	}
	lock(t, l, 12, false)
	unlockOther := lock(t, l, 13, true)

	unlock()
	if mr.Exists("ai:gen:workbench:12") || !mr.Exists("ai:gen:workbench:13") {
		t.Errorf("keys after the unlock: %v, want only workbench 13's", mr.Keys())
	}
	lock(t, l, 12, true)
	unlockOther()
}

// A lock that expired and was taken by another generation stays when the
// first one gives its lock back late: only the token's owner deletes it.
func TestRedisLockerUnlocksOnlyItsOwnLock(t *testing.T) {
	l, mr, _ := newTestLocker(t)
	late := lock(t, l, 12, true)
	mr.FastForward(lockTTL + time.Second)
	if mr.Exists("ai:gen:workbench:12") {
		t.Fatal("the lock did not expire")
	}
	next := lock(t, l, 12, true)

	late()
	if !mr.Exists("ai:gen:workbench:12") {
		t.Fatal("a late unlock deleted the next generation's lock")
	}
	next()
	if mr.Exists("ai:gen:workbench:12") {
		t.Error("the next generation's unlock left its lock")
	}
}

// The lock is given back even when the request's context has ended: the
// client may have gone while the AI wrote.
func TestRedisLockerUnlocksAfterTheRequestEnded(t *testing.T) {
	l, mr, _ := newTestLocker(t)
	ctx, cancel := context.WithCancel(context.Background())
	unlock, ok, err := l.Lock(ctx, 12)
	if err != nil || !ok {
		t.Fatalf("Lock = %v, %v", ok, err)
	}
	cancel()
	unlock()
	if mr.Exists("ai:gen:workbench:12") {
		t.Error("the lock stayed after the request's context ended")
	}
}

// Redis down: Lock fails, so the service answers 503. An unlock that fails is
// a warning; the key expires by itself.
func TestRedisLockerWhenRedisIsDown(t *testing.T) {
	l, mr, logs := newTestLocker(t)
	unlock := lock(t, l, 12, true)
	mr.Close()

	if _, ok, err := l.Lock(context.Background(), 13); err == nil || ok {
		t.Errorf("Lock = %v, %v; want an error", ok, err)
	}
	unlock()
	if log := logs.String(); !strings.Contains(log, "level=WARN") || !strings.Contains(log, "key=ai:gen:workbench:12") {
		t.Errorf("got log %q, want a warning that names the key", log)
	}
}

// A locker without a Redis client (a router built without one) fails
// instead of panicking.
func TestRedisLockerWithoutRedis(t *testing.T) {
	l := NewRedisLocker(nil, slog.New(slog.DiscardHandler))
	if _, ok, err := l.Lock(context.Background(), 12); err == nil || ok {
		t.Errorf("Lock = %v, %v; want an error", ok, err)
	}
}
