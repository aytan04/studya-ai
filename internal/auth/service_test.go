package auth

import (
	"bytes"
	"context"
	"errors"
	"fmt"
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

// RotateRefreshTokenHash is a compare-and-swap like the SQL: unless old_hash is
// the stored one, it changes 0 rows.
func (f *fakeStore) RotateRefreshTokenHash(_ context.Context, arg db.RotateRefreshTokenHashParams) (int64, error) {
	u, ok := f.rows[arg.ID]
	if !ok || u.RefreshTokenHash == nil || *u.RefreshTokenHash != arg.OldHash {
		return 0, nil
	}
	u.RefreshTokenHash = &arg.NewHash
	return 1, nil
}

// UpdatePassword clears the refresh token hash too, like the SQL, and answers
// pgx.ErrNoRows for a missing user.
func (f *fakeStore) UpdatePassword(_ context.Context, arg db.UpdatePasswordParams) (db.User, error) {
	u, ok := f.rows[arg.ID]
	if !ok {
		return db.User{}, pgx.ErrNoRows
	}
	u.PasswordHash = &arg.PasswordHash
	u.RefreshTokenHash = nil
	return *u, nil
}

func (f *fakeStore) GetUserByGoogleID(_ context.Context, googleID string) (db.User, error) {
	for _, u := range f.rows {
		if u.GoogleID != nil && *u.GoogleID == googleID {
			return *u, nil
		}
	}
	return db.User{}, pgx.ErrNoRows
}

// CreateGoogleUser refuses a taken email or Google id, as the unique indexes
// users_email_lower_idx and users_google_id_key do.
func (f *fakeStore) CreateGoogleUser(ctx context.Context, arg db.CreateGoogleUserParams) (db.User, error) {
	if _, err := f.GetUserByEmail(ctx, arg.Email); err == nil {
		return db.User{}, &pgconn.PgError{Code: "23505", ConstraintName: "users_email_lower_idx"}
	}
	if _, err := f.GetUserByGoogleID(ctx, arg.GoogleID); err == nil {
		return db.User{}, &pgconn.PgError{Code: "23505", ConstraintName: "users_google_id_key"}
	}
	f.lastID++
	now := time.Now()
	googleID := arg.GoogleID
	u := &db.User{ID: f.lastID, Email: arg.Email, Name: arg.Name, GoogleID: &googleID, CreatedAt: now, UpdatedAt: now}
	f.rows[u.ID] = u
	return *u, nil
}

// LinkGoogleAccount refuses a Google id another account has, as
// users_google_id_key does, and answers pgx.ErrNoRows for a missing user.
func (f *fakeStore) LinkGoogleAccount(ctx context.Context, arg db.LinkGoogleAccountParams) (db.User, error) {
	if other, err := f.GetUserByGoogleID(ctx, arg.GoogleID); err == nil && other.ID != arg.ID {
		return db.User{}, &pgconn.PgError{Code: "23505", ConstraintName: "users_google_id_key"}
	}
	u, ok := f.rows[arg.ID]
	if !ok {
		return db.User{}, pgx.ErrNoRows
	}
	googleID := arg.GoogleID
	u.GoogleID = &googleID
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

// newTestService runs on a fakeStore and a blocklist on miniredis.
func newTestService(t *testing.T) (*Service, *fakeStore) {
	t.Helper()
	users := newFakeStore()
	blocklist, _ := newTestBlocklist(t)
	return NewService(users, newTestTokens(), blocklist, PasswordReset{}, nil, testLogger), users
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

// wantRefreshRefused fails the test unless err is the 401 every refused refresh
// token gets: one message for every reason, so the client cannot learn which.
func wantRefreshRefused(t *testing.T, err error) {
	t.Helper()
	if got := wantAppError(t, err, http.StatusUnauthorized).Message; got != "Invalid or expired refresh token" {
		t.Errorf("got message %q, want the one every refused refresh token gets", got)
	}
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

// wantNoSession fails the test unless the user's refresh token hash is cleared.
func wantNoSession(t *testing.T, users *fakeStore, userID int64) {
	t.Helper()
	if stored, _ := users.GetUserByID(context.Background(), userID); stored.RefreshTokenHash != nil {
		t.Error("the session did not end: a refresh token hash is still stored")
	}
}

// mustPrincipal returns the caller s's access token proves, as RequireAuth would.
func mustPrincipal(t *testing.T, svc *Service, s AuthResponse) Principal {
	t.Helper()
	p, err := NewAuthenticator(svc.tokens, svc.blocklist, testLogger).Authenticate(context.Background(), s.Tokens.AccessToken)
	if err != nil {
		t.Fatalf("Authenticate: %v", err)
	}
	return p
}

// refreshJTI returns the jti of a refresh token.
func refreshJTI(t *testing.T, svc *Service, token string) string {
	t.Helper()
	claims, err := svc.tokens.Parse(token, TokenRefresh)
	if err != nil {
		t.Fatal(err)
	}
	return claims.ID
}

// isRevoked reports whether the token with this jti is on svc's blocklist.
func isRevoked(t *testing.T, svc *Service, jti string) bool {
	t.Helper()
	revoked, err := svc.blocklist.IsRevoked(context.Background(), jti)
	if err != nil {
		t.Fatal(err)
	}
	return revoked
}

func TestRegister(t *testing.T) {
	svc, users := newTestService(t)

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
	svc, _ := newTestService(t)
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
	blocklist, _ := newTestBlocklist(t)
	svc := NewService(emailCheckRace{newFakeStore()}, newTestTokens(), blocklist, PasswordReset{}, nil, testLogger)
	mustRegister(t, svc, "ann@example.com", "password123")

	_, err := svc.Register(context.Background(), RegisterRequest{Email: "ann@example.com", Password: "password456", Name: "Ann"})
	if got := response.FromError(err); got.Status != http.StatusConflict {
		t.Errorf("got %d %q, want 409", got.Status, got.Message)
	}
}

func TestLogin(t *testing.T) {
	svc, users := newTestService(t)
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
	svc, users := newTestService(t)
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
	svc, users := newTestService(t)
	mustRegister(t, svc, "ann@example.com", "password123")
	users.addGoogleUser("gina@example.com")

	// The fastest of a few tries, so a GC pause or a busy machine cannot decide the result.
	fastestLogin := func(email string) time.Duration {
		fastest := time.Hour
		for range 3 {
			start := time.Now()
			_, err := login(svc, email, "password124")
			fastest = min(fastest, time.Since(start))
			if err == nil {
				t.Fatalf("login as %s with a wrong password worked", email)
			}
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
	svc, _ := newTestService(t)
	first := mustRegister(t, svc, "ann@example.com", "password123")

	if _, err := login(svc, "ann@example.com", "password123"); err != nil {
		t.Fatalf("Login: %v", err)
	}
	_, err := svc.Refresh(context.Background(), first.Tokens.RefreshToken)
	wantRefreshRefused(t, err)
}

func TestRefreshRotatesTheToken(t *testing.T) {
	svc, users := newTestService(t)
	ctx := context.Background()
	first := mustRegister(t, svc, "ann@example.com", "password123")
	firstHash := storedRefreshHash(t, users, first.User.ID)

	second, err := svc.Refresh(ctx, first.Tokens.RefreshToken)
	if err != nil {
		t.Fatalf("Refresh: %v", err)
	}
	if second.Tokens.AccessToken == first.Tokens.AccessToken || second.Tokens.RefreshToken == first.Tokens.RefreshToken {
		t.Fatal("got a token of the old pair back")
	}
	if storedRefreshHash(t, users, first.User.ID) == firstHash {
		t.Error("the stored hash did not change")
	}
	wantStoredRefreshToken(t, users, first.User.ID, second.Tokens.RefreshToken)
	if id, err := svc.tokens.parseUserID(second.Tokens.AccessToken, TokenAccess); err != nil || id != first.User.ID {
		t.Errorf("new access token is for user %d (%v), want %d", id, err, first.User.ID)
	}
	if !isRevoked(t, svc, refreshJTI(t, svc, first.Tokens.RefreshToken)) {
		t.Error("the old refresh token is not on the blocklist")
	}

	// The old token again is reuse: 401, and the session ends for everyone, the
	// holder of the new token included.
	_, err = svc.Refresh(ctx, first.Tokens.RefreshToken)
	wantRefreshRefused(t, err)
	wantNoSession(t, users, first.User.ID)
	_, err = svc.Refresh(ctx, second.Tokens.RefreshToken)
	wantRefreshRefused(t, err)
}

func TestRefreshRejectsInvalidTokens(t *testing.T) {
	svc, _ := newTestService(t)
	s := mustRegister(t, svc, "ann@example.com", "password123")

	tests := []struct{ name, token, wantMessage string }{
		{"empty", "", "Refresh token missing"},
		{"not a JWT", "not-a-jwt", "Invalid or expired refresh token"},
		{"access token", s.Tokens.AccessToken, "Invalid or expired refresh token"}, // signed with the access secret
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := svc.Refresh(context.Background(), tt.token)
			if got := wantAppError(t, err, http.StatusUnauthorized).Message; got != tt.wantMessage {
				t.Errorf("got message %q, want %q", got, tt.wantMessage)
			}
		})
	}
}

// While Redis is down no token can be checked, so none gets a new pair: 503,
// and the session lives on.
func TestRefreshWhileRedisIsDown(t *testing.T) {
	users := newFakeStore()
	blocklist, mr := newTestBlocklist(t)
	svc := NewService(users, newTestTokens(), blocklist, PasswordReset{}, nil, testLogger)
	s := mustRegister(t, svc, "ann@example.com", "password123")

	mr.Close()
	_, err := svc.Refresh(context.Background(), s.Tokens.RefreshToken)
	wantAppError(t, err, http.StatusServiceUnavailable)
	wantStoredRefreshToken(t, users, s.User.ID, s.Tokens.RefreshToken)
}

// A refresh token that is valid but no longer the current one counts as
// stolen. Here a newer login replaced it, which looks the same. Refresh ends
// the session for everyone, logs a warning that names the user and the request
// but not the token, and answers the usual 401.
func TestRefreshDetectsReuse(t *testing.T) {
	var logs bytes.Buffer
	users := newFakeStore()
	blocklist, _ := newTestBlocklist(t)
	svc := NewService(users, newTestTokens(), blocklist, PasswordReset{}, nil, slog.New(slog.NewTextHandler(&logs, nil)))
	ctx := response.WithRequestID(context.Background(), "req-42")
	stale := mustRegister(t, svc, "ann@example.com", "password123")
	current, err := login(svc, "ann@example.com", "password123")
	if err != nil {
		t.Fatalf("Login: %v", err)
	}
	logs.Reset()

	_, err = svc.Refresh(ctx, stale.Tokens.RefreshToken)
	wantRefreshRefused(t, err)
	wantNoSession(t, users, stale.User.ID)
	_, err = svc.Refresh(ctx, current.Tokens.RefreshToken)
	wantRefreshRefused(t, err)

	logged := logs.String()
	for _, want := range []string{"level=WARN", fmt.Sprintf("user_id=%d", stale.User.ID), "request_id=req-42"} {
		if !strings.Contains(logged, want) {
			t.Errorf("the log does not hold %s: %s", want, logged)
		}
	}
	if strings.Contains(logged, stale.Tokens.RefreshToken) {
		t.Errorf("the log holds the token: %s", logged)
	}
}

// revokeFails answers IsRevoked but cannot Revoke, as if Redis went down
// between the two.
type revokeFails struct{ Blocklist }

func (revokeFails) Revoke(context.Context, string, time.Time) error {
	return errors.New("redis is down")
}

// Once the new hash is stored, failing to blocklist the old token must not cost
// the client its new pair: the old token cannot refresh anyway.
func TestRefreshKeepsTheNewPairWhenRevokeFails(t *testing.T) {
	users := newFakeStore()
	blocklist, _ := newTestBlocklist(t)
	svc := NewService(users, newTestTokens(), revokeFails{blocklist}, PasswordReset{}, nil, testLogger)
	s := mustRegister(t, svc, "ann@example.com", "password123")

	resp, err := svc.Refresh(context.Background(), s.Tokens.RefreshToken)
	if err != nil {
		t.Fatalf("Refresh: %v", err)
	}
	wantStoredRefreshToken(t, users, s.User.ID, resp.Tokens.RefreshToken)
}

// A SHA-256 hash, stored before refresh tokens were hashed with argon2id,
// cannot be checked. The client gets 401, not 500, and signs in again.
func TestRefreshWithAnOldSHA256Hash(t *testing.T) {
	svc, users := newTestService(t)
	s := mustRegister(t, svc, "ann@example.com", "password123")
	old := "9f86d081884c7d659a2feaa0c55ad015a3bf4f1b2b0b822cd15d6c15b0f00a08"
	if err := users.SetRefreshTokenHash(context.Background(), db.SetRefreshTokenHashParams{ID: s.User.ID, RefreshTokenHash: &old}); err != nil {
		t.Fatal(err)
	}

	_, err := svc.Refresh(context.Background(), s.Tokens.RefreshToken)
	wantRefreshRefused(t, err)
}

func TestRefreshForADeletedUser(t *testing.T) {
	svc, users := newTestService(t)
	s := mustRegister(t, svc, "ann@example.com", "password123")
	delete(users.rows, s.User.ID)

	_, err := svc.Refresh(context.Background(), s.Tokens.RefreshToken)
	wantRefreshRefused(t, err)
}

// racingUsers lets a test change the stored hash between Refresh checking the
// token and swapping the hash, as another refresh with the same token would.
type racingUsers struct {
	UserStore
	beforeRotate func()
}

func (r *racingUsers) RotateRefreshTokenHash(ctx context.Context, arg db.RotateRefreshTokenHashParams) (int64, error) {
	r.beforeRotate()
	return r.UserStore.RotateRefreshTokenHash(ctx, arg)
}

func TestRefreshLosesARaceWithAnotherRefresh(t *testing.T) {
	users := &racingUsers{UserStore: newFakeStore(), beforeRotate: func() {}}
	blocklist, _ := newTestBlocklist(t)
	svc := NewService(users, newTestTokens(), blocklist, PasswordReset{}, nil, testLogger)
	s := mustRegister(t, svc, "ann@example.com", "password123")

	users.beforeRotate = func() {
		winner := "hash stored by the refresh that got there first"
		// Refresh calls this on the test's goroutine, so Fatal may stop it.
		if err := users.SetRefreshTokenHash(context.Background(), db.SetRefreshTokenHashParams{ID: s.User.ID, RefreshTokenHash: &winner}); err != nil {
			t.Fatal(err)
		}
	}
	_, err := svc.Refresh(context.Background(), s.Tokens.RefreshToken)
	wantRefreshRefused(t, err)
	if !errors.Is(err, ErrRefreshTokenChanged) {
		t.Errorf("got %v, want it caused by ErrRefreshTokenChanged", err)
	}
}

func TestLogout(t *testing.T) {
	svc, users := newTestService(t)
	ctx := context.Background()
	s := mustRegister(t, svc, "ann@example.com", "password123")
	p := mustPrincipal(t, svc, s)

	if err := svc.Logout(ctx, p, s.Tokens.RefreshToken); err != nil {
		t.Fatalf("Logout: %v", err)
	}
	wantNoSession(t, users, s.User.ID)
	if !isRevoked(t, svc, p.JTI) || !isRevoked(t, svc, refreshJTI(t, svc, s.Tokens.RefreshToken)) {
		t.Error("the access and refresh token are not both on the blocklist")
	}
	_, err := svc.Refresh(ctx, s.Tokens.RefreshToken)
	wantRefreshRefused(t, err)

	// Clearing an empty hash is fine, so logging out again is too.
	if err := svc.Logout(ctx, p, s.Tokens.RefreshToken); err != nil {
		t.Errorf("second Logout: %v", err)
	}
}

// A refresh token that is missing, invalid or another user's is left alone,
// and the logout still succeeds.
func TestLogoutIgnoresABadRefreshToken(t *testing.T) {
	svc, users := newTestService(t)
	ctx := context.Background()
	ann := mustRegister(t, svc, "ann@example.com", "password123")
	bob := mustRegister(t, svc, "bob@example.com", "password123")
	p := mustPrincipal(t, svc, ann)

	tests := map[string]string{"missing": "", "not a JWT": "not-a-jwt", "another user's": bob.Tokens.RefreshToken}
	for name, raw := range tests {
		if err := svc.Logout(ctx, p, raw); err != nil {
			t.Errorf("Logout with a refresh token that is %s: %v", name, err)
		}
	}
	wantNoSession(t, users, ann.User.ID)
	// Bob's token is not Ann's to revoke: his session goes on.
	if _, err := svc.Refresh(ctx, bob.Tokens.RefreshToken); err != nil {
		t.Errorf("Bob's refresh token stopped working: %v", err)
	}
}

// Without Redis the tokens cannot be revoked, and the client must know: 503.
// The rest of the logout is still done, so the session ends.
func TestLogoutWhileRedisIsDown(t *testing.T) {
	users := newFakeStore()
	blocklist, mr := newTestBlocklist(t)
	svc := NewService(users, newTestTokens(), blocklist, PasswordReset{}, nil, testLogger)
	s := mustRegister(t, svc, "ann@example.com", "password123")
	p := mustPrincipal(t, svc, s)

	mr.Close()
	wantAppError(t, svc.Logout(context.Background(), p, s.Tokens.RefreshToken), http.StatusServiceUnavailable)
	wantNoSession(t, users, s.User.ID)
}

func TestCurrentUser(t *testing.T) {
	svc, _ := newTestService(t)
	s := mustRegister(t, svc, "ann@example.com", "password123")

	u, err := svc.CurrentUser(context.Background(), s.User.ID)
	if err != nil || u.Email != "ann@example.com" {
		t.Errorf("got %q (%v), want ann@example.com", u.Email, err)
	}
	_, err = svc.CurrentUser(context.Background(), s.User.ID+1)
	wantAppError(t, err, http.StatusUnauthorized)
}
