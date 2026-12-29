package health

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"

	"github.com/aytan04/studya/internal/middleware"
)

// get sends GET /health to Handler(checks, …) behind ErrorHandler, which
// writes its 503s, as in the router.
func get(t *testing.T, checks map[string]Checker) *httptest.ResponseRecorder {
	t.Helper()
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.Use(middleware.ErrorHandler())
	r.GET("/health", Handler(checks, "v1.2.0", "production"))
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/health", nil))
	return rec
}

func ok(context.Context) error { return nil }

// When every check passes: 200, with "ok", the version and APP_ENV, and
// nothing more.
func TestHandler(t *testing.T) {
	rec := get(t, map[string]Checker{"database": ok, "redis": ok})

	if want := `{"success":true,"data":{"status":"ok","version":"v1.2.0","env":"production"}}`; rec.Code != http.StatusOK || rec.Body.String() != want {
		t.Errorf("answer %d %s, want 200 %s", rec.Code, rec.Body, want)
	}
}

// A check that fails gives a 503 that says only "Service unavailable": not
// which check failed, nor its error, which may name a host.
func TestHandlerWhenACheckFails(t *testing.T) {
	down := func(context.Context) error {
		return errors.New("dial tcp 10.0.0.5:5432: connection refused")
	}
	rec := get(t, map[string]Checker{"database": down, "redis": ok})

	var body struct {
		Success    bool   `json:"success"`
		StatusCode int    `json:"statusCode"`
		Message    string `json:"message"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil || rec.Code != http.StatusServiceUnavailable ||
		body.Success || body.StatusCode != http.StatusServiceUnavailable || body.Message != "Service unavailable" {
		t.Errorf("answer %d %s, want the 503 Service unavailable", rec.Code, rec.Body)
	}
	for _, secret := range []string{"database", "10.0.0.5", "connection refused", "v1.2.0"} {
		if strings.Contains(rec.Body.String(), secret) {
			t.Errorf("the 503 tells %q: %s", secret, rec.Body)
		}
	}
}
