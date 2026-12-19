package auth

import (
	"context"
	"crypto/rand"
	"errors"
	"os"
	"strings"
	"testing"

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
	svc := NewService(db.New(tx), newTestTokens(), blocklist, testLogger)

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
	svc := NewService(users, newTestTokens(), blocklist, testLogger)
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
