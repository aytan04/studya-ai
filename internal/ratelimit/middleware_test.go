package ratelimit

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/go-redis/redis_rate/v10"

	"github.com/aytan04/studya/internal/auth"
	"github.com/aytan04/studya/internal/config"
)

// The middleware on a fake Limiter. redis_test.go runs the real one.

var testLogger = slog.New(slog.DiscardHandler)

// testRule is a limit of 5 per minute by IP, like the login limit, but kept
// here so these tests do not change when the login limit does.
var testRule = Rule{"test", redis_rate.PerMinute(5), ByIP}

// fakeLimiter answers every Allow with res or err, and records the keys it was
// asked about.
type fakeLimiter struct {
	res  *redis_rate.Result
	err  error
	keys []string
}

func (f *fakeLimiter) Allow(_ context.Context, key string, _ redis_rate.Limit) (*redis_rate.Result, error) {
	f.keys = append(f.keys, key)
	return f.res, f.err
}

// limited is Middleware for testRule on l.
func limited(l Limiter, logger *slog.Logger) gin.HandlerFunc {
	return Middleware(l, testRule.Name, testRule.Limit, testRule.Key, logger)
}

// serve sends one request through mw, and reports whether the handler behind
// it ran.
func serve(t *testing.T, mw gin.HandlerFunc) (rec *httptest.ResponseRecorder, ran bool) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.GET("/limited", mw, func(c *gin.Context) {
		ran = true
		c.Status(http.StatusNoContent)
	})
	rec = httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/limited", nil))
	return rec, ran
}

// wantHeaders checks each header; "" means it must be absent.
func wantHeaders(t *testing.T, rec *httptest.ResponseRecorder, want map[string]string) {
	t.Helper()
	for header, value := range want {
		if got := rec.Header().Get(header); got != value {
			t.Errorf("%s: %q, want %q", header, got, value)
		}
	}
}

func TestMiddlewareLetsThroughWithinTheLimit(t *testing.T) {
	l := &fakeLimiter{res: &redis_rate.Result{Allowed: 1, Remaining: 4, RetryAfter: -1}}
	rec, ran := serve(t, limited(l, testLogger))

	if !ran || rec.Code != http.StatusNoContent {
		t.Fatalf("handler ran: %v, status %d; want it to run", ran, rec.Code)
	}
	// httptest.NewRequest comes from 192.0.2.1.
	if got := strings.Join(l.keys, ","); got != "rl:test:192.0.2.1" {
		t.Errorf("counted %q, want rl:test:192.0.2.1", got)
	}
	wantHeaders(t, rec, map[string]string{"X-RateLimit-Limit": "5", "X-RateLimit-Remaining": "4", "Retry-After": ""})
}

func TestMiddlewareRefusesOverTheLimit(t *testing.T) {
	tests := []struct {
		retryAfter time.Duration
		want       string // Retry-After: whole seconds, rounded up, at least 1
	}{
		{12 * time.Second, "12"},
		{1500 * time.Millisecond, "2"},
		{100 * time.Millisecond, "1"},
		{0, "1"},
	}
	for _, tt := range tests {
		t.Run(tt.retryAfter.String(), func(t *testing.T) {
			l := &fakeLimiter{res: &redis_rate.Result{Allowed: 0, Remaining: 0, RetryAfter: tt.retryAfter}}
			rec, ran := serve(t, limited(l, testLogger))

			if ran || rec.Code != http.StatusTooManyRequests {
				t.Fatalf("handler ran: %v, status %d; want 429 and no handler", ran, rec.Code)
			}
			var body map[string]any
			if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
				t.Fatal(err)
			}
			if body["success"] != false || body["message"] != "Too many requests, try again later" {
				t.Errorf("got body %v, want success false and the 429 message", body)
			}
			wantHeaders(t, rec, map[string]string{"X-RateLimit-Limit": "5", "X-RateLimit-Remaining": "0", "Retry-After": tt.want})
		})
	}
}

// With Redis down the request goes through, and the log says which limit could
// not count it.
func TestMiddlewareFailsOpen(t *testing.T) {
	var logs bytes.Buffer
	l := &fakeLimiter{err: errors.New("dial tcp: connection refused")}
	rec, ran := serve(t, limited(l, slog.New(slog.NewTextHandler(&logs, nil))))

	if !ran || rec.Code != http.StatusNoContent {
		t.Fatalf("handler ran: %v, status %d; want it to run", ran, rec.Code)
	}
	// Without a count there is nothing to report.
	wantHeaders(t, rec, map[string]string{"X-RateLimit-Limit": "", "X-RateLimit-Remaining": ""})
	if log := logs.String(); !strings.Contains(log, "level=WARN") || !strings.Contains(log, "limit=test") {
		t.Errorf("got log %q, want a warning with limit=test", log)
	}
}

// Builder.For is Middleware for the rule, or with Enabled false
// (RATE_LIMIT_ENABLED=false) a middleware that counts nothing and sends no
// headers.
func TestBuilder(t *testing.T) {
	tests := []struct {
		enabled     bool
		wantCounted int
		wantLimit   string // X-RateLimit-Limit; "" means absent
	}{
		{true, 1, "5"},
		{false, 0, ""},
	}
	for _, tt := range tests {
		t.Run(fmt.Sprintf("enabled=%v", tt.enabled), func(t *testing.T) {
			l := &fakeLimiter{res: &redis_rate.Result{Allowed: 1, Remaining: 4, RetryAfter: -1}}
			rec, ran := serve(t, Builder{Limiter: l, Logger: testLogger, Enabled: tt.enabled}.For(testRule))

			if !ran || rec.Code != http.StatusNoContent || len(l.keys) != tt.wantCounted {
				t.Fatalf("handler ran: %v, status %d, counted %q; want it to run, %d counted", ran, rec.Code, l.keys, tt.wantCounted)
			}
			wantHeaders(t, rec, map[string]string{"X-RateLimit-Limit": tt.wantLimit})
		})
	}
}

// notRevoked is a blocklist without a single token on it.
type notRevoked struct{}

func (notRevoked) Revoke(context.Context, string, time.Time) error { return nil }
func (notRevoked) IsRevoked(context.Context, string) (bool, error) { return false, nil }

// Behind RequireAuth, ByUser counts by the user the access token proves.
func TestByUser(t *testing.T) {
	gin.SetMode(gin.TestMode)
	tokens := auth.NewTokenManager(&config.Config{
		JWTAccessSecret:  "test-access-secret-at-least-32-chars",
		JWTRefreshSecret: "test-refresh-secret-at-least-32-chars",
		JWTAccessTTL:     time.Minute,
		JWTRefreshTTL:    time.Hour,
	})
	pair, err := tokens.Issue(42)
	if err != nil {
		t.Fatal(err)
	}
	l := &fakeLimiter{res: &redis_rate.Result{Allowed: 1, Remaining: 299, RetryAfter: -1}}
	r := gin.New()
	r.GET("/me",
		auth.NewAuthenticator(tokens, notRevoked{}, testLogger).RequireAuth(),
		Middleware(l, "user", redis_rate.PerMinute(300), ByUser, testLogger),
		func(c *gin.Context) { c.Status(http.StatusNoContent) },
	)

	req := httptest.NewRequest(http.MethodGet, "/me", nil)
	req.Header.Set("Authorization", "Bearer "+pair.AccessToken)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	if got := strings.Join(l.keys, ","); rec.Code != http.StatusNoContent || got != "rl:user:42" {
		t.Errorf("status %d, counted %q; want 204 and rl:user:42", rec.Code, got)
	}
}
