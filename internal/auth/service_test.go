package auth

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/aytan04/studya/internal/config"
	"github.com/aytan04/studya/internal/db"
	"github.com/aytan04/studya/internal/response"
)

// fakeStore is an in-memory UserStore. Like the SQL queries, it ignores letter
// case when comparing emails and answers pgx.ErrNoRows for a missing row.
type fakeStore struct {
	rows   map[int64]*db.User
	lastID int64
}

var _ UserStore = (*fakeStore)(nil)

func newFakeStore() *fakeStore {
	return &fakeStore{rows: map[int64]*db.User{}}
}

func (f *fakeStore) EmailExists(ctx context.Context, email string) (bool, error) {
	_, err := f.GetUserByEmail(ctx, email)
	return err == nil, nil
}

// CreateUser refuses a taken email the way the users_email_lower_idx index does.
func (f *fakeStore) CreateUser(ctx context.Context, arg db.CreateUserParams) (db.User, error) {
	if _, err := f.GetUserByEmail(ctx, arg.Email); err == nil {
		return db.User{}, &pgconn.PgError{Code: "23505", ConstraintName: "users_email_lower_idx"}
	}
	f.lastID++
	now := time.Now()
	u := &db.User{ID: f.lastID, Email: arg.Email, Name: arg.Name, PasswordHash: arg.PasswordHash, CreatedAt: now, UpdatedAt: now}
	f.rows[u.ID] = u
	return *u, nil
}

// addGoogleUser stores an account without a password, as Google sign-in would.
func (f *fakeStore) addGoogleUser(email string) {
	f.lastID++
	googleID := "google-" + email
	f.rows[f.lastID] = &db.User{ID: f.lastID, Email: email, GoogleID: &googleID}
}

func (f *fakeStore) GetUserByID(_ context.Context, id int64) (db.User, error) {
	if u, ok := f.rows[id]; ok {
		return *u, nil
	}
	return db.User{}, pgx.ErrNoRows
}

func (f *fakeStore) GetUserByEmail(_ context.Context, email string) (db.User, error) {
	for _, u := range f.rows {
		if strings.EqualFold(u.Email, email) {
			return *u, nil
		}
	}
	return db.User{}, pgx.ErrNoRows
}

func (f *fakeStore) SetRefreshTokenHash(_ context.Context, arg db.SetRefreshTokenHashParams) error {
	if u, ok := f.rows[arg.ID]; ok {
		u.RefreshTokenHash = arg.RefreshTokenHash
	}
	return nil
}

func (f *fakeStore) RotateRefreshTokenHash(_ context.Context, arg db.RotateRefreshTokenHashParams) (db.User, error) {
	u, ok := f.rows[arg.ID]
	if !ok || u.RefreshTokenHash == nil || *u.RefreshTokenHash != arg.OldHash {
		return db.User{}, pgx.ErrNoRows
	}
	u.RefreshTokenHash = &arg.NewHash
	return *u, nil
}

var testLogger = slog.New(slog.DiscardHandler)

func newTestTokens() *TokenManager {
	return NewTokenManager(&config.Config{
		JWTAccessSecret:  "test-access-secret-at-least-32-chars",
		JWTRefreshSecret: "test-refresh-secret-at-least-32-chars",
		JWTAccessTTL:     15 * time.Minute,
		JWTRefreshTTL:    time.Hour,
	})
}

func newTestService() (*Service, *fakeStore) {
	users := newFakeStore()
	return NewService(users, newTestTokens(), testLogger), users
}

func mustRegister(t *testing.T, svc *Service, email, password string) AuthResponse {
	t.Helper()
	resp, err := svc.Register(context.Background(), RegisterRequest{Email: email, Password: password, Name: "Test User"})
	if err != nil {
		t.Fatalf("Register(%q): %v", email, err)
	}
	return resp
}

func login(svc *Service, email, password string) (AuthResponse, error) {
	return svc.Login(context.Background(), LoginRequest{Email: email, Password: password})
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

// storedRefreshHash returns the refresh token hash stored for the user.
func storedRefreshHash(t *testing.T, users *fakeStore, userID int64) string {
	t.Helper()
	stored, _ := users.GetUserByID(context.Background(), userID)
	if stored.RefreshTokenHash == nil {
		t.Fatal("no refresh token hash is stored")
	}
	return *stored.RefreshTokenHash
}

// wantStoredRefreshToken fails the test unless the user's stored hash is a hash of token.
func wantStoredRefreshToken(t *testing.T, users *fakeStore, userID int64, token string) {
	t.Helper()
	if ok, err := CheckToken(token, storedRefreshHash(t, users, userID)); !ok || err != nil {
		t.Errorf("the stored hash is not of the session's refresh token (%v)", err)
	}
}

func TestRegister(t *testing.T) {
	svc, users := newTestService()

	resp, err := svc.Register(context.Background(), RegisterRequest{Email: " Ann@Example.COM ", Password: "password123", Name: " Ann "})
	if err != nil {
		t.Fatalf("Register: %v", err)
	}
	if resp.User.Email != "ann@example.com" || resp.User.Name != "Ann" || !resp.User.HasPassword {
		t.Errorf("got %+v; want the email trimmed and in lower case, the name trimmed", resp.User)
	}

	stored, _ := users.GetUserByID(context.Background(), resp.User.ID)
	if stored.Email != "ann@example.com" {
		t.Errorf("stored email %q, want ann@example.com", stored.Email)
	}
	if ok, err := CheckPassword("password123", *stored.PasswordHash); !ok || err != nil {
		t.Errorf("stored password hash does not match the password (%v)", err)
	}
	for typ, token := range map[TokenType]string{TokenAccess: resp.Tokens.AccessToken, TokenRefresh: resp.Tokens.RefreshToken} {
		if id, err := svc.tokens.parseUserID(token, typ); id != resp.User.ID || err != nil {
			t.Errorf("%s token is for user %d (%v), want %d", typ, id, err, resp.User.ID)
		}
	}
	wantStoredRefreshToken(t, users, resp.User.ID, resp.Tokens.RefreshToken)
}

func TestRegisterRejectsTakenEmailInAnyCase(t *testing.T) {
	svc, _ := newTestService()
	mustRegister(t, svc, "ann@example.com", "password123")

	_, err := svc.Register(context.Background(), RegisterRequest{Email: "ANN@example.com", Password: "password456", Name: "Ann"})
	if appErr := wantAppError(t, err, http.StatusConflict); appErr.Message != "Email is already registered" {
		t.Errorf("got message %q", appErr.Message)
	}
}

// emailCheckRace answers EmailExists as if the other registration had not
// created its user yet, as when two requests race.
type emailCheckRace struct{ *fakeStore }

func (emailCheckRace) EmailExists(context.Context, string) (bool, error) { return false, nil }

// Two registrations can both pass EmailExists. The unique index refuses the
// second, and response.FromError still answers 409.
func TestRegisterRaceIsStillAConflict(t *testing.T) {
	svc := NewService(emailCheckRace{newFakeStore()}, newTestTokens(), testLogger)
	mustRegister(t, svc, "ann@example.com", "password123")

	_, err := svc.Register(context.Background(), RegisterRequest{Email: "ann@example.com", Password: "password456", Name: "Ann"})
	if got := response.FromError(err); got.Status != http.StatusConflict {
		t.Errorf("got %d %q, want 409", got.Status, got.Message)
	}
}

func TestLogin(t *testing.T) {
	svc, users := newTestService()
	registered := mustRegister(t, svc, "ann@example.com", "password123")
	registerHash := storedRefreshHash(t, users, registered.User.ID)

	resp, err := login(svc, " ANN@Example.com ", "password123")
	if err != nil {
		t.Fatalf("Login: %v", err)
	}
	if resp.User.ID != registered.User.ID {
		t.Errorf("got user %d, want %d", resp.User.ID, registered.User.ID)
	}
	if storedRefreshHash(t, users, resp.User.ID) == registerHash {
		t.Error("login left the refresh token hash that register stored")
	}
	wantStoredRefreshToken(t, users, resp.User.ID, resp.Tokens.RefreshToken)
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
			_, err := login(svc, tt.email, tt.password)
			if appErr := wantAppError(t, err, http.StatusUnauthorized); appErr.Message != "Invalid email or password" {
				t.Errorf("got message %q", appErr.Message)
			}
		})
	}
}

// Without fakeCheckPassword an unknown email or a Google-only account would
// fail in microseconds while a wrong password takes milliseconds, and the
// response time would tell which emails have an account.
func TestLoginFailuresTakeAsLongAsAWrongPassword(t *testing.T) {
	svc, users := newTestService()
	mustRegister(t, svc, "ann@example.com", "password123")
	users.addGoogleUser("gina@example.com")

	// The fastest of a few tries, so a GC pause or a busy machine cannot decide the result.
	fastestLogin := func(email string) time.Duration {
		fastest := time.Hour
		for range 3 {
			start := time.Now()
			login(svc, email, "password124")
			fastest = min(fastest, time.Since(start))
		}
		return fastest
	}
	wrongPassword := fastestLogin("ann@example.com")
	for _, email := range []string{"bob@example.com", "gina@example.com"} {
		if got := fastestLogin(email); got < wrongPassword/4 {
			t.Errorf("login as %s failed in %v, but a wrong password takes %v", email, got, wrongPassword)
		}
	}
}

func TestLoginRevokesThePreviousSession(t *testing.T) {
	svc, _ := newTestService()
	first := mustRegister(t, svc, "ann@example.com", "password123")

	if _, err := login(svc, "ann@example.com", "password123"); err != nil {
		t.Fatalf("Login: %v", err)
	}
	_, err := svc.Refresh(context.Background(), first.Tokens.RefreshToken)
	wantAppError(t, err, http.StatusUnauthorized)
}

func TestRefreshRotatesTheToken(t *testing.T) {
	svc, users := newTestService()
	ctx := context.Background()
	first := mustRegister(t, svc, "ann@example.com", "password123")

	second, err := svc.Refresh(ctx, first.Tokens.RefreshToken)
	if err != nil {
		t.Fatalf("Refresh: %v", err)
	}
	if second.Tokens.RefreshToken == first.Tokens.RefreshToken {
		t.Fatal("got the same refresh token back")
	}
	wantStoredRefreshToken(t, users, first.User.ID, second.Tokens.RefreshToken)
	if id, err := svc.tokens.parseUserID(second.Tokens.AccessToken, TokenAccess); err != nil || id != first.User.ID {
		t.Errorf("new access token is for user %d (%v), want %d", id, err, first.User.ID)
	}

	// The old token is used up; the new one works.
	_, err = svc.Refresh(ctx, first.Tokens.RefreshToken)
	wantAppError(t, err, http.StatusUnauthorized)
	if _, err := svc.Refresh(ctx, second.Tokens.RefreshToken); err != nil {
		t.Errorf("Refresh with the new token: %v", err)
	}
}

func TestRefreshRejectsInvalidTokens(t *testing.T) {
	svc, _ := newTestService()
	s := mustRegister(t, svc, "ann@example.com", "password123")

	tests := map[string]string{
		"empty":        "",
		"not a JWT":    "not-a-jwt",
		"access token": s.Tokens.AccessToken, // signed with the access secret
	}
	for name, token := range tests {
		t.Run(name, func(t *testing.T) {
			_, err := svc.Refresh(context.Background(), token)
			wantAppError(t, err, http.StatusUnauthorized)
		})
	}
}

// A SHA-256 hash, stored before refresh tokens were hashed with argon2id,
// cannot be checked. The client gets 401, not 500, and signs in again.
func TestRefreshWithAnOldSHA256Hash(t *testing.T) {
	svc, users := newTestService()
	s := mustRegister(t, svc, "ann@example.com", "password123")
	old := "9f86d081884c7d659a2feaa0c55ad015a3bf4f1b2b0b822cd15d6c15b0f00a08"
	users.SetRefreshTokenHash(context.Background(), db.SetRefreshTokenHashParams{ID: s.User.ID, RefreshTokenHash: &old})

	_, err := svc.Refresh(context.Background(), s.Tokens.RefreshToken)
	wantAppError(t, err, http.StatusUnauthorized)
}

// racingUsers lets a test change the stored hash between Refresh checking the
// token and swapping the hash, as another refresh with the same token would.
type racingUsers struct {
	*fakeStore
	beforeRotate func()
}

func (r *racingUsers) RotateRefreshTokenHash(ctx context.Context, arg db.RotateRefreshTokenHashParams) (db.User, error) {
	r.beforeRotate()
	return r.fakeStore.RotateRefreshTokenHash(ctx, arg)
}

func TestRefreshLosesARaceWithAnotherRefresh(t *testing.T) {
	users := &racingUsers{fakeStore: newFakeStore(), beforeRotate: func() {}}
	svc := NewService(users, newTestTokens(), testLogger)
	s := mustRegister(t, svc, "ann@example.com", "password123")

	users.beforeRotate = func() {
		winner := "hash stored by the refresh that got there first"
		users.SetRefreshTokenHash(context.Background(), db.SetRefreshTokenHashParams{ID: s.User.ID, RefreshTokenHash: &winner})
	}
	_, err := svc.Refresh(context.Background(), s.Tokens.RefreshToken)
	wantAppError(t, err, http.StatusUnauthorized)
}

func TestLogout(t *testing.T) {
	svc, users := newTestService()
	ctx := context.Background()
	s := mustRegister(t, svc, "ann@example.com", "password123")

	if err := svc.Logout(ctx, s.Tokens.RefreshToken); err != nil {
		t.Fatalf("Logout: %v", err)
	}
	if stored, _ := users.GetUserByID(ctx, s.User.ID); stored.RefreshTokenHash != nil {
		t.Error("the refresh token's hash is still stored")
	}
	_, err := svc.Refresh(ctx, s.Tokens.RefreshToken)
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
