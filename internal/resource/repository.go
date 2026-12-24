package resource

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/aytan04/studya/internal/database"
	"github.com/aytan04/studya/internal/db"
	"github.com/aytan04/studya/internal/workspace"
)

// The repository's errors. The service turns each into the answer the client
// gets. Create also gives workspace.ErrNotFound: see there.
var (
	// ErrNotFound: there is no such resource, or the user is not in its
	// workspace, or a write found none it may change. All look the same.
	ErrNotFound = errors.New("resource not found")
	// ErrLimitReached: the workspace holds maxResources files already.
	ErrLimitReached = errors.New("the workspace holds the most files it may")
)

// queriesRepository is the Repository on the sqlc queries.
type queriesRepository struct {
	conn database.Conn // for transactions
	q    *db.Queries   // on conn, for everything else
}

// NewRepository returns the Repository on conn: the connection pool, or in
// tests a transaction, inside which Create uses a savepoint.
func NewRepository(conn database.Conn) Repository {
	return queriesRepository{conn: conn, q: db.New(conn)}
}

func (r queriesRepository) GetMembership(ctx context.Context, workspaceID, userID int64) (workspace.Role, error) {
	role, err := r.q.GetMembership(ctx, db.GetMembershipParams{WorkspaceID: workspaceID, UserID: userID})
	return workspace.Role(role), noRowsAs(err, workspace.ErrNotMember)
}

func (r queriesRepository) Count(ctx context.Context, workspaceID int64) (int64, error) {
	return r.q.CountResources(ctx, workspaceID)
}

// Create inserts the row of an uploaded file, in one transaction:
//
//  1. LockWorkspaceForUpload locks the workspace's row, so a second upload to
//     it waits until this one is done. No row: the workspace was deleted, or
//     the user may not upload to it any more, so workspace.ErrNotFound.
//  2. The files are counted again: two uploads that both passed the service's
//     count cannot both take the last place. maxResources already:
//     ErrLimitReached.
//  3. The row is inserted, with p.UploadedByID as the user.
func (r queriesRepository) Create(ctx context.Context, p db.CreateResourceParams) (db.ListResourcesRow, error) {
	var row db.CreateResourceRow
	err := database.WithTx(ctx, r.conn, func(q *db.Queries) error {
		_, err := q.LockWorkspaceForUpload(ctx, db.LockWorkspaceForUploadParams{WorkspaceID: p.WorkspaceID, UserID: p.UploadedByID})
		if errors.Is(err, pgx.ErrNoRows) {
			return workspace.ErrNotFound
		}
		if err != nil {
			return fmt.Errorf("lock the workspace: %w", err)
		}
		n, err := q.CountResources(ctx, p.WorkspaceID)
		if err != nil {
			return fmt.Errorf("count the files: %w", err)
		}
		if n >= maxResources {
			return ErrLimitReached
		}
		row, err = q.CreateResource(ctx, p)
		if err != nil {
			return fmt.Errorf("insert the row: %w", err)
		}
		return nil
	})
	if err != nil {
		return db.ListResourcesRow{}, err
	}
	// The conversion compiles only while both queries return the same columns.
	return db.ListResourcesRow(row), nil
}

func (r queriesRepository) List(ctx context.Context, workspaceID int64) ([]db.ListResourcesRow, error) {
	return r.q.ListResources(ctx, workspaceID)
}

// GetForUser gives ErrNotFound when there is no such resource, or the user is
// not in its workspace.
func (r queriesRepository) GetForUser(ctx context.Context, id, userID int64) (db.GetResourceForUserRow, error) {
	row, err := r.q.GetResourceForUser(ctx, db.GetResourceForUserParams{ID: id, UserID: userID})
	return row, noRowsAs(err, ErrNotFound)
}

// Delete deletes the row and returns its storage key. It gives ErrNotFound
// when it deleted nothing: there is no such resource in the workspace, or the
// user may not delete it.
func (r queriesRepository) Delete(ctx context.Context, id, workspaceID, userID int64) (string, error) {
	key, err := r.q.DeleteResource(ctx, db.DeleteResourceParams{ID: id, WorkspaceID: workspaceID, UserID: userID})
	return key, noRowsAs(err, ErrNotFound)
}

// noRowsAs turns the missing row pgx reports into sentinel.
func noRowsAs(err, sentinel error) error {
	if errors.Is(err, pgx.ErrNoRows) {
		return sentinel
	}
	return err
}
