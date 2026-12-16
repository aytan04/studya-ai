package auth

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/bcrypt"

	"github.com/aytan04/studya/internal/db"
	"github.com/aytan04/studya/internal/response"
	"github.com/aytan04/studya/internal/user"
)

// fakeUsers is an in-memory UserRepository. Like the users_email_lower_idx
// index, it ignores letter case when comparing emails.
type fakeUsers struct {
	rows   map[int64]*db.User
	lastID int64
}

func newFakeUsers() *fakeUsers {
	return &fakeUsers{rows: map[int64]*db.User{}}
}

func (f *fakeUsers) Create(ctx context.Context, p db.CreateUserParams) (db.User, error) {
	if _, err := f.GetByEmail(ctx, p.Email); err == nil {
		return db.User{}, user.ErrEmailTaken
	}
	f.lastID++
	now := time.Now()
	u := &db.User{ID: f.lastID, Email: p.Email, Name: p.Name, PasswordHash: p.PasswordHash, CreatedAt: now, UpdatedAt: now}
	f.rows[u.ID] = u
	return *u, nil
}

// addGoogleUser stores an account without a password, as Google sign-in would.
func (f *fakeUsers) addGoogleUser(email string) {
	f.lastID++
	googleID := "google-" + email
	f.rows[f.lastID] = &db.User{ID: f.lastID, Email: email, GoogleID: &googleID}
}

func (f *fakeUsers) GetByID(_ context.Context, id int64) (db.User, error) {
	if u, ok := f.rows[id]; ok {
		return *u, nil
	}
	return db.User{}, user.ErrNotFound
}

func (f *fakeUsers) GetByEmail(_ context.Context, email string) (db.User, error) {
	for _, u := range f.rows {
		if strings.EqualFold(u.Email, email) {
			return *u, nil
		}
	}
	return db.User{}, user.ErrNotFound
}

func (f *fakeUsers) SetRefreshTokenHash(_ context.Context, id int64, hash *string) error {
	if u, ok := f.rows[id]; ok {
		u.RefreshTokenHash = hash
	}
	return nil
}

func (f *fakeUsers) RotateRefreshTokenHash(_ context.Context, id int64, oldHash, newHash string) (db.User, error) {
	u, ok := f.rows[id]
	if !ok || u.RefreshTokenHash == nil || *u.RefreshTokenHash != oldHash {
		return db.User{}, user.ErrNotFound
	}
	u.RefreshTokenHash = &newHash
	return *u, nil
}

func newTestTokens() *TokenManager {
	return NewTokenManager(TokenConfig{
		AccessSecret:  "test-access-secret-at-least-32-chars",
		RefreshSecret: "test-refresh-secret-at-least-32-chars",
		AccessTTL:     15 * time.Minute,
		RefreshTTL:    time.Hour,
	})
}

func newTestService() (*Service, *fakeUsers) {
	users := newFakeUsers()
	return NewService(users, NewBcryptHasher(bcrypt.MinCost), newTestTokens()), users
}

func mustRegister(t *testing.T, svc *Service, email, password string) Session {
	t.Helper()
	s, err := svc.Register(context.Background(), email, password, "")
	if err != nil {
		t.Fatalf("Register(%q): %v", email, err)
	}
	return s
}

// wantAppError fails the test unless err is an *response.AppError with this status.
func wantAppError(t *testing.T, err error, status int) *response.AppError {
	t.Helper()
	var appErr *response.AppError
	if !errors.As(err, &appErr) {
		t.Fatalf("got error %v, want an AppError with status %d", err, status)
	}
	if appErr.Status != status {
		t.Fatalf("got status %d (%q), want %d", appErr.Status, appErr.Message, status)
	}
	return appErr
}

func TestRegister(t *testing.T) {
	svc, users := newTestService()

	s, err := svc.Register(context.Background(), " Ann@Example.com ", "password123", " Ann ")
	if err != nil {
		t.Fatalf("Register: %v", err)
	}
	if s.User.Email != "Ann@Example.com" || s.User.Name != "Ann" {
		t.Errorf("got email %q, name %q; want them trimmed, case kept", s.User.Email, s.User.Name)
	}

	stored, _ := users.GetByID(context.Background(), s.User.ID)
	if err := bcrypt.CompareHashAndPassword([]byte(*stored.PasswordHash), []byte("password123")); err != nil {
		t.Errorf("stored password hash does not match the password: %v", err)
	}
	if stored.RefreshTokenHash == nil || *stored.RefreshTokenHash != hashToken(s.RefreshToken) {
		t.Error("the refresh token's hash was not stored")
	}
	if id, err := svc.tokens.ParseAccessToken(s.AccessToken); err != nil || id != s.User.ID {
		t.Errorf("access token is for user %d (%v), want %d", id, err, s.User.ID)
	}
}

func TestRegisterRejectsTakenEmailInAnyCase(t *testing.T) {
	svc, _ := newTestService()
	mustRegister(t, svc, "ann@example.com", "password123")

	_, err := svc.Register(context.Background(), "ANN@example.com", "password456", "")
	wantAppError(t, err, http.StatusConflict)
}

func TestRegisterRejectsPasswordOver72Bytes(t *testing.T) {
	svc, _ := newTestService()
	// 40 characters pass the handler's max=72, but they are 80 bytes.
	_, err := svc.Register(context.Background(), "ann@example.com", strings.Repeat("é", 40), "")
	wantAppError(t, err, http.StatusBadRequest)
}

func TestLogin(t *testing.T) {
	svc, users := newTestService()
	registered := mustRegister(t, svc, "ann@example.com", "password123")

	s, err := svc.Login(context.Background(), "ANN@Example.com", "password123")
	if err != nil {
		t.Fatalf("Login: %v", err)
	}
	if s.User.ID != registered.User.ID {
		t.Errorf("got user %d, want %d", s.User.ID, registered.User.ID)
	}
	if stored, _ := users.GetByID(context.Background(), s.User.ID); *stored.RefreshTokenHash != hashToken(s.RefreshToken) {
		t.Error("the new refresh token's hash was not stored")
	}
}

func TestLoginFailuresAllGetTheSameAnswer(t *testing.T) {
	svc, users := newTestService()
	mustRegister(t, svc, "ann@example.com", "password123")
	users.addGoogleUser("gina@example.com")

	tests := []struct{ name, email, password string }{
		{"wrong password", "ann@example.com", "password124"},
		{"unknown email", "bob@example.com", "password123"},
		{"Google-only account", "gina@example.com", "password123"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := svc.Login(context.Background(), tt.email, tt.password)
			if appErr := wantAppError(t, err, http.StatusUnauthorized); appErr.Message != "Invalid email or password" {
				t.Errorf("got message %q", appErr.Message)
			}
		})
	}
}

func TestLoginRevokesThePreviousSession(t *testing.T) {
	svc, _ := newTestService()
	first := mustRegister(t, svc, "ann@example.com", "password123")

	if _, err := svc.Login(context.Background(), "ann@example.com", "password123"); err != nil {
		t.Fatalf("Login: %v", err)
	}
	_, err := svc.Refresh(context.Background(), first.RefreshToken)
	wantAppError(t, err, http.StatusUnauthorized)
}

func TestRefreshRotatesTheToken(t *testing.T) {
	svc, _ := newTestService()
	ctx := context.Background()
	first := mustRegister(t, svc, "ann@example.com", "password123")

	second, err := svc.Refresh(ctx, first.RefreshToken)
	if err != nil {
		t.Fatalf("Refresh: %v", err)
	}
	if second.RefreshToken == first.RefreshToken {
		t.Fatal("got the same refresh token back")
	}
	if id, err := svc.tokens.ParseAccessToken(second.AccessToken); err != nil || id != first.User.ID {
		t.Errorf("new access token is for user %d (%v), want %d", id, err, first.User.ID)
	}

	// The old token is used up; the new one works.
	_, err = svc.Refresh(ctx, first.RefreshToken)
	wantAppError(t, err, http.StatusUnauthorized)
	if _, err := svc.Refresh(ctx, second.RefreshToken); err != nil {
		t.Errorf("Refresh with the new token: %v", err)
	}
}

func TestRefreshRejectsInvalidTokens(t *testing.T) {
	svc, _ := newTestService()
	s := mustRegister(t, svc, "ann@example.com", "password123")

	tests := map[string]string{
		"empty":        "",
		"not a JWT":    "not-a-jwt",
		"access token": s.AccessToken, // signed with the access secret
	}
	for name, token := range tests {
		t.Run(name, func(t *testing.T) {
			_, err := svc.Refresh(context.Background(), token)
			wantAppError(t, err, http.StatusUnauthorized)
		})
	}
}

func TestLogout(t *testing.T) {
	svc, users := newTestService()
	ctx := context.Background()
	s := mustRegister(t, svc, "ann@example.com", "password123")

	if err := svc.Logout(ctx, s.RefreshToken); err != nil {
		t.Fatalf("Logout: %v", err)
	}
	if stored, _ := users.GetByID(ctx, s.User.ID); stored.RefreshTokenHash != nil {
		t.Error("the refresh token's hash is still stored")
	}
	_, err := svc.Refresh(ctx, s.RefreshToken)
	wantAppError(t, err, http.StatusUnauthorized)

	// No session to end is not an error.
	if err := svc.Logout(ctx, "not-a-jwt"); err != nil {
		t.Errorf("Logout with an invalid token: %v", err)
	}
}

func TestCurrentUser(t *testing.T) {
	svc, _ := newTestService()
	s := mustRegister(t, svc, "ann@example.com", "password123")

	u, err := svc.CurrentUser(context.Background(), s.User.ID)
	if err != nil || u.Email != "ann@example.com" {
		t.Errorf("got %q (%v), want ann@example.com", u.Email, err)
	}
	_, err = svc.CurrentUser(context.Background(), s.User.ID+1)
	wantAppError(t, err, http.StatusUnauthorized)
}
