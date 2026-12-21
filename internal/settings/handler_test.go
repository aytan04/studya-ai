package settings

import (
	"context"
	"encoding/json"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/aytan04/studya/internal/auth"
	"github.com/aytan04/studya/internal/config"
	"github.com/aytan04/studya/internal/db"
	"github.com/aytan04/studya/internal/middleware"
	"github.com/aytan04/studya/internal/user"
)

// fakeRepository keeps users in a map. A user who is not in it was deleted.
type fakeRepository struct {
	users map[int64]db.User
}

func (f *fakeRepository) GetByID(_ context.Context, id int64) (db.User, error) {
	u, ok := f.users[id]
	if !ok {
		return db.User{}, user.ErrNotFound
	}
	return u, nil
}

func (f *fakeRepository) UpdateName(_ context.Context, id int64, name string) (db.User, error) {
	u, ok := f.users[id]
	if !ok {
		return db.User{}, user.ErrNotFound
	}
	u.Name = name
	f.users[id] = u
	return u, nil
}

// notRevoked is a blocklist without a single token on it.
type notRevoked struct{}

func (notRevoked) Revoke(context.Context, string, time.Time) error { return nil }
func (notRevoked) IsRevoked(context.Context, string) (bool, error) { return false, nil }

const (
	ali     int64 = 42 // in the fake repository, named "Old name"
	deleted int64 = 7  // not in it: the account was deleted, but its token still works
)

// testAPI is the settings routes behind the real RequireAuth, on a fake
// repository holding Ali, who has a password and a linked Google account.
type testAPI struct {
	r      *gin.Engine
	repo   *fakeRepository
	tokens *auth.TokenManager
}

func newTestAPI(t *testing.T) testAPI {
	t.Helper()
	gin.SetMode(gin.TestMode)
	passwordHash, refreshHash, googleID := "$argon2id$v=19$m=19456,t=2,p=1$c2FsdA$a2V5", "refresh-token-hash", "google-1"
	repo := &fakeRepository{users: map[int64]db.User{ali: {
		ID: ali, Email: "ali@example.com", Name: "Old name",
		PasswordHash: &passwordHash, GoogleID: &googleID, RefreshTokenHash: &refreshHash,
		CreatedAt: time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC), UpdatedAt: time.Date(2026, 12, 2, 9, 0, 0, 0, time.UTC),
	}}}
	tokens := auth.NewTokenManager(&config.Config{
		JWTAccessSecret:  "test-access-secret-at-least-32-chars",
		JWTRefreshSecret: "test-refresh-secret-at-least-32-chars",
		JWTAccessTTL:     time.Minute,
		JWTRefreshTTL:    time.Hour,
	})
	r := gin.New()
	r.Use(middleware.ErrorHandler())
	authn := auth.NewAuthenticator(tokens, notRevoked{}, slog.New(slog.DiscardHandler))
	RegisterRoutes(r, NewHandler(NewService(repo)), gin.HandlersChain{authn.RequireAuth()})
	return testAPI{r: r, repo: repo, tokens: tokens}
}

// call sends method /settings/profile with body, signed in as userID (0 sends
// no token), and returns the status and the decoded body.
func (a testAPI) call(t *testing.T, method, body string, userID int64) (int, map[string]any) {
	t.Helper()
	req := httptest.NewRequest(method, "/settings/profile", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	if userID != 0 {
		pair, err := a.tokens.Issue(userID)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+pair.AccessToken)
	}
	rec := httptest.NewRecorder()
	a.r.ServeHTTP(rec, req)
	var decoded map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &decoded); err != nil {
		t.Fatalf("%s: the body is not JSON: %s", method, rec.Body)
	}
	return rec.Code, decoded
}

// The profile holds the user.Response fields and nothing else: no hash, no
// Google ID.
func TestGetProfile(t *testing.T) {
	status, body := newTestAPI(t).call(t, http.MethodGet, "", ali)
	if status != http.StatusOK {
		t.Fatalf("got status %d, want 200: %v", status, body)
	}
	data, _ := body["data"].(map[string]any)
	want := []string{"createdAt", "email", "googleLinked", "hasPassword", "id", "name"}
	if got := slices.Sorted(maps.Keys(data)); !slices.Equal(got, want) {
		t.Errorf("got fields %v, want %v", got, want)
	}
	if data["id"] != float64(ali) || data["name"] != "Old name" || data["hasPassword"] != true || data["googleLinked"] != true {
		t.Errorf("got %v", data)
	}
}

func TestUpdateProfile(t *testing.T) {
	tests := []struct {
		name, body  string
		wantStatus  int
		wantMessage string // of an error; "" for 200
		wantStored  string // Ali's name afterwards
	}{
		{"name with spaces around it", `{"name":"  Ali  "}`, http.StatusOK, "", "Ali"},
		{"no field", `{}`, http.StatusBadRequest, "Nothing to update", "Old name"},
		{"null name", `{"name":null}`, http.StatusBadRequest, "Nothing to update", "Old name"},
		{"only spaces", `{"name":"   "}`, http.StatusBadRequest, "Name cannot be empty", "Old name"},
		{"over 100 characters", `{"name":"` + strings.Repeat("a", 101) + `"}`, http.StatusBadRequest, "Validation failed", "Old name"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			api := newTestAPI(t)
			status, body := api.call(t, http.MethodPatch, tt.body, ali)

			if status != tt.wantStatus {
				t.Fatalf("got status %d, want %d: %v", status, tt.wantStatus, body)
			}
			if tt.wantMessage != "" && body["message"] != tt.wantMessage {
				t.Errorf("got message %q, want %q", body["message"], tt.wantMessage)
			}
			if data, ok := body["data"].(map[string]any); ok && data["name"] != tt.wantStored {
				t.Errorf("got name %q in the answer, want %q", data["name"], tt.wantStored)
			}
			if got := api.repo.users[ali].Name; got != tt.wantStored {
				t.Errorf("stored name %q, want %q", got, tt.wantStored)
			}
		})
	}
}

func TestProfileNeedsAToken(t *testing.T) {
	api := newTestAPI(t)
	for _, method := range []string{http.MethodGet, http.MethodPatch} {
		if status, body := api.call(t, method, `{"name":"Ali"}`, 0); status != http.StatusUnauthorized {
			t.Errorf("%s: got status %d, want 401: %v", method, status, body)
		}
	}
}

// The account was deleted, but its access token is still valid.
func TestProfileOfDeletedUser(t *testing.T) {
	api := newTestAPI(t)
	for _, method := range []string{http.MethodGet, http.MethodPatch} {
		status, body := api.call(t, method, `{"name":"Ali"}`, deleted)
		if status != http.StatusNotFound || body["message"] != "User not found" {
			t.Errorf("%s: got status %d, %v; want 404 User not found", method, status, body)
		}
	}
}
