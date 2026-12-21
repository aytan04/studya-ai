package auth

import (
	"context"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
)

// newTestRedis returns a client on a fresh in-memory Redis (miniredis), and
// that Redis, so a test can read its keys, move its clock or close it. Both go
// away when the test ends.
func newTestRedis(t *testing.T) (*redis.Client, *miniredis.Miniredis) {
	t.Helper()
	mr := miniredis.RunT(t)
	// One attempt per command: with Redis closed, a test fails at once instead
	// of waiting out retries and backoff.
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr(), MaxRetries: -1, DialerRetries: 1})
	t.Cleanup(func() { _ = rdb.Close() })
	return rdb, mr
}

// newTestBlocklist returns a RedisBlocklist on newTestRedis, and that Redis.
func newTestBlocklist(t *testing.T) (*RedisBlocklist, *miniredis.Miniredis) {
	t.Helper()
	rdb, mr := newTestRedis(t)
	return NewRedisBlocklist(rdb), mr
}

func TestRedisBlocklist(t *testing.T) {
	b, mr := newTestBlocklist(t)
	now := time.Now()
	b.now = func() time.Time { return now }
	ctx := context.Background()

	if err := b.Revoke(ctx, "jti-1", now.Add(time.Minute)); err != nil {
		t.Fatalf("Revoke: %v", err)
	}
	if revoked, err := b.IsRevoked(ctx, "jti-1"); !revoked || err != nil {
		t.Errorf("IsRevoked(revoked jti) = %v, %v; want true, nil", revoked, err)
	}
	if revoked, err := b.IsRevoked(ctx, "jti-2"); revoked || err != nil {
		t.Errorf("IsRevoked(other jti) = %v, %v; want false, nil", revoked, err)
	}
	const key = "auth:blocklist:jti-1"
	if val, err := mr.Get(key); val != "1" || err != nil {
		t.Errorf("%s = %q, %v; want \"1\"", key, val, err)
	}
	// The key lives as long as the token could still be used: expiresAt - now.
	if ttl := mr.TTL(key); ttl != time.Minute {
		t.Errorf("%s expires in %v, want 1m", key, ttl)
	}
	// Past the token's expiry the entry is gone, and so is the need for it.
	mr.FastForward(time.Minute + time.Second)
	if revoked, err := b.IsRevoked(ctx, "jti-1"); revoked || err != nil {
		t.Errorf("IsRevoked after expiry = %v, %v; want false, nil", revoked, err)
	}
}

// An expired token needs no entry, and gets none. The blocklist's clock runs an
// hour ahead: only by that clock have these tokens expired.
func TestRevokeSkipsExpiredTokens(t *testing.T) {
	b, mr := newTestBlocklist(t)
	now := time.Now().Add(time.Hour)
	b.now = func() time.Time { return now }

	for name, expiresAt := range map[string]time.Time{"expires now": now, "expired": now.Add(-time.Minute)} {
		if err := b.Revoke(context.Background(), "jti", expiresAt); err != nil {
			t.Errorf("%s: Revoke = %v, want nil", name, err)
		}
	}
	if keys := mr.Keys(); len(keys) != 0 {
		t.Errorf("stored %v, want nothing", keys)
	}
}

// With Redis closed the blocklist cannot tell whether a token was revoked, and
// must say so with an error, never answer "not revoked".
func TestBlocklistReturnsRedisErrors(t *testing.T) {
	b, mr := newTestBlocklist(t)
	mr.Close()
	ctx := context.Background()

	if err := b.Revoke(ctx, "jti", time.Now().Add(time.Minute)); err == nil {
		t.Error("Revoke succeeded with Redis closed")
	}
	if revoked, err := b.IsRevoked(ctx, "jti"); err == nil {
		t.Errorf("IsRevoked = %v, nil with Redis closed; want an error", revoked)
	}
}
