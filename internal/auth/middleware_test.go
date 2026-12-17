package auth

import (
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"

	"github.com/gin-gonic/gin"

	"github.com/aytan04/studya/internal/middleware"
)

func TestRequireAuth(t *testing.T) {
	tokens := newTestTokens()
	pair, err := tokens.Issue(42)
	if err != nil {
		t.Fatal(err)
	}
	access, refresh := pair.AccessToken, pair.RefreshToken

	r := gin.New()
	r.Use(middleware.ErrorHandler())
	r.GET("/private", RequireAuth(tokens), func(c *gin.Context) {
		c.String(http.StatusOK, strconv.FormatInt(UserID(c), 10))
	})

	tests := []struct {
		name       string
		header     string
		wantStatus int
	}{
		{"valid token", "Bearer " + access, http.StatusOK},
		{"scheme in lower case", "bearer " + access, http.StatusOK},
		{"no header", "", http.StatusUnauthorized},
		{"other scheme", "Basic " + access, http.StatusUnauthorized},
		{"scheme only", "Bearer", http.StatusUnauthorized},
		{"refresh token", "Bearer " + refresh, http.StatusUnauthorized},
		{"not a JWT", "Bearer not-a-jwt", http.StatusUnauthorized},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "/private", nil)
			if tt.header != "" {
				req.Header.Set("Authorization", tt.header)
			}
			rec := httptest.NewRecorder()
			r.ServeHTTP(rec, req)

			if rec.Code != tt.wantStatus {
				t.Fatalf("got status %d, want %d: %s", rec.Code, tt.wantStatus, rec.Body)
			}
			if tt.wantStatus == http.StatusOK && rec.Body.String() != "42" {
				t.Errorf("handler saw user %q, want 42", rec.Body)
			}
		})
	}
}
