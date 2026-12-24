package server

import (
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/alicebob/miniredis/v2"
	"github.com/gin-gonic/gin"
	"github.com/go-redis/redis_rate/v10"
	"github.com/redis/go-redis/v9"

	"github.com/aytan04/studya/internal/auth"
	"github.com/aytan04/studya/internal/db"
)

// Thirty uploads an hour per user, with the real limiter (redis_rate on
// miniredis), in the real middleware order: the first 30 reach the handler,
// the 31st gets 429. The limit counts per user, and only on the upload route.
//
// The requests name the workspace "abc", so the handler refuses them (400)
// before anything reaches the database or the storage: Queries needs no
// connection behind it, and Storage can be nil.
func TestUploadIsLimitedPerUser(t *testing.T) {
	gin.SetMode(gin.TestMode)
	cfg := testConfig()
	cfg.RateLimitEnabled = true
	rdb := redis.NewClient(&redis.Options{Addr: miniredis.RunT(t).Addr()})
	t.Cleanup(func() { _ = rdb.Close() })
	tokens := auth.NewTokenManager(cfg)
	r := NewRouter(Deps{
		Config:    cfg,
		Logger:    slog.New(slog.DiscardHandler),
		Queries:   db.New(nil),
		Tokens:    tokens,
		Blocklist: auth.NewRedisBlocklist(rdb),
		Limiter:   redis_rate.NewLimiter(rdb),
	})
	// send sends method to path as userID, and returns the status.
	send := func(userID int64, method, path string) int {
		t.Helper()
		pair, err := tokens.Issue(userID)
		if err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest(method, path, strings.NewReader(""))
		req.Header.Set("Authorization", "Bearer "+pair.AccessToken)
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		return rec.Code
	}

	const upload = "/api/v1/resources/upload?workspaceId=abc"
	for i := 1; i <= 30; i++ {
		if got := send(42, http.MethodPost, upload); got != http.StatusBadRequest {
			t.Fatalf("upload %d: got status %d, want 400 from the handler", i, got)
		}
	}
	if got := send(42, http.MethodPost, upload); got != http.StatusTooManyRequests {
		t.Errorf("upload 31: got status %d, want 429", got)
	}
	if got := send(43, http.MethodPost, upload); got != http.StatusBadRequest {
		t.Errorf("another user's first upload: got status %d, want 400 from the handler", got)
	}
	if got := send(42, http.MethodGet, "/api/v1/resources?workspaceId=abc"); got != http.StatusBadRequest {
		t.Errorf("a list by the same user: got status %d, want 400 from the handler", got)
	}
}
