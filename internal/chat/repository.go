package chat

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/aytan04/studya/internal/database"
	"github.com/aytan04/studya/internal/db"
	"github.com/aytan04/studya/internal/workbench"
)

// The repository's errors. The service turns each into the answer the client
// gets.
var (
	// ErrNotFound: there is no such chat, or it is someone else's, or the
	// user is not in its workspace, or a write found none it may change.
	// All look the same.
	ErrNotFound = errors.New("chat not found")
	// ErrLimitReached: the user has maxChats chats in the workbench already.
	ErrLimitReached = errors.New("the user has the most chats they may have in the workbench")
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

// GetWorkbenchForUser gives workbench.ErrNotFound when there is no such
// workbench, or the user is not in its workspace.
func (r queriesRepository) GetWorkbenchForUser(ctx context.Context, workbenchID, userID int64) (db.GetWorkbenchForUserRow, error) {
	w, err := r.q.GetWorkbenchForUser(ctx, db.GetWorkbenchForUserParams{ID: workbenchID, UserID: userID})
	return w, noRowsAs(err, workbench.ErrNotFound)
}

// Create makes the user's chat in the workbench in one transaction, so the
// limit of maxChats holds even for two requests at the same time:
//
//  1. LockMemberForChat finds the user's member row in the workbench's
//     workspace, and locks it: the membership rule again, in SQL. No row:
//     the workbench was deleted, or the user left, since the service
//     checked, so workbench.ErrNotFound. A second Create of the same user
//     waits here until this one ends; other users do not wait.
//  2. CountChats: maxChats already is ErrLimitReached.
//  3. CreateChat inserts it.
func (r queriesRepository) Create(ctx context.Context, workbenchID, userID int64, title string) (db.Chat, error) {
	var chat db.Chat
	err := database.WithTx(ctx, r.conn, func(q *db.Queries) error {
		_, err := q.LockMemberForChat(ctx, db.LockMemberForChatParams{WorkbenchID: workbenchID, UserID: userID})
		if errors.Is(err, pgx.ErrNoRows) {
			return workbench.ErrNotFound
		}
		if err != nil {
			return fmt.Errorf("lock the member row: %w", err)
		}
		n, err := q.CountChats(ctx, db.CountChatsParams{WorkbenchID: workbenchID, UserID: userID})
		if err != nil {
			return fmt.Errorf("count the chats: %w", err)
		}
		if n >= maxChats {
			return ErrLimitReached
		}
		chat, err = q.CreateChat(ctx, db.CreateChatParams{WorkbenchID: workbenchID, UserID: userID, Title: title})
		if err != nil {
			return fmt.Errorf("insert the chat: %w", err)
		}
		return nil
	})
	if err != nil {
		return db.Chat{}, err
	}
	return chat, nil
}

func (r queriesRepository) List(ctx context.Context, workbenchID, userID int64) ([]db.ListChatsRow, error) {
	return r.q.ListChats(ctx, db.ListChatsParams{WorkbenchID: workbenchID, UserID: userID})
}

// GetForUser gives ErrNotFound when there is no such chat, or it is someone
// else's, or the user is not in its workspace.
func (r queriesRepository) GetForUser(ctx context.Context, id, userID int64) (db.GetChatForUserRow, error) {
	row, err := r.q.GetChatForUser(ctx, db.GetChatForUserParams{ID: id, UserID: userID})
	return row, noRowsAs(err, ErrNotFound)
}

// Messages gives the newest messages of the chat with an id below before,
// newest first. limit is small: the request's binding allows at most 100,
// and the service asks for one more.
func (r queriesRepository) Messages(ctx context.Context, chatID, before int64, limit int) ([]db.Message, error) {
	return r.q.ListMessages(ctx, db.ListMessagesParams{
		ChatID: chatID,
		Before: before,
		Limit:  int32(limit), //nolint:gosec // G115: at most 101 (MessagesQuery, and one more)
	})
}

// MarkInterrupted marks the answers that were still 'streaming' and are
// older than olderThan as failed, "interrupted", and returns how many.
func (r queriesRepository) MarkInterrupted(ctx context.Context, olderThan time.Duration) (int64, error) {
	seconds := int32(olderThan / time.Second) //nolint:gosec // G115: minutes, never near 2^31 seconds
	return r.q.MarkInterruptedMessages(ctx, seconds)
}

func (r queriesRepository) Delete(ctx context.Context, id, userID int64) error {
	n, err := r.q.DeleteChat(ctx, db.DeleteChatParams{ID: id, UserID: userID})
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
