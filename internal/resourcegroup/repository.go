package resourcegroup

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
	// ErrNotFound: there is no such group, or the user is not in its
	// workspace, or a write found none it may change. All look the same.
	ErrNotFound = errors.New("resource group not found")
	// ErrResourceNotFound: AddResource got a resource id that does not exist,
	// or one of another workspace. The two look the same.
	ErrResourceNotFound = errors.New("the resource is not in the group's workspace")
)

// queriesRepository is the Repository on the sqlc queries.
type queriesRepository struct {
	conn database.Conn // for transactions
	q    *db.Queries   // on conn, for everything else
}

// NewRepository returns the Repository on conn: the connection pool, or in
// tests a transaction, inside which AddResource and RemoveResource use a
// savepoint.
func NewRepository(conn database.Conn) Repository {
	return queriesRepository{conn: conn, q: db.New(conn)}
}

func (r queriesRepository) GetMembership(ctx context.Context, workspaceID, userID int64) (workspace.Role, error) {
	role, err := r.q.GetMembership(ctx, db.GetMembershipParams{WorkspaceID: workspaceID, UserID: userID})
	return workspace.Role(role), noRowsAs(err, workspace.ErrNotMember)
}

func (r queriesRepository) Create(ctx context.Context, workspaceID int64, name string) (db.ResourceGroup, error) {
	return r.q.CreateGroup(ctx, db.CreateGroupParams{WorkspaceID: workspaceID, Name: name})
}

func (r queriesRepository) List(ctx context.Context, workspaceID int64) ([]db.ListGroupsRow, error) {
	return r.q.ListGroups(ctx, workspaceID)
}

// GetForUser gives ErrNotFound when there is no such group, or the user is
// not in its workspace.
func (r queriesRepository) GetForUser(ctx context.Context, id, userID int64) (db.GetGroupForUserRow, error) {
	g, err := r.q.GetGroupForUser(ctx, db.GetGroupForUserParams{ID: id, UserID: userID})
	return g, noRowsAs(err, ErrNotFound)
}

// Get gives ErrNotFound when there is no such group (any more).
func (r queriesRepository) Get(ctx context.Context, id int64) (db.ListGroupsRow, error) {
	g, err := r.q.GetGroup(ctx, id)
	// The conversion compiles only while both queries return the same columns.
	return db.ListGroupsRow(g), noRowsAs(err, ErrNotFound)
}

// Rename gives ErrNotFound when it renamed nothing: there is no such group in
// the workspace, or the user may not rename it.
func (r queriesRepository) Rename(ctx context.Context, id, workspaceID, userID int64, name string) error {
	n, err := r.q.RenameGroup(ctx, db.RenameGroupParams{ID: id, WorkspaceID: workspaceID, UserID: userID, Name: name})
	return zeroAs(n, err, ErrNotFound)
}

// Delete gives ErrNotFound when it deleted nothing: there is no such group in
// the workspace, or the user may not delete it.
func (r queriesRepository) Delete(ctx context.Context, id, workspaceID, userID int64) error {
	n, err := r.q.DeleteGroup(ctx, db.DeleteGroupParams{ID: id, WorkspaceID: workspaceID, UserID: userID})
	return zeroAs(n, err, ErrNotFound)
}

// AddResource puts the resource in the group, and returns the group. A
// resource that is in it already stays there once. A resource that does not
// exist, or is another workspace's, is ErrResourceNotFound, and nothing
// changes: the insert alone could not tell that from "in it already", as
// both add no row.
func (r queriesRepository) AddResource(ctx context.Context, id, workspaceID, userID, resourceID int64) (db.ListGroupsRow, error) {
	return r.changeResources(ctx, id, workspaceID, userID, func(q *db.Queries) (int64, error) {
		_, err := q.LockResourceInWorkspace(ctx, db.LockResourceInWorkspaceParams{ID: resourceID, WorkspaceID: workspaceID})
		if errors.Is(err, pgx.ErrNoRows) {
			return 0, ErrResourceNotFound
		}
		if err != nil {
			return 0, fmt.Errorf("find the resource: %w", err)
		}
		return q.AddResourceToGroup(ctx, db.AddResourceToGroupParams{GroupID: id, ResourceID: resourceID})
	})
}

// RemoveResource takes the resource out of the group, and returns the group.
// A resource that is not in it is fine: nothing changes.
func (r queriesRepository) RemoveResource(ctx context.Context, id, workspaceID, userID, resourceID int64) (db.ListGroupsRow, error) {
	return r.changeResources(ctx, id, workspaceID, userID, func(q *db.Queries) (int64, error) {
		return q.RemoveResourceFromGroup(ctx, db.RemoveResourceFromGroupParams{GroupID: id, ResourceID: resourceID})
	})
}

// changeResources changes the group's resources with change, in one
// transaction:
//
//  1. LockGroup locks the group's row, so a second change to it waits until
//     this one is done. No row: ErrNotFound.
//  2. change runs, and says how many rows it added or removed.
//  3. If it changed any, the group is marked as changed (TouchGroup).
//  4. The group comes back as it is now.
func (r queriesRepository) changeResources(ctx context.Context, id, workspaceID, userID int64, change func(q *db.Queries) (int64, error)) (db.ListGroupsRow, error) {
	var group db.GetGroupRow
	err := database.WithTx(ctx, r.conn, func(q *db.Queries) error {
		_, err := q.LockGroup(ctx, db.LockGroupParams{ID: id, WorkspaceID: workspaceID, UserID: userID})
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return fmt.Errorf("lock the group: %w", err)
		}
		n, err := change(q)
		if err != nil {
			return err
		}
		if n > 0 {
			if err := q.TouchGroup(ctx, id); err != nil {
				return fmt.Errorf("mark the group changed: %w", err)
			}
		}
		group, err = q.GetGroup(ctx, id)
		if err != nil {
			return fmt.Errorf("read the group back: %w", err)
		}
		return nil
	})
	if err != nil {
		return db.ListGroupsRow{}, err
	}
	return db.ListGroupsRow(group), nil
}

// noRowsAs turns the missing row pgx reports into sentinel.
func noRowsAs(err, sentinel error) error {
	if errors.Is(err, pgx.ErrNoRows) {
		return sentinel
	}
	return err
}

// zeroAs turns a write that changed no row into sentinel.
func zeroAs(n int64, err, sentinel error) error {
	if err != nil {
		return err
	}
	if n == 0 {
		return sentinel
	}
	return nil
}
