package workspace

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/aytan04/studya/internal/db"
	"github.com/aytan04/studya/internal/response"
	"github.com/aytan04/studya/internal/storage"
)

// Repository is what the service needs from the database, so tests can pass a
// fake. A workspace the user is not in comes back as ErrNotMember; a write
// that finds nothing it may change, as ErrNotFound.
type Repository interface {
	MembershipReader
	CreateWithOwner(ctx context.Context, name string, ownerID int64) (db.Workspace, error)
	ListForUser(ctx context.Context, userID int64) ([]db.ListWorkspacesForUserRow, error)
	GetForUser(ctx context.Context, workspaceID, userID int64) (db.GetWorkspaceForUserRow, error)
	// GetCounts counts what the workspace holds, its chats only the user's
	// own: a chat is private.
	GetCounts(ctx context.Context, workspaceID, userID int64) (db.GetWorkspaceCountsRow, error)
	ListRecentActivity(ctx context.Context, workspaceID int64, limit int32) ([]db.ListRecentActivityRow, error)
	UpdateName(ctx context.Context, workspaceID, userID int64, name string) (db.Workspace, error)
	// Delete returns the storage key and the Gemini copy of each of the
	// deleted workspace's files.
	Delete(ctx context.Context, workspaceID, ownerID int64) ([]db.ListWorkspaceFileKeysRow, error)
}

// GeminiCopies deletes the Gemini copies of files whose rows are gone, in the
// background: resource.Processor does. It is an interface so that this
// package needs no import of package resource, which imports this one.
type GeminiCopies interface {
	DeleteCopies(ctx context.Context, names []string, args ...any)
}

// recentActivityLimit is how many of the newest things Overview lists.
const recentActivityLimit = 10

// maxNameLength is the longest name the workspaces table takes. Its CHECK
// counts characters, as utf8.RuneCountInString does, not bytes.
const maxNameLength = 100

// Service serves workspaces. Every method that touches one calls Require
// first; see Access.
type Service struct {
	repo   Repository
	access *Access
	files  storage.Storage // the uploaded files, which Delete deletes too
	copies GeminiCopies    // their Gemini copies, which Delete deletes too; nil: none
	logger *slog.Logger
}

func NewService(repo Repository, files storage.Storage, copies GeminiCopies, logger *slog.Logger) *Service {
	return &Service{repo: repo, access: NewAccess(repo), files: files, copies: copies, logger: logger}
}

// Create makes a workspace owned by the user, who is its first member. The
// handler answers 201 with it.
func (s *Service) Create(ctx context.Context, userID int64, name string) (WorkspaceResponse, error) {
	name, err := cleanName(name)
	if err != nil {
		return WorkspaceResponse{}, err
	}
	ws, err := s.repo.CreateWithOwner(ctx, name, userID)
	if err != nil {
		return WorkspaceResponse{}, notFound(fmt.Errorf("create workspace for user %d: %w", userID, err))
	}
	return toResponse(db.ListWorkspacesForUserRow{
		ID:          ws.ID,
		Name:        ws.Name,
		OwnerID:     ws.OwnerID,
		CreatedAt:   ws.CreatedAt,
		UpdatedAt:   ws.UpdatedAt,
		Role:        string(RoleOwner),
		MemberCount: 1,
	}), nil
}

// List returns the user's workspaces, most recently updated first. It needs
// no Require: the query only finds workspaces the user is a member of. With
// none, the list is empty, not nil, so it goes out as [], not null.
func (s *Service) List(ctx context.Context, userID int64) ([]WorkspaceResponse, error) {
	rows, err := s.repo.ListForUser(ctx, userID)
	if err != nil {
		return nil, notFound(fmt.Errorf("list workspaces of user %d: %w", userID, err))
	}
	list := make([]WorkspaceResponse, 0, len(rows))
	for _, r := range rows {
		list = append(list, toResponse(r))
	}
	return list, nil
}

// Overview returns what a workspace's page shows: the workspace, how much it
// holds (of the chats, only the user's own), and the newest
// recentActivityLimit things in it.
func (s *Service) Overview(ctx context.Context, userID, id int64) (OverviewResponse, error) {
	if _, err := s.access.Require(ctx, userID, id, PermView); err != nil {
		return OverviewResponse{}, err
	}
	ws, err := s.get(ctx, userID, id)
	if err != nil {
		return OverviewResponse{}, err
	}
	counts, err := s.repo.GetCounts(ctx, id, userID)
	if err != nil {
		return OverviewResponse{}, notFound(fmt.Errorf("count what workspace %d holds: %w", id, err))
	}
	activity, err := s.repo.ListRecentActivity(ctx, id, recentActivityLimit)
	if err != nil {
		return OverviewResponse{}, notFound(fmt.Errorf("list recent activity of workspace %d: %w", id, err))
	}
	return OverviewResponse{Workspace: ws, Counts: toCounts(counts), RecentActivity: toActivity(activity)}, nil
}

// Rename changes the workspace's name, trimmed of spaces, and returns the
// workspace as List does. Require comes before the name is checked, so an
// outsider learns nothing from a bad name either.
func (s *Service) Rename(ctx context.Context, userID, id int64, name string) (WorkspaceResponse, error) {
	if _, err := s.access.Require(ctx, userID, id, PermEdit); err != nil {
		return WorkspaceResponse{}, err
	}
	name, err := cleanName(name)
	if err != nil {
		return WorkspaceResponse{}, err
	}
	if _, err := s.repo.UpdateName(ctx, id, userID, name); err != nil {
		return WorkspaceResponse{}, notFound(fmt.Errorf("rename workspace %d: %w", id, err))
	}
	// Read it back: the row UpdateName returns has no role or member count.
	return s.get(ctx, userID, id)
}

// Delete deletes the workspace and, by ON DELETE CASCADE, everything in it,
// and then its uploaded files and their Gemini copies. Only its owner may.
//
// CASCADE deletes the resources' rows, not their files, and once the rows are
// gone nothing says where the files are: so the repository reads their keys
// in the transaction of the delete. The files go only after that commits,
// never before: if the delete fails, every file must still be there. A file
// that cannot be deleted then stays on the disk without a row, and a warning
// says so. The Gemini copies that have not expired yet are deleted in the
// background, so the answer does not wait for Gemini; one that cannot be
// deleted expires after 48 hours anyway.
func (s *Service) Delete(ctx context.Context, userID, id int64) error {
	if _, err := s.access.Require(ctx, userID, id, PermManage); err != nil {
		return err
	}
	files, err := s.repo.Delete(ctx, id, userID)
	if err != nil {
		return notFound(fmt.Errorf("delete workspace %d: %w", id, err))
	}
	var copies []string
	now := time.Now()
	for _, f := range files {
		// WithoutCancel: the client may have gone away by now, and the files
		// must go all the same.
		if err := s.files.Delete(context.WithoutCancel(ctx), f.FilePath); err != nil {
			s.logger.WarnContext(ctx, "the workspace is deleted, but one of its files is not",
				"workspace_id", id, "key", f.FilePath, "request_id", response.RequestIDFrom(ctx), "error", err)
		}
		if name, ok := liveCopy(f.GeminiFileName, f.GeminiExpiresAt, now); ok {
			copies = append(copies, name)
		}
	}
	if s.copies != nil {
		s.copies.DeleteCopies(ctx, copies, "workspace_id", id)
	}
	return nil
}

// liveCopy is the name of a file's Gemini copy, if it has one that has not
// expired yet: one worth deleting. (package resource has the same.)
func liveCopy(name *string, expiresAt *time.Time, now time.Time) (string, bool) {
	if name == nil || (expiresAt != nil && !expiresAt.After(now)) {
		return "", false
	}
	return *name, true
}

// get reads the workspace as the user sees it. Require has let them in by
// now, so ErrNotMember here means the workspace was deleted, or they were
// removed from it, in the meantime: 404 then too.
func (s *Service) get(ctx context.Context, userID, id int64) (WorkspaceResponse, error) {
	row, err := s.repo.GetForUser(ctx, id, userID)
	if err != nil {
		return WorkspaceResponse{}, notFound(fmt.Errorf("get workspace %d for user %d: %w", id, userID, err))
	}
	// The conversion compiles only while both queries return the same columns.
	return toResponse(db.ListWorkspacesForUserRow(row)), nil
}

// cleanName trims the spaces around a workspace name and checks what is left.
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
