package auth

import (
	"context"
	"errors"
	"math/rand/v2"
	"strconv"
	"testing"
	"time"

	"github.com/aytan04/studya/internal/testutil"
)

// The token blocklist on the test Redis (TEST_REDIS_URL): a revoked token
// stays revoked until it would have expired (the key's TTL), and another
// token is not revoked.
func TestBlocklistOnRealRedis(t *testing.T) {
	rdb := testutil.Redis(t)
	jti := "test-" + strconv.FormatUint(rand.Uint64(), 36)
	testutil.DeleteAtEnd(t, rdb, blocklistKey(jti))
	b := NewRedisBlocklist(rdb)
	ctx := context.Background()

	if err := b.Revoke(ctx, jti, time.Now().Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if revoked, err := b.IsRevoked(ctx, jti); err != nil || !revoked {
		t.Errorf("IsRevoked(the revoked token) = %v, %v; want true", revoked, err)
	}
	if ttl := rdb.TTL(ctx, blocklistKey(jti)).Val(); ttl <= 0 || ttl > time.Minute {
		t.Errorf("the key lives %v, want up to the token's expiry (1 minute)", ttl)
	}
	if revoked, err := b.IsRevoked(ctx, "test-"+strconv.FormatUint(rand.Uint64(), 36)); err != nil || revoked {
		t.Errorf("IsRevoked(another token) = %v, %v; want false", revoked, err)
	}
}

// The store of reset links on the test Redis: a saved hash is there for its
// TTL; DeleteIfMatch, a Lua script, deletes it only with the right hash, and
// only once.
func TestResetStoreOnRealRedis(t *testing.T) {
	rdb := testutil.Redis(t)
	userID := rand.Int64N(1<<40) + 1<<50 // no real user has such an id
	testutil.DeleteAtEnd(t, rdb, resetKey(userID))
	s := NewRedisResetStore(rdb)
	ctx := context.Background()

	if err := s.Save(ctx, userID, "hash-1", time.Minute); err != nil {
		t.Fatal(err)
	}
	if got, err := s.Get(ctx, userID); err != nil || got != "hash-1" {
		t.Errorf("Get = %q, %v; want hash-1", got, err)
	}
	if ttl := rdb.TTL(ctx, resetKey(userID)).Val(); ttl <= 0 || ttl > time.Minute {
		t.Errorf("the key lives %v, want up to 1 minute", ttl)
	}
	if deleted, err := s.DeleteIfMatch(ctx, userID, "hash-2"); err != nil || deleted {
		t.Errorf("DeleteIfMatch(a wrong hash) = %v, %v; want false", deleted, err)
	}
	if deleted, err := s.DeleteIfMatch(ctx, userID, "hash-1"); err != nil || !deleted {
		t.Errorf("DeleteIfMatch(the hash) = %v, %v; want true", deleted, err)
	}
	if deleted, err := s.DeleteIfMatch(ctx, userID, "hash-1"); err != nil || deleted {
		t.Errorf("DeleteIfMatch a second time = %v, %v; want false", deleted, err)
	}
	if _, err := s.Get(ctx, userID); !errors.Is(err, ErrResetTokenNotFound) {
		t.Errorf("Get after the delete: %v, want ErrResetTokenNotFound", err)
	}
}
