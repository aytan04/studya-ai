package ratelimit

import (
	"context"
	"errors"
	"math/rand/v2"
	"net/http"
	"testing"
	"time"

	"github.com/go-redis/redis_rate/v10"

	"github.com/aytan04/studya/internal/response"
	"github.com/aytan04/studya/internal/testutil"
)

// The real limiter on the test Redis (TEST_REDIS_URL): redis_rate's Lua
// script as Redis itself runs it. ws-ticket lets a user take 30 tickets in a
// minute and refuses the 31st, with a wait of 1 to 2 seconds (30 a minute
// is one every 2 seconds).
func TestLimitOnRealRedis(t *testing.T) {
	rdb := testutil.Redis(t)
	userID := rand.Int64N(1<<40) + 1<<50 // no real user has such an id
	key := "rate:rl:" + WSTicket.Name + ":" + UserKey(userID)
	testutil.DeleteAtEnd(t, rdb, key)
	limit := Builder{Limiter: redis_rate.NewLimiter(rdb), Logger: testLogger, Enabled: true}.ForUser(WSTicket)

	ctx := context.Background()
	for i := 1; i <= 30; i++ {
		if err := limit(ctx, userID); err != nil {
			t.Fatalf("ticket %d: %v", i, err)
		}
	}
	var appErr *response.AppError
	err := limit(ctx, userID)
	if !errors.As(err, &appErr) || appErr.Status != http.StatusTooManyRequests ||
		appErr.RetryAfter < time.Second || appErr.RetryAfter > 2*time.Second {
		t.Errorf("ticket 31: %v, want a 429 with a wait of 1 to 2 seconds", err)
	}
	if n := rdb.Exists(ctx, key).Val(); n != 1 {
		t.Errorf("Redis has no key %s: the limit did not count there", key)
	}
}
