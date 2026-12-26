// Package workbench serves the workbenches of a workspace: the places where
// its members study one topic, with the resources (uploaded files) linked to
// each.
//
// Create and List name a workspace, and check access with Access.Require.
// The other routes name a workbench by its own id, and use the child-row
// pattern (see workspace.CheckRole): one query finds the workbench and the
// caller's role together, so a workbench that does not exist and one in
// another workspace get the same 404 "Workbench not found".
package workbench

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
// fake. A workbench it cannot find, or the user may not reach, comes back as
// ErrNotFound; a membership as workspace.ErrNotMember.
type Repository interface {
	workspace.MembershipReader
	Create(ctx context.Context, workspaceID, userID int64, name string) (db.Workbench, error)
	List(ctx context.Context, workspaceID int64) ([]db.ListWorkbenchesRow, error)
	GetForUser(ctx context.Context, id, userID int64) (db.GetWorkbenchForUserRow, error)
	Rename(ctx context.Context, id, workspaceID, userID int64, name string) (db.ListWorkbenchesRow, error)
	Delete(ctx context.Context, id, workspaceID, userID int64) error
	ListResources(ctx context.Context, id int64) ([]db.ListWorkbenchResourcesRow, error)
	SetResources(ctx context.Context, id, workspaceID, userID int64, resourceIDs []int64) ([]db.ListWorkbenchResourcesRow, error)
}

// maxResources is how many resources one workbench may have linked. The AI
// gets them all at once, and Gemini's context has limits.
const maxResources = 50

// maxNameLength is the longest name the workbenches table takes. Its CHECK
// counts characters, as utf8.RuneCountInString does, not bytes.
const maxNameLength = 100

// Service serves workbenches. Every method checks access first.
type Service struct {
	repo   Repository
	access *workspace.Access
}

func NewService(repo Repository) *Service {
	return &Service{repo: repo, access: workspace.NewAccess(repo)}
}

// Create makes a workbench in the workspace, with the user as its creator.
// The owner and editors may. Require comes before the name is checked, so an
// outsider learns nothing from a bad name either.
func (s *Service) Create(ctx context.Context, userID, workspaceID int64, name string) (WorkbenchResponse, error) {
	if _, err := s.access.Require(ctx, userID, workspaceID, workspace.PermEdit); err != nil {
		return WorkbenchResponse{}, err
	}
	name, err := cleanName(name)
	if err != nil {
		return WorkbenchResponse{}, err
	}
	w, err := s.repo.Create(ctx, workspaceID, userID, name)
	if err != nil {
		return WorkbenchResponse{}, fmt.Errorf("create a workbench in workspace %d: %w", workspaceID, err)
	}
	return toResponse(db.ListWorkbenchesRow{
		ID:          w.ID,
		WorkspaceID: w.WorkspaceID,
		Name:        w.Name,
		CreatedByID: w.CreatedByID,
		CreatedAt:   w.CreatedAt,
		UpdatedAt:   w.UpdatedAt,
	}), nil
}

// List returns the workbenches of the workspace, most recently updated first.
// Any member may see them. With none, the list is empty, not nil, so it goes
// out as [], not null.
func (s *Service) List(ctx context.Context, userID, workspaceID int64) ([]WorkbenchResponse, error) {
	if _, err := s.access.Require(ctx, userID, workspaceID, workspace.PermView); err != nil {
		return nil, err
	}
	rows, err := s.repo.List(ctx, workspaceID)
	if err != nil {
		return nil, fmt.Errorf("list the workbenches of workspace %d: %w", workspaceID, err)
	}
	list := make([]WorkbenchResponse, 0, len(rows))
	for _, w := range rows {
		list = append(list, toResponse(w))
	}
	return list, nil
}

// Rename changes the workbench's name, trimmed of spaces. The owner and
// editors may.
func (s *Service) Rename(ctx context.Context, userID, id int64, name string) (WorkbenchResponse, error) {
	w, err := s.get(ctx, userID, id, workspace.PermEdit)
	if err != nil {
		return WorkbenchResponse{}, err
	}
	name, err = cleanName(name)
	if err != nil {
		return WorkbenchResponse{}, err
	}
	renamed, err := s.repo.Rename(ctx, id, w.WorkspaceID, userID, name)
	if err != nil {
		return WorkbenchResponse{}, notFound(fmt.Errorf("rename workbench %d: %w", id, err))
	}
	return toResponse(renamed), nil
}

// Delete deletes the workbench. The owner and editors may.
//
// Deleting a workbench also deletes (ON DELETE CASCADE) its questions and its
// chats, every member's. Quizzes lose those questions; past quiz attempts
// keep their answers to them, each with a copy of its question. The resources
// themselves stay: only their links to this workbench go.
func (s *Service) Delete(ctx context.Context, userID, id int64) error {
	w, err := s.get(ctx, userID, id, workspace.PermEdit)
	if err != nil {
		return err
	}
	if err := s.repo.Delete(ctx, id, w.WorkspaceID, userID); err != nil {
		return notFound(fmt.Errorf("delete workbench %d: %w", id, err))
	}
	return nil
}

// ListResources returns the resources linked to the workbench, by name. Any
// member may see them.
func (s *Service) ListResources(ctx context.Context, userID, id int64) ([]ResourceSummary, error) {
	if _, err := s.get(ctx, userID, id, workspace.PermView); err != nil {
		return nil, err
	}
	rows, err := s.repo.ListResources(ctx, id)
	if err != nil {
		return nil, fmt.Errorf("list the resources of workbench %d: %w", id, err)
	}
	return toSummaries(rows), nil
}

// SetResources makes resourceIDs the whole list of resources linked to the
// workbench, and returns the new list. The owner and editors may. Repeated ids
// count once. An empty list unlinks everything. The change is one
// transaction (see queriesRepository.SetResources): when an id is wrong,
// nothing changes and the old list stays.
func (s *Service) SetResources(ctx context.Context, userID, id int64, resourceIDs []int64) ([]ResourceSummary, error) {
	w, err := s.get(ctx, userID, id, workspace.PermEdit)
	if err != nil {
		return nil, err
	}
	ids := uniqueIDs(resourceIDs)
	if len(ids) > maxResources {
		return nil, response.BadRequest(fmt.Sprintf("A workbench can have at most %d resources", maxResources))
	}
	rows, err := s.repo.SetResources(ctx, id, w.WorkspaceID, userID, ids)
	if errors.Is(err, ErrInvalidResources) {
		// The same answer for an id that does not exist and one of another
		// workspace: the client must not learn which ids exist elsewhere.
		return nil, response.BadRequest("Some resources do not exist in this workspace")
	}
	if err != nil {
		return nil, notFound(fmt.Errorf("set the resources of workbench %d: %w", id, err))
	}
	return toSummaries(rows), nil
}

// get is the child-row check (see workspace.CheckRole): it finds the
// workbench with the user's role in its workspace, then checks that the role
// may do p. A workbench that does not exist, and one in a workspace the user
// is not in, are the same 404.
func (s *Service) get(ctx context.Context, userID, id int64, p workspace.Permission) (db.GetWorkbenchForUserRow, error) {
	w, err := s.repo.GetForUser(ctx, id, userID)
	if err != nil {
		return db.GetWorkbenchForUserRow{}, notFound(fmt.Errorf("get workbench %d for user %d: %w", id, userID, err))
	}
	if err := workspace.CheckRole(workspace.Role(w.Role), p); err != nil {
		return db.GetWorkbenchForUserRow{}, err
	}
	return w, nil
}

// notFound turns ErrNotFound into the 404 the client gets, and returns any
// other error as it is, for a 500.
func notFound(err error) error {
	if errors.Is(err, ErrNotFound) {
		return response.NotFound("Workbench not found")
	}
	return err
}

// cleanName trims the spaces around a workbench name and checks what is left.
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

// uniqueIDs returns ids without repeats, each in the place it first came.
func uniqueIDs(ids []int64) []int64 {
	seen := make(map[int64]bool, len(ids))
	unique := make([]int64, 0, len(ids))
	for _, id := range ids {
		if !seen[id] {
			seen[id] = true
			unique = append(unique, id)
		}
	}
	return unique
}
