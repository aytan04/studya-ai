package database

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/aytan04/studya/internal/db"
)

// Conn runs queries and starts transactions. The app passes its
// *pgxpool.Pool. A test can pass a pgx.Tx that it rolls back when it ends:
// Begin on a pgx.Tx starts a savepoint inside it, so even code that uses
// WithTx then leaves no data behind.
type Conn interface {
	db.DBTX
	Begin(ctx context.Context) (pgx.Tx, error)
}

var (
	_ Conn = (*pgxpool.Pool)(nil)
	_ Conn = pgx.Tx(nil)
)

// WithTx runs fn in one transaction: it commits when fn returns nil and rolls
// back when fn returns an error or panics. Use it when several queries must
// succeed or fail together, like creating a workspace and its owner's member row:
//
//	err := database.WithTx(ctx, pool, func(q *db.Queries) error {
//		ws, err := q.CreateWorkspace(ctx, db.CreateWorkspaceParams{Name: name, OwnerID: userID})
//		if err != nil {
//			return err // rolls back
//		}
//		_, err = q.AddMember(ctx, db.AddMemberParams{WorkspaceID: ws.ID, UserID: userID, Role: "owner"})
//		return err // nil commits
//	})
//
// fn's error is returned unchanged, so an *response.AppError still reaches the client.
//
// On a pgx.Tx the transaction is a savepoint: a failing fn undoes only its own
// work, and the outer transaction goes on.
func WithTx(ctx context.Context, conn Conn, fn func(q *db.Queries) error) error {
	tx, err := conn.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin transaction: %w", err)
	}
	// After a successful Commit, Rollback does nothing, so this only undoes the
	// work when fn fails or panics.
	defer func() { _ = tx.Rollback(ctx) }()

	if err := fn(db.New(tx)); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit transaction: %w", err)
	}
	return nil
}
