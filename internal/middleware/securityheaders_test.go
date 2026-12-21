package middleware

import (
	"maps"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
)

func TestSecurityHeaders(t *testing.T) {
	const (
		csp  = "default-src 'none'; frame-ancestors 'none'"
		hsts = "max-age=31536000; includeSubDomains"
	)
	always := map[string]string{
		"X-Content-Type-Options":            "nosniff",
		"X-Frame-Options":                   "DENY",
		"Referrer-Policy":                   "no-referrer",
		"Cross-Origin-Opener-Policy":        "same-origin",
		"Cross-Origin-Resource-Policy":      "same-site",
		"X-Permitted-Cross-Domain-Policies": "none",
	}

	tests := []struct {
		name          string
		production    bool
		path          string
		wantCSP, HSTS string // "" means the header must be absent
	}{
		{"development", false, "/api/v1/auth/me", csp, ""},
		{"production", true, "/api/v1/auth/me", csp, hsts},
		{"Swagger UI", false, "/swagger/index.html", "", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			gin.SetMode(gin.TestMode)
			r := gin.New()
			r.Use(SecurityHeaders(tt.production))
			// No route matches: a 404 gets the headers too.
			rec := httptest.NewRecorder()
			r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, tt.path, nil))

			want := maps.Clone(always)
			want["Content-Security-Policy"] = tt.wantCSP
			want["Strict-Transport-Security"] = tt.HSTS
			for header, value := range want {
				if got := rec.Header().Get(header); got != value {
					t.Errorf("%s: %q, want %q", header, got, value)
				}
			}
		})
	}
}
