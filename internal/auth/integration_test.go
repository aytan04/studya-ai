package auth

import (
	"context"
	"crypto/rand"
	"os"
	"strings"
	"testing"

	"github.com/aytan04/studya/internal/database"
	"github.com/aytan04/studya/internal/db"
)

// TestRegisterAndLoginWithPostgres checks what the fake store cannot: that the
// real users table ends up with a hash of the refresh token, never the token.
// It runs only when TEST_DATABASE_URL is set (make test-db sets it to
// DATABASE_URL), in a transaction that is rolled back, so it leaves no data behind.
func TestRegisterAndLoginWithPostgres(t *testing.T) {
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
	svc := NewService(db.New(tx), newTestTokens(), testLogger)

	// The database may hold real accounts: a random email cannot clash with one.
	email := "integration-" + strings.ToLower(rand.Text()) + "@example.com"
	registered, err := svc.Register(ctx, RegisterRequest{Email: email, Password: "password123", Name: "Ali"})
	if err != nil {
		t.Fatalf("Register: %v", err)
	}
	// storedHash reads the column itself, not through the service.
	storedHash := func() string {
		t.Helper()
		var hash *string
		err := tx.QueryRow(ctx, "SELECT refresh_token_hash FROM users WHERE id = $1", registered.User.ID).Scan(&hash)
		if err != nil {
			t.Fatal(err)
		}
		if hash == nil {
			t.Fatal("refresh_token_hash is NULL")
		}
		return *hash
	}
	registerHash := storedHash()

	loggedIn, err := svc.Login(ctx, LoginRequest{Email: strings.ToUpper(email), Password: "password123"})
	if err != nil {
		t.Fatalf("Login: %v", err)
	}
	hash := storedHash()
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
