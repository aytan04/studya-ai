// Package chat serves the chats of a workbench: a user's talks with the AI
// about the workbench's files. Any member of the workspace may chat, but a
// chat is private: only the user who made it may list it, read it or delete
// it. The workspace's owner and editors may not either.
//
// Create and List name a workbench, and use the child-row pattern on it (see
// workspace.CheckRole): one query finds the workbench and the caller's role
// together, so a workbench that does not exist and one in another workspace
// get the same 404 "Workbench not found". The routes with /:id name a chat
// by its own id, and use the pattern too, with one more rule in the same
// query: the chat must be the caller's own. So a chat that does not exist,
// someone else's chat (even for the owner of its workspace), and the
// caller's own chat in a workspace they have left all get the same 404
// "Chat not found".
//
// The messages come over the WebSocket: these routes only read them.
package chat

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/aytan04/studya/internal/db"
	"github.com/aytan04/studya/internal/resource"
	"github.com/aytan04/studya/internal/response"
	"github.com/aytan04/studya/internal/workbench"
	"github.com/aytan04/studya/internal/workspace"
)

// Repository is what the service needs from the database, so tests can pass
// a fake. A chat it cannot find, or the user may not reach, comes back as
// ErrNotFound; such a workbench as workbench.ErrNotFound.
type Repository interface {
	// GetWorkbenchForUser finds the workbench with the user's role in its
	// workspace.
	GetWorkbenchForUser(ctx context.Context, workbenchID, userID int64) (db.GetWorkbenchForUserRow, error)
	// Create makes the user's chat in the workbench, in one transaction that
	// keeps the limit of maxChats: ErrLimitReached when the user has that
	// many there already, workbench.ErrNotFound when the workbench is gone,
	// or the user left its workspace, since the service checked.
	Create(ctx context.Context, workbenchID, userID int64, title string) (db.Chat, error)
	// List returns the user's own chats in the workbench, most recently
	// updated first, each with its number of messages.
	List(ctx context.Context, workbenchID, userID int64) ([]db.ListChatsRow, error)
	// GetForUser finds the user's own chat, with the user's role in its
	// workspace.
	GetForUser(ctx context.Context, id, userID int64) (db.GetChatForUserRow, error)
	// Messages returns the newest messages of the chat with an id below
	// before, at most limit of them, newest first.
	Messages(ctx context.Context, chatID, before int64, limit int) ([]db.Message, error)
	// Delete deletes the user's own chat, with its messages.
	Delete(ctx context.Context, id, userID int64) error
	// MarkInterrupted marks the AI answers that are still 'streaming' and
	// older than olderThan as failed, "interrupted", and returns how many.
	MarkInterrupted(ctx context.Context, olderThan time.Duration) (int64, error)

	// What the tutor needs besides (see tutor.go).

	// ListWorkbenchFiles gives the resources linked to the workbench, lowest
	// id first.
	ListWorkbenchFiles(ctx context.Context, workbenchID int64) ([]resource.Resource, error)
	// AddMessage adds a message to the user's own chat, and marks the chat
	// as just used: ErrNotFound when there is no such chat for the user.
	AddMessage(ctx context.Context, chatID, userID int64, role, content, status string) (db.Message, error)
	// FindQuestion finds the user's question in the chat:
	// ErrMessageNotFound when there is none with that id.
	FindQuestion(ctx context.Context, chatID, messageID int64) (db.Message, error)
	// EditMessage changes the user's question, and deletes every message
	// after it, in one transaction: ErrMessageNotFound when there is no
	// such question of the user.
	EditMessage(ctx context.Context, chatID, messageID, userID int64, content string) (db.Message, error)
	// CompleteAnswer saves a 'streaming' answer as complete, and names its
	// chat with title while it has the default one; true when it did.
	// ErrNotFound when the answer is not 'streaming', or not the user's.
	CompleteAnswer(ctx context.Context, answerID, userID int64, content, title string) (db.Message, bool, error)
	// FailAnswer saves a 'streaming' answer as failed or stopped, with its
	// error code. ErrNotFound as for CompleteAnswer.
	FailAnswer(ctx context.Context, answerID, userID int64, content, status string, errorCode *string) (db.Message, error)
}

const (
	// maxChats is how many chats one user may have in one workbench.
	maxChats = 100
	// defaultTitle is the title of a chat made without one, as the column's
	// default is.
	defaultTitle = "New chat"
	// defaultPageSize is how many messages GET /chat/:id sends when the
	// request names no limit.
	defaultPageSize = 50
	// interruptedAfter is how old an AI answer that is still 'streaming'
	// must be before the sweep takes it for interrupted. The tutor writes an
	// answer within answerBudget (110 seconds: the wait for a free AI place,
	// and the stream) and saves it within saveTimeout (see tutor.go): an
	// older one is no longer being written by any server.
	interruptedAfter = 2 * time.Minute
)

// Service serves chats. Every method checks access first.
type Service struct {
	repo Repository
}

func NewService(repo Repository) *Service {
	return &Service{repo: repo}
}

// Create makes a chat of the user in the workbench, and returns it, without
// messages. Any member of the workbench's workspace may. The title is
// trimmed of spaces; empty, it is defaultTitle. A user may have maxChats
// chats in one workbench: one more is 409.
func (s *Service) Create(ctx context.Context, userID int64, req CreateRequest) (ChatResponse, error) {
	if _, err := s.findWorkbench(ctx, userID, req.WorkbenchID); err != nil {
		return ChatResponse{}, err
	}
	title := strings.TrimSpace(req.Title)
	if title == "" {
		title = defaultTitle
	}
	chat, err := s.repo.Create(ctx, req.WorkbenchID, userID, title)
	switch {
	case errors.Is(err, ErrLimitReached):
		return ChatResponse{}, response.Conflict(fmt.Sprintf("You can have at most %d chats in a workbench. Delete some first.", maxChats))
	case errors.Is(err, workbench.ErrNotFound):
		return ChatResponse{}, response.NotFound("Workbench not found")
	case err != nil:
		return ChatResponse{}, fmt.Errorf("create a chat in workbench %d: %w", req.WorkbenchID, err)
	}
	return chatOf(chat), nil
}

// List returns the user's own chats in the workbench, most recently updated
// first: never anyone else's. Any member may list theirs. With none, the
// list is empty, not nil, so it goes out as [].
func (s *Service) List(ctx context.Context, userID, workbenchID int64) ([]ChatResponse, error) {
	if _, err := s.findWorkbench(ctx, userID, workbenchID); err != nil {
		return nil, err
	}
	rows, err := s.repo.List(ctx, workbenchID, userID)
	if err != nil {
		return nil, fmt.Errorf("list the chats of user %d in workbench %d: %w", userID, workbenchID, err)
	}
	return chatsOf(rows), nil
}

// Get returns the user's own chat with a page of its messages, oldest
// first: the newest q.Limit (defaultPageSize when it is 0) of those older
// than q.Before (of all of them when it is 0). HasMore tells whether older
// ones are left.
func (s *Service) Get(ctx context.Context, userID, id int64, q MessagesQuery) (ChatDetail, error) {
	chat, err := s.get(ctx, userID, id)
	if err != nil {
		return ChatDetail{}, err
	}
	limit := q.Limit
	if limit == 0 {
		limit = defaultPageSize
	}
	before := q.Before
	if before == 0 {
		before = math.MaxInt64 // below it: every message
	}
	// One more than the page holds: if it comes, older messages are left.
	page, err := s.repo.Messages(ctx, id, before, limit+1)
	if err != nil {
		return ChatDetail{}, fmt.Errorf("list the messages of chat %d: %w", id, err)
	}
	hasMore := len(page) > limit
	if hasMore {
		page = page[:limit]
	}
	slices.Reverse(page) // the query gives the newest first
	return detailOf(chat, page, hasMore), nil
}

// Delete deletes the user's own chat, and with it its messages.
func (s *Service) Delete(ctx context.Context, userID, id int64) error {
	if _, err := s.get(ctx, userID, id); err != nil {
		return err
	}
	if err := s.repo.Delete(ctx, id, userID); err != nil {
		return notFound(fmt.Errorf("delete chat %d: %w", id, err))
	}
	return nil
}

// SweepInterrupted marks the AI answers that the last server left half
// written, when it crashed or was killed: 'failed', with error_code
// "interrupted". main calls it at startup. It runs at once, and once more
// after interruptedAfter in a goroutine of its own, unless ctx ends first:
// the first run leaves younger answers alone, because the old server of a
// deploy may still be writing them, and the second run catches those of
// them that never ended. A failure is only logged: the server works
// without it.
func (s *Service) SweepInterrupted(ctx context.Context, logger *slog.Logger) {
	s.sweepInterrupted(ctx, logger, interruptedAfter)
}

// sweepInterrupted is SweepInterrupted with its age; tests make it short.
func (s *Service) sweepInterrupted(ctx context.Context, logger *slog.Logger, olderThan time.Duration) {
	s.markInterrupted(ctx, logger, olderThan)
	go func() {
		t := time.NewTimer(olderThan)
		defer t.Stop()
		select {
		case <-t.C:
			s.markInterrupted(ctx, logger, olderThan)
		case <-ctx.Done():
		}
	}()
}

// markInterrupted runs the sweep's query once, and logs what it did.
func (s *Service) markInterrupted(ctx context.Context, logger *slog.Logger, olderThan time.Duration) {
	n, err := s.repo.MarkInterrupted(ctx, olderThan)
	switch {
	case err != nil && ctx.Err() == nil:
		logger.ErrorContext(ctx, "could not mark the interrupted AI answers", "error", err)
	case n > 0:
		logger.InfoContext(ctx, "marked the interrupted AI answers as failed", "count", n)
	}
}

// findWorkbench is the child-row check on a workbench (see
// workspace.CheckRole): it finds the workbench with the user's role in its
// workspace, then checks that the role may chat (PermView: any member). A
// workbench that does not exist, and one in a workspace the user is not
// in, are the same 404.
func (s *Service) findWorkbench(ctx context.Context, userID, workbenchID int64) (db.GetWorkbenchForUserRow, error) {
	w, err := s.repo.GetWorkbenchForUser(ctx, workbenchID, userID)
	if errors.Is(err, workbench.ErrNotFound) {
		return db.GetWorkbenchForUserRow{}, response.NotFound("Workbench not found")
	}
	if err != nil {
		return db.GetWorkbenchForUserRow{}, fmt.Errorf("get workbench %d for user %d: %w", workbenchID, userID, err)
	}
	if err := workspace.CheckRole(workspace.Role(w.Role), workspace.PermView); err != nil {
		return db.GetWorkbenchForUserRow{}, err
	}
	return w, nil
}

// get is the child-row check on a chat (see findChat).
func (s *Service) get(ctx context.Context, userID, id int64) (db.GetChatForUserRow, error) {
	return findChat(ctx, s.repo, userID, id)
}

// findChat is the child-row check on a chat, for the routes and for the
// tutor: it finds the user's own chat with the user's role in its
// workspace, then checks that the role may chat. A chat that does not
// exist, someone else's, and one in a workspace the user is not in, are the
// same 404 "Chat not found".
func findChat(ctx context.Context, repo Repository, userID, id int64) (db.GetChatForUserRow, error) {
	c, err := repo.GetForUser(ctx, id, userID)
	if err != nil {
		return db.GetChatForUserRow{}, notFound(fmt.Errorf("get chat %d for user %d: %w", id, userID, err))
	}
	if err := workspace.CheckRole(workspace.Role(c.Role), workspace.PermView); err != nil {
		return db.GetChatForUserRow{}, err
	}
	return c, nil
}

// notFound turns ErrNotFound into the 404 the client gets, and returns any
// other error as it is, for a 500.
func notFound(err error) error {
	if errors.Is(err, ErrNotFound) {
		return response.NotFound("Chat not found")
	}
	return err
}
