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

	"github.com/aytan04/studya/internal/auth"
	"github.com/aytan04/studya/internal/config"
	"github.com/aytan04/studya/internal/db"
	"github.com/aytan04/studya/internal/response"
)

func testConfig() *config.Config {
	return &config.Config{
		JWTAccessSecret:  "test-access-secret-at-least-32-chars",
		JWTRefreshSecret: "test-refresh-secret-at-least-32-chars",
		JWTAccessTTL:     time.Minute,
		JWTRefreshTTL:    time.Hour,
	}
}

// newTestRouter builds the real router. The requests below are rejected before
// anything reaches the database, so Queries needs no connection behind it.
func newTestRouter() *gin.Engine {
	gin.SetMode(gin.TestMode)
	cfg := testConfig()
	return NewRouter(Deps{
		Config:  cfg,
		Logger:  slog.New(slog.DiscardHandler),
		Queries: db.New(nil),
		Tokens:  auth.NewTokenManager(cfg),
	})
}

// Without a database the router still builds and serves, minus the auth routes.
func TestRouterWithoutDatabase(t *testing.T) {
	gin.SetMode(gin.TestMode)
	r := NewRouter(Deps{Config: testConfig(), Logger: slog.New(slog.DiscardHandler)})

	tests := []struct {
		method, path string
		wantStatus   int
	}{
		{http.MethodGet, "/health", http.StatusOK},
		{http.MethodPost, "/api/v1/auth/login", http.StatusNotFound},
	}
	for _, tt := range tests {
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, httptest.NewRequest(tt.method, tt.path, strings.NewReader(`{}`)))
		if rec.Code != tt.wantStatus {
			t.Errorf("%s %s: got status %d, want %d: %s", tt.method, tt.path, rec.Code, tt.wantStatus, rec.Body)
		}
	}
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
	if strings.Join(fields, ",") != "email,password,name" {
		t.Errorf("got fields %v, want [email password name]", fields)
	}
}

func TestMeRequiresAccessToken(t *testing.T) {
	rec := httptest.NewRecorder()
	newTestRouter().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/auth/me", nil))

	if rec.Code != http.StatusUnauthorized {
		t.Errorf("got status %d, want 401: %s", rec.Code, rec.Body)
	}
}
