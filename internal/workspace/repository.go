package workspace

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/aytan04/studya/internal/database"
	"github.com/aytan04/studya/internal/db"
)

// The repository's errors for a workspace it cannot find. The service and
// Access turn both into the same 404, so the client cannot tell them apart.
var (
	// ErrNotFound: a write found no workspace it may change. The writes check
	// the rule in SQL, so a workspace the user may not change looks the same
	// as one that does not exist.
	ErrNotFound = errors.New("workspace not found")
	// ErrNotMember: the user is not a member of the workspace, which may not
	// exist either.
	ErrNotMember = errors.New("not a member of the workspace")
)

// queriesRepository is the Repository on the sqlc queries.
type queriesRepository struct {
	conn database.Conn // for transactions
	q    *db.Queries   // on conn, for everything else
}

// NewRepository returns the Repository on conn: the connection pool, or in
// tests a transaction, inside which CreateWithOwner then uses a savepoint.
func NewRepository(conn database.Conn) Repository {
	return queriesRepository{conn: conn, q: db.New(conn)}
}

func (r queriesRepository) GetMembership(ctx context.Context, workspaceID, userID int64) (Role, error) {
	role, err := r.q.GetMembership(ctx, db.GetMembershipParams{WorkspaceID: workspaceID, UserID: userID})
	return Role(role), noRowsAs(err, ErrNotMember)
}

// CreateWithOwner creates the workspace and makes ownerID its owner, a member
// with role owner, in one transaction: if the second insert fails, the first
// is undone.
func (r queriesRepository) CreateWithOwner(ctx context.Context, name string, ownerID int64) (db.Workspace, error) {
	var ws db.Workspace
	err := database.WithTx(ctx, r.conn, func(q *db.Queries) error {
		var err error
		ws, err = q.CreateWorkspace(ctx, db.CreateWorkspaceParams{Name: name, OwnerID: ownerID})
		if err != nil {
			return fmt.Errorf("insert workspace: %w", err)
		}
		_, err = q.AddMember(ctx, db.AddMemberParams{WorkspaceID: ws.ID, UserID: ownerID, Role: string(RoleOwner)})
		if err != nil {
			return fmt.Errorf("insert owner's member row: %w", err)
		}
		return nil
	})
	if err != nil {
		return db.Workspace{}, err
	}
	return ws, nil
}

func (r queriesRepository) ListForUser(ctx context.Context, userID int64) ([]db.ListWorkspacesForUserRow, error) {
	return r.q.ListWorkspacesForUser(ctx, userID)
}

func (r queriesRepository) GetForUser(ctx context.Context, workspaceID, userID int64) (db.GetWorkspaceForUserRow, error) {
	ws, err := r.q.GetWorkspaceForUser(ctx, db.GetWorkspaceForUserParams{ID: workspaceID, UserID: userID})
	return ws, noRowsAs(err, ErrNotMember)
}

func (r queriesRepository) GetCounts(ctx context.Context, workspaceID int64) (db.GetWorkspaceCountsRow, error) {
	return r.q.GetWorkspaceCounts(ctx, workspaceID)
}

func (r queriesRepository) ListRecentActivity(ctx context.Context, workspaceID int64, limit int32) ([]db.ListRecentActivityRow, error) {
	return r.q.ListRecentActivity(ctx, db.ListRecentActivityParams{WorkspaceID: workspaceID, Limit: limit})
}

// UpdateName gives ErrNotFound when there is no such workspace, or the user's
// role in it may not edit it.
func (r queriesRepository) UpdateName(ctx context.Context, workspaceID, userID int64, name string) (db.Workspace, error) {
	ws, err := r.q.UpdateWorkspaceName(ctx, db.UpdateWorkspaceNameParams{ID: workspaceID, Name: name, UserID: userID})
	return ws, noRowsAs(err, ErrNotFound)
}

// Delete gives ErrNotFound when it deleted nothing: there is no such
// workspace, or ownerID does not own it.
func (r queriesRepository) Delete(ctx context.Context, workspaceID, ownerID int64) error {
	n, err := r.q.DeleteWorkspaceByOwner(ctx, db.DeleteWorkspaceByOwnerParams{ID: workspaceID, OwnerID: ownerID})
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

// noRowsAs turns the missing row pgx reports into sentinel.
func noRowsAs(err, sentinel error) error {
	if errors.Is(err, pgx.ErrNoRows) {
		return sentinel
	}
	return err
}
