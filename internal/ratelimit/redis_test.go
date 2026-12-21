package ratelimit

import (
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"

	"github.com/alicebob/miniredis/v2"
	"github.com/gin-gonic/gin"
	"github.com/go-redis/redis_rate/v10"
	"github.com/redis/go-redis/v9"
)

// The real redis_rate limiter, on miniredis, which runs its Lua scripts: the
// login limit lets five requests through in a minute and refuses the sixth.
func TestLoginLimitWithRedis(t *testing.T) {
	gin.SetMode(gin.TestMode)
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = rdb.Close() })
	r := gin.New()
	r.POST("/auth/login", Middleware(redis_rate.NewLimiter(rdb), Login.Name, Login.Limit, Login.Key, testLogger),
		func(c *gin.Context) { c.Status(http.StatusNoContent) })

	for i := 1; i <= 6; i++ {
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/auth/login", nil))

		if i <= 5 {
			if rec.Code != http.StatusNoContent || rec.Header().Get("X-RateLimit-Remaining") != strconv.Itoa(5-i) {
				t.Fatalf("request %d: got status %d, %s left; want 204, %d left", i, rec.Code, rec.Header().Get("X-RateLimit-Remaining"), 5-i)
			}
			continue
		}
		// 5 per minute is one every 12 seconds, so the sixth may come again in at most 12.
		retry, err := strconv.Atoi(rec.Header().Get("Retry-After"))
		if rec.Code != http.StatusTooManyRequests || err != nil || retry < 1 || retry > 12 {
			t.Errorf("request 6: got status %d, Retry-After %q; want 429 and 1 to 12 seconds", rec.Code, rec.Header().Get("Retry-After"))
		}
	}
	// redis_rate puts "rate:" in front of the key Middleware gives it.
	if !mr.Exists("rate:rl:login:192.0.2.1") {
		t.Errorf("got keys %q, want rate:rl:login:192.0.2.1", mr.Keys())
	}
}
