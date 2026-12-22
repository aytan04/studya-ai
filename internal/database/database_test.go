package database_test

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"net/http"
	"os"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/aytan04/studya/internal/database"
	"github.com/aytan04/studya/internal/db"
	"github.com/aytan04/studya/internal/response"
)

// These tests talk to a real, migrated database. They run only when
// TEST_DATABASE_URL is set (make test-db sets it to DATABASE_URL).

func testPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	url := os.Getenv("TEST_DATABASE_URL")
	if url == "" {
		t.Skip("TEST_DATABASE_URL is not set; run make test-db")
	}
	pool, err := database.NewPostgres(context.Background(), url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	return pool
}

// testQueries runs the test's queries in a transaction that is rolled back
// when the test ends, so the test leaves no data behind.
func testQueries(t *testing.T) *db.Queries {
	t.Helper()
	tx, err := testPool(t).Begin(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
	return db.New(tx)
}

func TestCreateAndFindUser(t *testing.T) {
	q := testQueries(t)
	ctx := context.Background()

	created, err := q.CreateUser(ctx, db.CreateUserParams{Email: "Ali@Example.com", Name: "Ali"})
	if err != nil {
		t.Fatalf("CreateUser: %v", err)
	}
	found, err := q.GetUserByEmail(ctx, "ali@example.com")
	if err != nil {
		t.Fatalf("GetUserByEmail: %v", err)
	}
	if found.ID != created.ID {
		t.Errorf("found user %d, want %d", found.ID, created.ID)
	}
}

func TestMissingUserIsNotFound(t *testing.T) {
	q := testQueries(t)

	_, err := q.GetUserByID(context.Background(), -1)
	if !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("got %v, want pgx.ErrNoRows", err)
	}
	if status := response.FromError(err).Status; status != http.StatusNotFound {
		t.Errorf("FromError gives %d, want 404", status)
	}
}

func TestDuplicateEmailIsConflict(t *testing.T) {
	q := testQueries(t)
	ctx := context.Background()

	if _, err := q.CreateUser(ctx, db.CreateUserParams{Email: "same@example.com"}); err != nil {
		t.Fatalf("first CreateUser: %v", err)
	}
	_, err := q.CreateUser(ctx, db.CreateUserParams{Email: "SAME@example.com"})
	if status := response.FromError(err).Status; status != http.StatusConflict {
		t.Errorf("FromError gives %d (%v), want 409", status, err)
	}
}

// WithTx commits for real, so this test cannot run inside a rolled-back
// transaction. It uses a unique email and deletes the row when it ends.
func TestWithTxRollsBackOnErrorAndCommitsOnSuccess(t *testing.T) {
	pool := testPool(t)
	ctx := context.Background()
	email := "withtx-" + rand.Text() + "@example.com"
	t.Cleanup(func() { _, _ = pool.Exec(context.Background(), "DELETE FROM users WHERE email = $1", email) })
	saved := func() bool {
		t.Helper()
		exists, err := db.New(pool).EmailExists(ctx, email)
		if err != nil {
			t.Fatal(err)
		}
		return exists
	}

	errFail := errors.New("fail after insert")
	err := database.WithTx(ctx, pool, func(q *db.Queries) error {
		if _, err := q.CreateUser(ctx, db.CreateUserParams{Email: email}); err != nil {
			return err
		}
		return errFail
	})
	if !errors.Is(err, errFail) {
		t.Fatalf("WithTx returned %v, want fn's error", err)
	}
	if saved() {
		t.Fatal("the insert was kept although fn failed")
	}

	err = database.WithTx(ctx, pool, func(q *db.Queries) error {
		_, err := q.CreateUser(ctx, db.CreateUserParams{Email: email})
		return err
	})
	if err != nil {
		t.Fatalf("WithTx: %v", err)
	}
	if !saved() {
		t.Fatal("the insert was not committed")
	}
}

// On a pgx.Tx, WithTx works in a savepoint: a failing fn undoes its own work
// and nothing from before it, and even after a database error the outer
// transaction goes on. That is how tests run code that uses WithTx inside a
// transaction they roll back.
func TestWithTxInATransactionUsesASavepoint(t *testing.T) {
	ctx := context.Background()
	tx, err := testPool(t).Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
	q := db.New(tx)
	exists := func(email string) bool {
		t.Helper()
		found, err := q.EmailExists(ctx, email)
		if err != nil {
			t.Fatal(err)
		}
		return found
	}
	before, dropped, kept := "before-"+rand.Text()+"@example.com", "dropped-"+rand.Text()+"@example.com", "kept-"+rand.Text()+"@example.com"
	if _, err := q.CreateUser(ctx, db.CreateUserParams{Email: before}); err != nil {
		t.Fatal(err)
	}

	err = database.WithTx(ctx, tx, func(q *db.Queries) error {
		if _, err := q.CreateUser(ctx, db.CreateUserParams{Email: dropped}); err != nil {
			return err
		}
		_, err := q.CreateUser(ctx, db.CreateUserParams{Email: before}) // taken: aborts the transaction
		return err
	})
	if status := response.FromError(err).Status; status != http.StatusConflict {
		t.Fatalf("WithTx returned %v, want fn's unique violation", err)
	}
	if exists(dropped) {
		t.Error("the failed fn's insert was kept")
	}
	if !exists(before) {
		t.Error("the insert from before WithTx was undone too")
	}

	err = database.WithTx(ctx, tx, func(q *db.Queries) error {
		_, err := q.CreateUser(ctx, db.CreateUserParams{Email: kept})
		return err
	})
	if err != nil {
		t.Fatalf("WithTx: %v", err)
	}
	if !exists(kept) {
		t.Error("a successful fn's insert is not in the outer transaction")
	}
}

// Of many rotations from the same hash at the same moment, exactly one changes
// the row, so two refreshes with one token cannot both succeed. The racers need
// their own connections and a committed row, so the test deletes the row after.
func TestRotateRefreshTokenHashIsACompareAndSwap(t *testing.T) {
	pool := testPool(t)
	ctx := context.Background()
	q := db.New(pool)
	email := "rotate-" + rand.Text() + "@example.com"
	t.Cleanup(func() { _, _ = pool.Exec(context.Background(), "DELETE FROM users WHERE email = $1", email) })
	u, err := q.CreateUser(ctx, db.CreateUserParams{Email: email})
	if err != nil {
		t.Fatalf("CreateUser: %v", err)
	}
	old := "hash-0"
	if err := q.SetRefreshTokenHash(ctx, db.SetRefreshTokenHashParams{ID: u.ID, RefreshTokenHash: &old}); err != nil {
		t.Fatalf("SetRefreshTokenHash: %v", err)
	}

	var changed atomic.Int64
	var wg sync.WaitGroup
	for i := range 10 {
		wg.Go(func() {
			n, err := q.RotateRefreshTokenHash(ctx, db.RotateRefreshTokenHashParams{ID: u.ID, OldHash: old, NewHash: fmt.Sprintf("hash-%d", i+1)})
			if err != nil {
				t.Errorf("RotateRefreshTokenHash: %v", err)
			}
			changed.Add(n)
		})
	}
	wg.Wait()
	if n := changed.Load(); n != 1 {
		t.Errorf("%d of 10 rotations from the same hash changed the row, want 1", n)
	}
}
