package settings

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
	"github.com/aytan04/studya/internal/user"
)

// These tests check what the fake repository cannot, on a real, migrated
// database. They run only when TEST_DATABASE_URL is set (make test-db sets it
// to DATABASE_URL).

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

// UpdateName changes the row and returns it; once the user is deleted, both
// methods give user.ErrNotFound, not pgx's missing row.
func TestRepositoryWithPostgres(t *testing.T) {
	tx := testTx(t)
	ctx := context.Background()
	q := db.New(tx)
	repo := NewRepository(q)

	email := "integration-" + strings.ToLower(rand.Text()) + "@example.com"
	created, err := q.CreateUser(ctx, db.CreateUserParams{Email: email, Name: "Old name"})
	if err != nil {
		t.Fatal(err)
	}
	if updated, err := repo.UpdateName(ctx, created.ID, "Ali"); err != nil || updated.Name != "Ali" {
		t.Fatalf("UpdateName: got %q, %v; want Ali", updated.Name, err)
	}
	if got, err := repo.GetByID(ctx, created.ID); err != nil || got.Name != "Ali" {
		t.Fatalf("GetByID: got %q, %v; want Ali", got.Name, err)
	}

	if _, err := tx.Exec(ctx, "DELETE FROM users WHERE id = $1", created.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := repo.GetByID(ctx, created.ID); !errors.Is(err, user.ErrNotFound) {
		t.Errorf("GetByID of a deleted user: got %v, want user.ErrNotFound", err)
	}
	if _, err := repo.UpdateName(ctx, created.ID, "Ali"); !errors.Is(err, user.ErrNotFound) {
		t.Errorf("UpdateName of a deleted user: got %v, want user.ErrNotFound", err)
	}
}
