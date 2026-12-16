package database

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/aytan04/studya/internal/db"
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
//		_, err = q.AddWorkspaceMember(ctx, db.AddWorkspaceMemberParams{WorkspaceID: ws.ID, UserID: userID, Role: "owner"})
//		return err // nil commits
//	})
//
// fn's error is returned unchanged, so an *response.AppError still reaches the client.
func WithTx(ctx context.Context, pool *pgxpool.Pool, fn func(q *db.Queries) error) error {
	tx, err := pool.Begin(ctx)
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
