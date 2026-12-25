// Package resource serves the files that users upload to a workspace, its
// resources: upload, list and delete. Each file goes to a storage.Storage,
// and its row to the resources table.
//
// Upload and List name a workspace, and check access with Access.Require.
// Delete names a resource by its own id, and uses the child-row pattern (see
// workspace.CheckRole): one query finds the resource and the caller's role
// together, so a resource that does not exist and one in another workspace
// get the same 404 "Resource not found".
package resource

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"time"

	"github.com/aytan04/studya/internal/ai"
	"github.com/aytan04/studya/internal/db"
	"github.com/aytan04/studya/internal/response"
	"github.com/aytan04/studya/internal/storage"
	"github.com/aytan04/studya/internal/workspace"
)

// Repository is what the service needs from the database, so tests can pass a
// fake. A resource it cannot find, or the user may not reach, comes back as
// ErrNotFound; a membership as workspace.ErrNotMember.
type Repository interface {
	workspace.MembershipReader
	Count(ctx context.Context, workspaceID int64) (int64, error)
	Create(ctx context.Context, p db.CreateResourceParams) (db.ListResourcesRow, error)
	List(ctx context.Context, workspaceID int64) ([]db.ListResourcesRow, error)
	GetForUser(ctx context.Context, id, userID int64) (db.GetResourceForUserRow, error)
	GetContentForUser(ctx context.Context, id, userID int64) (db.GetResourceContentForUserRow, error)
	// Delete returns the deleted file's storage key and Gemini copy.
	Delete(ctx context.Context, id, workspaceID, userID int64) (db.DeleteResourceRow, error)
}

// maxResources is how many files one workspace may hold.
const maxResources = 200

// Service serves resources. Every method checks access first, except
// EnsureGeminiFile, whose caller has checked it.
type Service struct {
	repo     Repository
	files    storage.Storage
	proc     *Processor // the work in the background; nil (in tests): none
	access   *workspace.Access
	logger   *slog.Logger
	maxBytes int64 // the most one file may hold: config.MaxUploadBytes
}

// NewService returns the service. proc does the work on each new resource in
// the background, and keeps the Gemini copies; with a nil proc there is no
// such work.
func NewService(repo Repository, files storage.Storage, proc *Processor, logger *slog.Logger, maxBytes int64) *Service {
	return &Service{repo: repo, files: files, proc: proc, access: workspace.NewAccess(repo), logger: logger, maxBytes: maxBytes}
}

// Upload saves the file r holds, called originalName by the client, in the
// workspace, and returns its new resource. The owner and editors may.
//
// The steps, in order:
//
//  1. Require, before anything about the file is looked at: an outsider
//     learns nothing from a bad file either.
//  2. The type, from the name's extension and the file's first bytes (see
//     detectType). A bufio.Reader peeks at them, then gives them again with
//     the rest, so nothing is read twice.
//  3. The workspace's limit of maxResources files, before the file is
//     written. Create checks it again, in the transaction of the insert.
//  4. The file goes to the storage under a key the server makes; a text file
//     is checked to be UTF-8 on the way.
//  5. The row, with the key in file_path. If the insert fails, the file is
//     deleted again: no file may stay on the disk without its row.
//  6. The processor is asked to work on the new resource (its text and its
//     Gemini copy), in the background: the answer does not wait for it.
func (s *Service) Upload(ctx context.Context, userID, workspaceID int64, originalName string, r io.Reader) (ResourceResponse, error) {
	if _, err := s.access.Require(ctx, userID, workspaceID, workspace.PermEdit); err != nil {
		return ResourceResponse{}, err
	}

	name := cleanName(originalName)
	br := bufio.NewReaderSize(r, sniffLen)
	head, err := br.Peek(sniffLen)
	// A file shorter than sniffLen gives io.EOF here: all of it is in head.
	if err != nil && !errors.Is(err, io.EOF) {
		return ResourceResponse{}, fmt.Errorf("read the start of the upload: %w", err)
	}
	ext, ft, err := detectType(name, head)
	if err != nil {
		return ResourceResponse{}, err
	}

	n, err := s.repo.Count(ctx, workspaceID)
	if err != nil {
		return ResourceResponse{}, fmt.Errorf("count the files of workspace %d: %w", workspaceID, err)
	}
	if n >= maxResources {
		return ResourceResponse{}, limitReached()
	}

	key := storage.NewKey(workspaceID, ext)
	var body io.Reader = br
	if ft.text {
		body = &utf8Reader{r: br}
	}
	size, err := s.files.Save(ctx, key, body, s.maxBytes)
	if err != nil {
		return ResourceResponse{}, s.saveError(err)
	}

	row, err := s.repo.Create(ctx, db.CreateResourceParams{
		WorkspaceID:      workspaceID,
		UploadedByID:     userID,
		OriginalName:     displayName(name, ext),
		FilePath:         key,
		MimeType:         ft.mimeType,
		SizeBytes:        size,
		ExtractionStatus: ft.status,
	})
	if err != nil {
		s.removeFile(ctx, key, "the upload's row could not be inserted", "workspace_id", workspaceID)
		return ResourceResponse{}, createError(workspaceID, err)
	}
	if s.proc != nil {
		s.proc.Enqueue(row.ID)
	}
	return toResponse(row), nil
}

// List returns the files of the workspace, newest first. Any member may see
// them. With none, the list is empty, not nil, so it goes out as [], not null.
func (s *Service) List(ctx context.Context, userID, workspaceID int64) ([]ResourceResponse, error) {
	if _, err := s.access.Require(ctx, userID, workspaceID, workspace.PermView); err != nil {
		return nil, err
	}
	rows, err := s.repo.List(ctx, workspaceID)
	if err != nil {
		return nil, fmt.Errorf("list the files of workspace %d: %w", workspaceID, err)
	}
	return toResponses(rows), nil
}

// Content returns what GET /resources/:id/content shows: how the extraction
// of the resource's text went, its HTML, and whether the AI features can use
// it. Every member of its workspace may see it. It uses the child-row
// pattern: one query finds the resource and the user's role together, so a
// resource that does not exist and one in another workspace get the same 404
// "Resource not found".
func (s *Service) Content(ctx context.Context, userID, id int64) (ContentResponse, error) {
	row, err := s.repo.GetContentForUser(ctx, id, userID)
	if err != nil {
		return ContentResponse{}, notFound(fmt.Errorf("get the content of resource %d for user %d: %w", id, userID, err))
	}
	if err := workspace.CheckRole(workspace.Role(row.Role), workspace.PermView); err != nil {
		return ContentResponse{}, err
	}
	return toContentResponse(row), nil
}

// Delete deletes the resource: its row first, then its file, then its Gemini
// copy. The owner and editors may. Its links to workbenches and groups go
// with the row (ON DELETE CASCADE).
//
// The row goes first, in one query that also gives the file's key and the
// Gemini copy. If the file then cannot be deleted, a warning with the
// resource's id is logged, and the delete still succeeds: a file left on the
// disk without a row is better than a row that points to no file. The
// Gemini copy, if it has not expired yet, is deleted in the background, so
// the answer does not wait for Gemini; if that fails, Gemini deletes it
// after 48 hours anyway.
func (s *Service) Delete(ctx context.Context, userID, id int64) error {
	r, err := s.repo.GetForUser(ctx, id, userID)
	if err != nil {
		return notFound(fmt.Errorf("get resource %d for user %d: %w", id, userID, err))
	}
	if err := workspace.CheckRole(workspace.Role(r.Role), workspace.PermEdit); err != nil {
		return err
	}
	row, err := s.repo.Delete(ctx, id, r.WorkspaceID, userID)
	if err != nil {
		return notFound(fmt.Errorf("delete resource %d: %w", id, err))
	}
	s.removeFile(ctx, row.FilePath, "the resource is deleted, but its file is not", "resource_id", id)
	if name, ok := liveCopy(row.GeminiFileName, row.GeminiExpiresAt, time.Now()); ok && s.proc != nil {
		s.proc.DeleteCopies(ctx, []string{name}, "resource_id", id)
	}
	return nil
}

// EnsureGeminiFile returns a Gemini copy of the resource's file that lasts at
// least an hour more: the copy it has, or a new one, uploaded from the
// storage. The features that ask Gemini about a resource (questions on day
// 12, chat on day 18) call it before each prompt, after they have checked
// that the user may see the resource. It returns ai.ErrNotConfigured without
// a key, ErrNotFound for a resource that is gone, ErrRefused for one whose
// copy failed a moment ago for good (Gemini refused the file), and otherwise
// the errors of package ai: the caller's service maps them.
func (s *Service) EnsureGeminiFile(ctx context.Context, res Resource) (ai.FileRef, error) {
	if s.proc == nil {
		return ai.FileRef{}, ai.ErrNotConfigured
	}
	return s.proc.EnsureGeminiFile(ctx, res)
}

// removeFile deletes the file under key, after its row is gone, or when its
// row could not be made. A file that cannot be deleted stays on the disk
// without a row: a warning says which, and why. It uses
// context.WithoutCancel: the client may have gone away by now, and the file
// must go all the same.
func (s *Service) removeFile(ctx context.Context, key, warning string, args ...any) {
	if err := s.files.Delete(context.WithoutCancel(ctx), key); err != nil {
		args = append(args, "key", key, "request_id", response.RequestIDFrom(ctx), "error", err)
		s.logger.WarnContext(ctx, warning, args...)
	}
}

// saveError is the answer to a Save that failed. The file was too large, or a
// text file was not UTF-8: the client's mistakes. The client's connection
// broke: handler.go has made that a 400 already. Anything else is our disk's
// trouble, and a 500.
func (s *Service) saveError(err error) error {
	switch {
	case errors.Is(err, storage.ErrTooLarge):
		return response.New(http.StatusRequestEntityTooLarge, fmt.Sprintf("File is too large (max %d MB)", s.maxBytes/(1024*1024)))
	case errors.Is(err, errNotUTF8):
		return unsupportedType()
	}
	return fmt.Errorf("save the upload: %w", err)
}

// createError is the answer to a Create that failed: the limit, reached by an
// upload at the same moment; the workspace, deleted in the meantime, or the
// user's role taken away; or the database's trouble, a 500.
func createError(workspaceID int64, err error) error {
	switch {
	case errors.Is(err, ErrLimitReached):
		return limitReached()
	case errors.Is(err, workspace.ErrNotFound):
		return response.NotFound("Workspace not found")
	}
	return fmt.Errorf("insert a resource in workspace %d: %w", workspaceID, err)
}

// limitReached is the answer to an upload to a workspace that is full.
func limitReached() error {
	return response.Conflict(fmt.Sprintf("This workspace has reached the limit of %d files", maxResources))
}

// notFound turns ErrNotFound into the 404 the client gets, and returns any
// other error as it is, for a 500.
func notFound(err error) error {
	if errors.Is(err, ErrNotFound) {
		return response.NotFound("Resource not found")
	}
	return err
}
