package workbench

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
// gets.
var (
	// ErrNotFound: there is no such workbench, or the user is not in its
	// workspace, or a write found none it may change. All look the same.
	ErrNotFound = errors.New("workbench not found")
	// ErrInvalidResources: SetResources got an id that does not exist, or that
	// belongs to another workspace.
	ErrInvalidResources = errors.New("some resource ids are not resources of the workspace")
)

// queriesRepository is the Repository on the sqlc queries.
type queriesRepository struct {
	conn database.Conn // for transactions
	q    *db.Queries   // on conn, for everything else
}

// NewRepository returns the Repository on conn: the connection pool, or in
// tests a transaction, inside which SetResources uses a savepoint.
func NewRepository(conn database.Conn) Repository {
	return queriesRepository{conn: conn, q: db.New(conn)}
}

func (r queriesRepository) GetMembership(ctx context.Context, workspaceID, userID int64) (workspace.Role, error) {
	role, err := r.q.GetMembership(ctx, db.GetMembershipParams{WorkspaceID: workspaceID, UserID: userID})
	return workspace.Role(role), noRowsAs(err, workspace.ErrNotMember)
}

func (r queriesRepository) Create(ctx context.Context, workspaceID, userID int64, name string) (db.Workbench, error) {
	return r.q.CreateWorkbench(ctx, db.CreateWorkbenchParams{WorkspaceID: workspaceID, Name: name, CreatedByID: userID})
}

func (r queriesRepository) List(ctx context.Context, workspaceID int64) ([]db.ListWorkbenchesRow, error) {
	return r.q.ListWorkbenches(ctx, workspaceID)
}

// GetForUser gives ErrNotFound when there is no such workbench, or the user
// is not in its workspace.
func (r queriesRepository) GetForUser(ctx context.Context, id, userID int64) (db.GetWorkbenchForUserRow, error) {
	w, err := r.q.GetWorkbenchForUser(ctx, db.GetWorkbenchForUserParams{ID: id, UserID: userID})
	return w, noRowsAs(err, ErrNotFound)
}

// Rename gives ErrNotFound when there is no such workbench in the workspace,
// or the user may not rename it.
func (r queriesRepository) Rename(ctx context.Context, id, workspaceID, userID int64, name string) (db.ListWorkbenchesRow, error) {
	w, err := r.q.RenameWorkbench(ctx, db.RenameWorkbenchParams{ID: id, WorkspaceID: workspaceID, UserID: userID, Name: name})
	// The conversion compiles only while both queries return the same columns.
	return db.ListWorkbenchesRow(w), noRowsAs(err, ErrNotFound)
}

// Delete gives ErrNotFound when it deleted nothing: there is no such
// workbench in the workspace, or the user may not delete it.
func (r queriesRepository) Delete(ctx context.Context, id, workspaceID, userID int64) error {
	n, err := r.q.DeleteWorkbench(ctx, db.DeleteWorkbenchParams{ID: id, WorkspaceID: workspaceID, UserID: userID})
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

func (r queriesRepository) ListResources(ctx context.Context, id int64) ([]db.ListWorkbenchResourcesRow, error) {
	return r.q.ListWorkbenchResources(ctx, id)
}

// SetResources makes resourceIDs the whole list of resources linked to the
// workbench, in one transaction: all of it happens, or none of it, and the
// old list stays. resourceIDs must hold each id once (the service removes
// repeats): the count of linked rows is compared with its length.
//
//  1. LockWorkbench locks the workbench's row, so a second SetResources on it
//     waits until this one is done. No row: ErrNotFound.
//  2. The old links go, and the new ones are made, only to resources of the
//     workbench's workspace.
//  3. Fewer rows than ids: some id was wrong, ErrInvalidResources, and the
//     transaction is undone.
//  4. The workbench is marked as changed, and the new list comes back.
func (r queriesRepository) SetResources(ctx context.Context, id, workspaceID, userID int64, resourceIDs []int64) ([]db.ListWorkbenchResourcesRow, error) {
	var list []db.ListWorkbenchResourcesRow
	err := database.WithTx(ctx, r.conn, func(q *db.Queries) error {
		_, err := q.LockWorkbench(ctx, db.LockWorkbenchParams{ID: id, WorkspaceID: workspaceID, UserID: userID})
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return fmt.Errorf("lock the workbench: %w", err)
		}
		if err := q.ClearWorkbenchResources(ctx, id); err != nil {
			return fmt.Errorf("unlink the old resources: %w", err)
		}
		n, err := q.LinkWorkbenchResources(ctx, db.LinkWorkbenchResourcesParams{WorkbenchID: id, ResourceIds: resourceIDs, WorkspaceID: workspaceID})
		if err != nil {
			return fmt.Errorf("link the new resources: %w", err)
		}
		if n != int64(len(resourceIDs)) {
			return ErrInvalidResources
		}
		if err := q.TouchWorkbench(ctx, id); err != nil {
			return fmt.Errorf("mark the workbench changed: %w", err)
		}
		list, err = q.ListWorkbenchResources(ctx, id)
		if err != nil {
			return fmt.Errorf("list the new resources: %w", err)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return list, nil
}

// noRowsAs turns the missing row pgx reports into sentinel.
func noRowsAs(err, sentinel error) error {
	if errors.Is(err, pgx.ErrNoRows) {
		return sentinel
	}
	return err
}
