package auth

import (
	"context"
	"crypto/rand"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/aytan04/studya/internal/database"
	"github.com/aytan04/studya/internal/db"
)

// These tests check what the fake store cannot, on a real, migrated database.
// They run only when TEST_DATABASE_URL is set (make test-db sets it to
// DATABASE_URL).

// testTx returns a transaction that is rolled back when the test ends, so the
// test leaves no data behind.
func testTx(t *testing.T) pgx.Tx {
	t.Helper()
	url := os.Getenv("TEST_DATABASE_URL")
	if url == "" {
		t.Skip("TEST_DATABASE_URL is not set; run make test-db")
	}
	ctx := context.Background()
	pool, err := database.NewPostgres(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
	return tx
}

// randomEmail cannot clash with a real account the database may hold.
func randomEmail() string {
	return "integration-" + strings.ToLower(rand.Text()) + "@example.com"
}

// storedHash reads the user's refresh_token_hash column itself, not through
// the service.
func storedHash(t *testing.T, tx pgx.Tx, userID int64) string {
	t.Helper()
	var hash *string
	err := tx.QueryRow(context.Background(), "SELECT refresh_token_hash FROM users WHERE id = $1", userID).Scan(&hash)
	if err != nil {
		t.Fatal(err)
	}
	if hash == nil {
		t.Fatal("refresh_token_hash is NULL")
	}
	return *hash
}

// The users table ends up with a hash of the refresh token, never the token.
func TestRegisterAndLoginWithPostgres(t *testing.T) {
	tx := testTx(t)
	ctx := context.Background()
	blocklist, _ := newTestBlocklist(t)
	svc := NewService(db.New(tx), newTestTokens(), blocklist, PasswordReset{}, nil, testLogger)

	email := randomEmail()
	registered, err := svc.Register(ctx, RegisterRequest{Email: email, Password: "password123", Name: "Ali"})
	if err != nil {
		t.Fatalf("Register: %v", err)
	}
	registerHash := storedHash(t, tx, registered.User.ID)

	loggedIn, err := svc.Login(ctx, LoginRequest{Email: strings.ToUpper(email), Password: "password123"})
	if err != nil {
		t.Fatalf("Login: %v", err)
	}
	hash := storedHash(t, tx, registered.User.ID)
	if strings.Contains(hash, loggedIn.Tokens.RefreshToken) {
		t.Fatal("refresh_token_hash holds the raw refresh token")
	}
	if hash == registerHash {
		t.Error("login left the hash that register stored")
	}
	if ok, err := CheckToken(loggedIn.Tokens.RefreshToken, hash); !ok || err != nil {
		t.Errorf("refresh_token_hash is not a hash of the login's refresh token (%v)", err)
	}
}

// Refresh on the real RotateRefreshTokenHash: with the right old hash it swaps
// in the new one. When the hash changed between the check and the swap, as
// another refresh would change it, the query changes 0 rows, which Refresh
// reports as ErrRefreshTokenChanged, and the other refresh's hash stays.
func TestRotationWithPostgres(t *testing.T) {
	tx := testTx(t)
	ctx := context.Background()
	users := &racingUsers{UserStore: db.New(tx), beforeRotate: func() {}}
	blocklist, _ := newTestBlocklist(t)
	svc := NewService(users, newTestTokens(), blocklist, PasswordReset{}, nil, testLogger)
	s := mustRegister(t, svc, randomEmail(), "password123")

	rotated, err := svc.Refresh(ctx, s.Tokens.RefreshToken)
	if err != nil {
		t.Fatalf("Refresh: %v", err)
	}
	if ok, err := CheckToken(rotated.Tokens.RefreshToken, storedHash(t, tx, s.User.ID)); !ok || err != nil {
		t.Errorf("the stored hash is not of the new refresh token (%v)", err)
	}

	winner := "hash stored by the refresh that got there first"
	users.beforeRotate = func() {
		if _, err := tx.Exec(ctx, "UPDATE users SET refresh_token_hash = $1 WHERE id = $2", winner, s.User.ID); err != nil {
			t.Fatal(err)
		}
	}
	_, err = svc.Refresh(ctx, rotated.Tokens.RefreshToken)
	wantRefreshRefused(t, err)
	if !errors.Is(err, ErrRefreshTokenChanged) {
		t.Errorf("got %v, want it caused by ErrRefreshTokenChanged", err)
	}
	if got := storedHash(t, tx, s.User.ID); got != winner {
		t.Errorf("stored hash %q, want the other refresh's", got)
	}
}

// ResetPassword on the real UpdatePassword: it stores a hash of the new
// password and clears the refresh token hash, and the "password changed" email
// goes to the address RETURNING gives. For an account deleted after the link
// went out, RETURNING finds no row: the same 400 as a token that does not work.
func TestResetPasswordWithPostgres(t *testing.T) {
	tx := testTx(t)
	ctx := context.Background()
	rdb, _ := newTestRedis(t)
	mailer := &fakeMailer{}
	svc := NewService(db.New(tx), newTestTokens(), NewRedisBlocklist(rdb), PasswordReset{
		Store: NewRedisResetStore(rdb), Mailer: mailer, TTL: time.Minute, FrontendURL: testFrontendURL,
	}, nil, testLogger)
	svc.runAsync = func(work func()) { work() }
	email := randomEmail()
	s := mustRegister(t, svc, email, "password123")

	if err := svc.ForgotPassword(ctx, email); err != nil {
		t.Fatalf("ForgotPassword: %v", err)
	}
	if err := svc.ResetPassword(ctx, resetTokenIn(t, mailer.last(t)), "new password 456"); err != nil {
		t.Fatalf("ResetPassword: %v", err)
	}
	var passwordHash string
	var refreshHash *string
	err := tx.QueryRow(ctx, "SELECT password_hash, refresh_token_hash FROM users WHERE id = $1", s.User.ID).Scan(&passwordHash, &refreshHash)
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := CheckPassword("new password 456", passwordHash); !ok || err != nil {
		t.Errorf("password_hash is not a hash of the new password (%v)", err)
	}
	if refreshHash != nil {
		t.Error("refresh_token_hash is still set: the sessions from before live on")
	}
	if m := mailer.last(t); m.ToEmail != email || m.Subject != "Your Studya password was changed" {
		t.Errorf("sent %q to %s, want the password changed email to %s", m.Subject, m.ToEmail, email)
	}

	if err := svc.ForgotPassword(ctx, email); err != nil {
		t.Fatalf("ForgotPassword: %v", err)
	}
	token := resetTokenIn(t, mailer.last(t))
	if _, err := tx.Exec(ctx, "DELETE FROM users WHERE id = $1", s.User.ID); err != nil {
		t.Fatal(err)
	}
	wantResetRefused(t, svc.ResetPassword(ctx, token, "third password 789"))
}

// Google sign-in on the real queries: a new account, found again by its Google
// id, and a password account that gets a Google account linked. The real
// unique indexes refuse a second account with the same Google id or email with
// the error googleAccount looks the email up again on.
func TestLoginWithGoogleWithPostgres(t *testing.T) {
	tx := testTx(t)
	ctx := context.Background()
	queries := db.New(tx)
	g := GoogleUser{Sub: "integration-" + rand.Text(), Email: randomEmail(), Name: "Ann Lee", EmailVerified: true}

	created, err := loginWithGoogle(t, queries, g)
	if err != nil {
		t.Fatalf("LoginWithGoogle: %v", err)
	}
	var googleID *string
	var passwordHash *string
	err = tx.QueryRow(ctx, "SELECT google_id, password_hash FROM users WHERE id = $1", created.User.ID).Scan(&googleID, &passwordHash)
	if err != nil {
		t.Fatal(err)
	}
	if googleID == nil || *googleID != g.Sub || passwordHash != nil {
		t.Errorf("google_id = %v, password_hash set: %v; want the Google id and no password", googleID, passwordHash != nil)
	}
	if again, err := loginWithGoogle(t, queries, g); err != nil || again.User.ID != created.User.ID {
		t.Errorf("second sign-in: user %d, %v; want user %d", again.User.ID, err, created.User.ID)
	}

	blocklist, _ := newTestBlocklist(t)
	email := randomEmail()
	registered := mustRegister(t, NewService(queries, newTestTokens(), blocklist, PasswordReset{}, nil, testLogger), email, "password123")
	other := GoogleUser{Sub: "integration-" + rand.Text(), Email: email, Name: "Bo", EmailVerified: true}
	if linked, err := loginWithGoogle(t, queries, other); err != nil || linked.User.ID != registered.User.ID {
		t.Fatalf("got user %d, %v; want the password account, user %d", linked.User.ID, err, registered.User.ID)
	}
	if err := tx.QueryRow(ctx, "SELECT google_id FROM users WHERE id = $1", registered.User.ID).Scan(&googleID); err != nil {
		t.Fatal(err)
	}
	if googleID == nil || *googleID != other.Sub {
		t.Errorf("google_id = %v, want %q", googleID, other.Sub)
	}

	for name, twin := range map[string]db.CreateGoogleUserParams{
		"same google id": {Email: randomEmail(), Name: "Twin", GoogleID: g.Sub},
		"same email":     {Email: strings.ToUpper(g.Email), Name: "Twin", GoogleID: "integration-" + rand.Text()},
	} {
		// In a savepoint: a refused insert aborts the transaction it runs in, and
		// the test's must go on. Outside one, each query is a transaction of its own.
		sp, err := tx.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := db.New(sp).CreateGoogleUser(ctx, twin); !isUniqueViolation(err) {
			t.Errorf("%s: CreateGoogleUser = %v, want a unique violation", name, err)
		}
		if err := sp.Rollback(ctx); err != nil {
			t.Fatal(err)
		}
	}
}
