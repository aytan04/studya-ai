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

// Twenty invites an hour per user, with the real limiter (redis_rate on
// miniredis), in the real middleware order: the first 20 reach the handler,
// the 21st gets 429. The limit counts per user, and only on the invite route.
//
// The requests name the workspace "abc", so the handler refuses them (400
// Invalid id) before anything reaches the database: Queries needs no
// connection behind it.
func TestInviteIsLimitedPerUser(t *testing.T) {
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
	// send posts body to path as userID, and returns the status.
	send := func(userID int64, path, body string) int {
		t.Helper()
		pair, err := tokens.Issue(userID)
		if err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+pair.AccessToken)
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		return rec.Code
	}

	const invites, body = "/api/v1/workspaces/abc/invites", `{"email":"ana@example.com","role":"member"}`
	for i := 1; i <= 20; i++ {
		if got := send(42, invites, body); got != http.StatusBadRequest {
			t.Fatalf("invite %d: got status %d, want 400 from the handler", i, got)
		}
	}
	if got := send(42, invites, body); got != http.StatusTooManyRequests {
		t.Errorf("invite 21: got status %d, want 429", got)
	}
	if got := send(43, invites, body); got != http.StatusBadRequest {
		t.Errorf("another user's first invite: got status %d, want 400 from the handler", got)
	}
	if got := send(42, "/api/v1/invites/accept", `{}`); got != http.StatusBadRequest {
		t.Errorf("an accept by the same user: got status %d, want 400 from the handler", got)
	}
}
