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

	"github.com/aytan04/studya/internal/aigen"
)

// newTestLocker is a RedisLocker on miniredis, which runs its Lua script.
// Its warnings go to logs.
func newTestLocker(t *testing.T) (*aigen.RedisLocker, *miniredis.Miniredis, *bytes.Buffer) {
	t.Helper()
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = rdb.Close() })
	logs := &bytes.Buffer{}
	return aigen.NewRedisLocker(rdb, slog.New(slog.NewTextHandler(logs, nil))), mr, logs
}

// lock takes the lock of workbench id's generation, and fails the test
// unless ok is want.
func lock(t *testing.T, l *aigen.RedisLocker, workbenchID int64, want bool) func() {
	t.Helper()
	unlock, ok, err := l.Lock(context.Background(), generationLockKey(workbenchID), generationLockTTL)
	if err != nil || ok != want {
		t.Fatalf("Lock(workbench %d) = %v, %v; want %v", workbenchID, ok, err, want)
	}
	return unlock
}

// One generation per workbench: a second Lock waits for the first one's
// unlock, and another workbench has a lock of its own. The key expires by
// itself after generationLockTTL.
func TestRedisLockerLocksOneWorkbench(t *testing.T) {
	l, mr, _ := newTestLocker(t)
	unlock := lock(t, l, 12, true)
	if ttl := mr.TTL("ai:gen:workbench:12"); ttl != generationLockTTL {
		t.Errorf("TTL = %v, want %v", ttl, generationLockTTL)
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

// A question's regeneration has a lock of its own, "ai:regen:question:<id>",
// for 2 minutes: it does not stop the generation of a workbench with the same
// id, nor the regeneration of another question.
func TestRedisLockerLocksOneQuestion(t *testing.T) {
	l, mr, _ := newTestLocker(t)
	unlock, ok, err := l.Lock(context.Background(), regenerationLockKey(12), regenerationLockTTL)
	if err != nil || !ok {
		t.Fatalf("Lock = %v, %v", ok, err)
	}
	if ttl := mr.TTL("ai:regen:question:12"); ttl != 2*time.Minute {
		t.Errorf("TTL = %v, want 2 minutes", ttl)
	}
	if _, ok, _ := l.Lock(context.Background(), regenerationLockKey(12), regenerationLockTTL); ok {
		t.Error("a second regeneration of question 12 got the lock")
	}
	if _, ok, _ := l.Lock(context.Background(), regenerationLockKey(13), regenerationLockTTL); !ok {
		t.Error("question 13 did not get its own lock")
	}
	lock(t, l, 12, true) // workbench 12
	unlock()
	if mr.Exists("ai:regen:question:12") {
		t.Error("the unlock left the lock")
	}
}

// A lock that expired and was taken by another job stays when the first one
// gives its lock back late: only the token's owner deletes it.
func TestRedisLockerUnlocksOnlyItsOwnLock(t *testing.T) {
	l, mr, _ := newTestLocker(t)
	late := lock(t, l, 12, true)
	mr.FastForward(generationLockTTL + time.Second)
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
	unlock, ok, err := l.Lock(ctx, generationLockKey(12), generationLockTTL)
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

	if _, ok, err := l.Lock(context.Background(), generationLockKey(13), generationLockTTL); err == nil || ok {
		t.Errorf("Lock = %v, %v; want an error", ok, err)
	}
	unlock()
	if log := logs.String(); !strings.Contains(log, "level=WARN") || !strings.Contains(log, "key=ai:gen:workbench:12") ||
		!strings.Contains(log, "expires_in=3m0s") {
		t.Errorf("got log %q, want a warning that names the key and its expiry", log)
	}
}

// A locker without a Redis client (a router built without one) fails
// instead of panicking.
func TestRedisLockerWithoutRedis(t *testing.T) {
	l := aigen.NewRedisLocker(nil, slog.New(slog.DiscardHandler))
	if _, ok, err := l.Lock(context.Background(), generationLockKey(12), generationLockTTL); err == nil || ok {
		t.Errorf("Lock = %v, %v; want an error", ok, err)
	}
}
