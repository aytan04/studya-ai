package server

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/gin-gonic/gin"
)

// CORS in the real middleware order. What CORS itself answers (allowed and
// unknown origins, its headers) is in middleware/cors_test.go.

// A preflight gets 204 from CORS, before any rate limit counts it.
func TestPreflightIsNotRateLimited(t *testing.T) {
	l := &fakeLimiter{}
	r, _ := limitedRouter(t, l)
	req := httptest.NewRequest(http.MethodOptions, "/api/v1/auth/login", nil)
	req.Header.Set("Origin", testOrigin)
	req.Header.Set("Access-Control-Request-Method", http.MethodPost)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)

	if rec.Code != http.StatusNoContent || len(l.keys) > 0 {
		t.Errorf("got status %d, counted %q; want 204, nothing counted", rec.Code, l.keys)
	}
	if rec.Header().Get("Access-Control-Allow-Origin") != testOrigin || rec.Header().Get("Access-Control-Allow-Credentials") != "true" {
		t.Errorf("got CORS headers %v, want %s with credentials", rec.Header(), testOrigin)
	}
}

// CORS runs before everything that can fail, so the frontend can read a 401, a
// 500 or the global limit's 429 too (a route limit's 429 is in
// TestRoutesAreRateLimited). Without RequireAuth's user, the user limit counts
// nothing.
func TestErrorsCarryCORSHeaders(t *testing.T) {
	tests := []struct {
		name, path, deny string
		wantStatus       int
	}{
		{"no access token", "/api/v1/auth/me", "", http.StatusUnauthorized},
		{"panic", "/boom", "", http.StatusInternalServerError},
		{"global limit", "/api/v1/auth/me", "rl:global:", http.StatusTooManyRequests},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			l := &fakeLimiter{deny: tt.deny}
			r, _ := limitedRouter(t, l)
			r.GET("/boom", func(*gin.Context) { panic("boom") })
			req := httptest.NewRequest(http.MethodGet, tt.path, nil)
			req.Header.Set("Origin", testOrigin)
			rec := httptest.NewRecorder()
			r.ServeHTTP(rec, req)

			if rec.Code != tt.wantStatus {
				t.Errorf("got status %d, want %d", rec.Code, tt.wantStatus)
			}
			if rec.Header().Get("Access-Control-Allow-Origin") != testOrigin || rec.Header().Get("Access-Control-Allow-Credentials") != "true" {
				t.Errorf("got CORS headers %v, want %s with credentials", rec.Header(), testOrigin)
			}
			if want := []string{"rl:global:192.0.2.1"}; !slices.Equal(l.keys, want) {
				t.Errorf("counted %q, want %q", l.keys, want)
			}
		})
	}
}
