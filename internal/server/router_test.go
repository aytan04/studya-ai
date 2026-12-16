package server

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/aytan04/studya/internal/config"
	"github.com/aytan04/studya/internal/response"
)

// newTestRouter builds the real router. The requests below are rejected before
// anything reaches the database, so Deps.DB can stay nil.
func newTestRouter() *gin.Engine {
	gin.SetMode(gin.TestMode)
	return NewRouter(Deps{
		Config: &config.Config{
			JWTAccessSecret:  "test-access-secret-at-least-32-chars",
			JWTRefreshSecret: "test-refresh-secret-at-least-32-chars",
			JWTAccessTTL:     time.Minute,
			JWTRefreshTTL:    time.Hour,
		},
		Logger: slog.New(slog.DiscardHandler),
	})
}

func TestValidationErrorsUseJSONFieldNames(t *testing.T) {
	rec := httptest.NewRecorder()
	body := strings.NewReader(`{"email":"ann","password":"short"}`)
	newTestRouter().ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/auth/register", body))

	if rec.Code != http.StatusBadRequest {
		t.Fatalf("got status %d, want 400: %s", rec.Code, rec.Body)
	}
	var failure response.Failure
	if err := json.Unmarshal(rec.Body.Bytes(), &failure); err != nil {
		t.Fatal(err)
	}
	var fields []string
	for _, f := range failure.Errors {
		fields = append(fields, f.Field)
	}
	if strings.Join(fields, ",") != "email,password" {
		t.Errorf("got fields %v, want [email password]", fields)
	}
}

func TestMeRequiresAccessToken(t *testing.T) {
	rec := httptest.NewRecorder()
	newTestRouter().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/auth/me", nil))

	if rec.Code != http.StatusUnauthorized {
		t.Errorf("got status %d, want 401: %s", rec.Code, rec.Body)
	}
}
