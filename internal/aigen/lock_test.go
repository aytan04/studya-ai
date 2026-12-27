package aigen

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
)

// newLocker is a RedisLocker on miniredis, which runs its Lua script. Its
// warnings go to logs.
func newLocker(t *testing.T) (*RedisLocker, *miniredis.Miniredis, *bytes.Buffer) {
	t.Helper()
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = rdb.Close() })
	logs := &bytes.Buffer{}
	return NewRedisLocker(rdb, slog.New(slog.NewTextHandler(logs, nil))), mr, logs
}

// take takes the lock key for a minute, and fails the test unless ok is
// want.
func take(t *testing.T, l *RedisLocker, key string, want bool) func() {
	t.Helper()
	unlock, ok, err := l.Lock(context.Background(), key, time.Minute)
	if err != nil || ok != want {
		t.Fatalf("Lock(%s) = %v, %v; want %v", key, ok, err, want)
	}
	return unlock
}

// One job per key: a second Lock waits for the first one's unlock, and
// another key is a lock of its own. The key lasts ttl.
func TestRedisLockerLocksOneKey(t *testing.T) {
	l, mr, _ := newLocker(t)
	unlock := take(t, l, "ai:gen:a", true)
	if ttl := mr.TTL("ai:gen:a"); ttl != time.Minute {
		t.Errorf("TTL = %v, want a minute", ttl)
	}
	take(t, l, "ai:gen:a", false)
	unlockOther := take(t, l, "ai:gen:b", true)

	unlock()
	if mr.Exists("ai:gen:a") || !mr.Exists("ai:gen:b") {
		t.Errorf("keys after the unlock: %v, want only ai:gen:b", mr.Keys())
	}
	take(t, l, "ai:gen:a", true)
	unlockOther()
}

// A lock that expired and was taken by another job stays when the first job
// gives its lock back late: only the token's owner deletes it.
func TestRedisLockerUnlocksOnlyItsOwnLock(t *testing.T) {
	l, mr, _ := newLocker(t)
	late := take(t, l, "ai:gen:a", true)
	mr.FastForward(time.Minute + time.Second)
	if mr.Exists("ai:gen:a") {
		t.Fatal("the lock did not expire")
	}
	next := take(t, l, "ai:gen:a", true)

	late()
	if !mr.Exists("ai:gen:a") {
		t.Fatal("a late unlock deleted the next job's lock")
	}
	next()
	if mr.Exists("ai:gen:a") {
		t.Error("the next job's unlock left its lock")
	}
}

// The lock is given back even when the request's context has ended: the
// client may have gone while the AI wrote.
func TestRedisLockerUnlocksAfterTheRequestEnded(t *testing.T) {
	l, mr, _ := newLocker(t)
	ctx, cancel := context.WithCancel(context.Background())
	unlock, ok, err := l.Lock(ctx, "ai:gen:a", time.Minute)
	if err != nil || !ok {
		t.Fatalf("Lock = %v, %v", ok, err)
	}
	cancel()
	unlock()
	if mr.Exists("ai:gen:a") {
		t.Error("the lock stayed after the request's context ended")
	}
}

// Redis down: Lock fails, so the feature answers 503 (LockUnavailable). An
// unlock that fails is a warning that names the key; the key expires by
// itself.
func TestRedisLockerWhenRedisIsDown(t *testing.T) {
	l, mr, logs := newLocker(t)
	unlock := take(t, l, "ai:gen:a", true)
	mr.Close()

	if _, ok, err := l.Lock(context.Background(), "ai:gen:b", time.Minute); err == nil || ok {
		t.Errorf("Lock = %v, %v; want an error", ok, err)
	}
	unlock()
	if log := logs.String(); !strings.Contains(log, "level=WARN") || !strings.Contains(log, "key=ai:gen:a") ||
		!strings.Contains(log, "expires_in=1m0s") {
		t.Errorf("got log %q, want a warning that names the key and its expiry", log)
	}
}

// A locker without a Redis client (a router built without one) fails
// instead of panicking.
func TestRedisLockerWithoutRedis(t *testing.T) {
	l := NewRedisLocker(nil, slog.New(slog.DiscardHandler))
	if _, ok, err := l.Lock(context.Background(), "ai:gen:a", time.Minute); err == nil || ok {
		t.Errorf("Lock = %v, %v; want an error", ok, err)
	}
}

// LockUnavailable is a 503 that keeps its cause for the request log.
func TestLockUnavailable(t *testing.T) {
	cause := errors.New("dial tcp: connection refused")
	err := LockUnavailable(cause)
	wantAppError(t, err, http.StatusServiceUnavailable, "Service temporarily unavailable")
	if !errors.Is(err, cause) {
		t.Errorf("%v does not wrap its cause", err)
	}
}
