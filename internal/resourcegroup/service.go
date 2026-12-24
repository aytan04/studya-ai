// Package resourcegroup serves the groups of a workspace's resources: named
// sets of its uploaded files, like "Week 1". A file can be in many groups,
// and deleting a group keeps its files.
//
// Create and List name a workspace, and check access with Access.Require.
// The routes with /:id name a group by its own id, and use the child-row
// pattern (see workspace.CheckRole): one query finds the group and the
// caller's role together, so a group that does not exist and one in another
// workspace get the same 404 "Resource group not found".
package resourcegroup

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/aytan04/studya/internal/db"
	"github.com/aytan04/studya/internal/response"
	"github.com/aytan04/studya/internal/workspace"
)

// Repository is what the service needs from the database, so tests can pass a
// fake. A group it cannot find, or the user may not reach, comes back as
// ErrNotFound; a membership as workspace.ErrNotMember.
type Repository interface {
	workspace.MembershipReader
	Create(ctx context.Context, workspaceID int64, name string) (db.ResourceGroup, error)
	List(ctx context.Context, workspaceID int64) ([]db.ListGroupsRow, error)
	GetForUser(ctx context.Context, id, userID int64) (db.GetGroupForUserRow, error)
	Get(ctx context.Context, id int64) (db.ListGroupsRow, error)
	Rename(ctx context.Context, id, workspaceID, userID int64, name string) error
	Delete(ctx context.Context, id, workspaceID, userID int64) error
	AddResource(ctx context.Context, id, workspaceID, userID, resourceID int64) (db.ListGroupsRow, error)
	RemoveResource(ctx context.Context, id, workspaceID, userID, resourceID int64) (db.ListGroupsRow, error)
}

// maxNameLength is the longest name the resource_groups table takes. Its
// CHECK counts characters, as utf8.RuneCountInString does, not bytes.
const maxNameLength = 100

// Service serves resource groups. Every method checks access first.
type Service struct {
	repo   Repository
	access *workspace.Access
}

func NewService(repo Repository) *Service {
	return &Service{repo: repo, access: workspace.NewAccess(repo)}
}

// Create makes a group in the workspace, with no resources in it. The owner
// and editors may. Require comes before the name is checked, so an outsider
// learns nothing from a bad name either.
func (s *Service) Create(ctx context.Context, userID, workspaceID int64, name string) (GroupResponse, error) {
	if _, err := s.access.Require(ctx, userID, workspaceID, workspace.PermEdit); err != nil {
		return GroupResponse{}, err
	}
	name, err := cleanName(name)
	if err != nil {
		return GroupResponse{}, err
	}
	g, err := s.repo.Create(ctx, workspaceID, name)
	if err != nil {
		return GroupResponse{}, fmt.Errorf("create a group in workspace %d: %w", workspaceID, err)
	}
	return toResponse(db.ListGroupsRow{
		ID:          g.ID,
		WorkspaceID: g.WorkspaceID,
		Name:        g.Name,
		CreatedAt:   g.CreatedAt,
		UpdatedAt:   g.UpdatedAt,
	}), nil
}

// List returns the groups of the workspace, oldest first, each with the ids of
// its resources. Any member may see them. With none, the list is empty, not
// nil, so it goes out as [], not null.
func (s *Service) List(ctx context.Context, userID, workspaceID int64) ([]GroupResponse, error) {
	if _, err := s.access.Require(ctx, userID, workspaceID, workspace.PermView); err != nil {
		return nil, err
	}
	rows, err := s.repo.List(ctx, workspaceID)
	if err != nil {
		return nil, fmt.Errorf("list the groups of workspace %d: %w", workspaceID, err)
	}
	return toResponses(rows), nil
}

// Rename changes the group's name, trimmed of spaces, and returns the group.
// The owner and editors may.
func (s *Service) Rename(ctx context.Context, userID, id int64, name string) (GroupResponse, error) {
	g, err := s.get(ctx, userID, id)
	if err != nil {
		return GroupResponse{}, err
	}
	name, err = cleanName(name)
	if err != nil {
		return GroupResponse{}, err
	}
	if err := s.repo.Rename(ctx, id, g.WorkspaceID, userID, name); err != nil {
		return GroupResponse{}, notFound(fmt.Errorf("rename group %d: %w", id, err))
	}
	// Read it back: the rename returns no row, and the answer needs the ids.
	renamed, err := s.repo.Get(ctx, id)
	if err != nil {
		return GroupResponse{}, notFound(fmt.Errorf("get group %d: %w", id, err))
	}
	return toResponse(renamed), nil
}

// Delete deletes the group. The owner and editors may. The resources in it
// stay: only their rows in resource_group_items go (ON DELETE CASCADE).
func (s *Service) Delete(ctx context.Context, userID, id int64) error {
	g, err := s.get(ctx, userID, id)
	if err != nil {
		return err
	}
	if err := s.repo.Delete(ctx, id, g.WorkspaceID, userID); err != nil {
		return notFound(fmt.Errorf("delete group %d: %w", id, err))
	}
	return nil
}

// AddResource puts the resource in the group, and returns the group. The
// owner and editors may. Adding it twice is fine: it is in the group once. A
// resource that does not exist and one of another workspace get the same
// 404 "Resource not found", so the client learns nothing about other
// workspaces.
func (s *Service) AddResource(ctx context.Context, userID, id, resourceID int64) (GroupResponse, error) {
	g, err := s.get(ctx, userID, id)
	if err != nil {
		return GroupResponse{}, err
	}
	changed, err := s.repo.AddResource(ctx, id, g.WorkspaceID, userID, resourceID)
	if errors.Is(err, ErrResourceNotFound) {
		return GroupResponse{}, response.NotFound("Resource not found")
	}
	if err != nil {
		return GroupResponse{}, notFound(fmt.Errorf("add resource %d to group %d: %w", resourceID, id, err))
	}
	return toResponse(changed), nil
}

// RemoveResource takes the resource out of the group, and returns the group.
// The owner and editors may. A resource that is not in the group is fine:
// the answer is the group as it is.
func (s *Service) RemoveResource(ctx context.Context, userID, id, resourceID int64) (GroupResponse, error) {
	g, err := s.get(ctx, userID, id)
	if err != nil {
		return GroupResponse{}, err
	}
	changed, err := s.repo.RemoveResource(ctx, id, g.WorkspaceID, userID, resourceID)
	if err != nil {
		return GroupResponse{}, notFound(fmt.Errorf("remove resource %d from group %d: %w", resourceID, id, err))
	}
	return toResponse(changed), nil
}

// get is the child-row check (see workspace.CheckRole) of every route with
// /:id, which all change the group: it finds the group with the user's role
// in its workspace, then checks that the role may edit. A group that does not
// exist, and one in a workspace the user is not in, are the same 404.
func (s *Service) get(ctx context.Context, userID, id int64) (db.GetGroupForUserRow, error) {
	g, err := s.repo.GetForUser(ctx, id, userID)
	if err != nil {
		return db.GetGroupForUserRow{}, notFound(fmt.Errorf("get group %d for user %d: %w", id, userID, err))
	}
	if err := workspace.CheckRole(workspace.Role(g.Role), workspace.PermEdit); err != nil {
		return db.GetGroupForUserRow{}, err
	}
	return g, nil
}

// notFound turns ErrNotFound into the 404 the client gets, and returns any
// other error as it is, for a 500.
func notFound(err error) error {
	if errors.Is(err, ErrNotFound) {
		return response.NotFound("Resource group not found")
	}
	return err
}

// cleanName trims the spaces around a group name and checks what is left.
func cleanName(name string) (string, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return "", response.BadRequest("Name cannot be empty")
	}
	if utf8.RuneCountInString(name) > maxNameLength {
		return "", response.BadRequest(fmt.Sprintf("Name must be at most %d characters", maxNameLength))
	}
	return name, nil
}
