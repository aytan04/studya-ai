package middleware

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
)

func TestCORS(t *testing.T) {
	const frontend = "http://localhost:5173"
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.Use(CORS([]string{frontend}))
	r.GET("/thing", func(c *gin.Context) { c.Status(http.StatusOK) })

	tests := []struct {
		name, method, origin string
		wantStatus           int
		wantHeaders          map[string]string // "" means the header must be absent
	}{
		{"preflight", http.MethodOptions, frontend, http.StatusNoContent, map[string]string{
			"Access-Control-Allow-Origin":      frontend,
			"Access-Control-Allow-Credentials": "true",
			"Access-Control-Allow-Methods":     "GET,POST,PUT,PATCH,DELETE,OPTIONS",
			"Access-Control-Allow-Headers":     "Authorization,Content-Type,X-Request-Id",
			"Access-Control-Max-Age":           "43200",
		}},
		{"request", http.MethodGet, frontend, http.StatusOK, map[string]string{
			"Access-Control-Allow-Origin":      frontend,
			"Access-Control-Allow-Credentials": "true",
			"Access-Control-Expose-Headers":    "X-Request-Id,X-Ratelimit-Limit,X-Ratelimit-Remaining,Retry-After,Content-Disposition",
			"Vary":                             "Origin",
		}},
		{"another origin's preflight", http.MethodOptions, "https://evil.example", http.StatusForbidden, map[string]string{
			"Access-Control-Allow-Origin": "",
		}},
		{"another origin's request", http.MethodGet, "https://evil.example", http.StatusForbidden, map[string]string{
			"Access-Control-Allow-Origin": "",
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req := httptest.NewRequest(tt.method, "/thing", nil)
			req.Header.Set("Origin", tt.origin)
			if tt.method == http.MethodOptions {
				req.Header.Set("Access-Control-Request-Method", http.MethodGet)
			}
			rec := httptest.NewRecorder()
			r.ServeHTTP(rec, req)

			if rec.Code != tt.wantStatus {
				t.Errorf("status %d, want %d", rec.Code, tt.wantStatus)
			}
			for header, want := range tt.wantHeaders {
				if got := rec.Header().Get(header); got != want {
					t.Errorf("%s: %q, want %q", header, got, want)
				}
			}
		})
	}
}
