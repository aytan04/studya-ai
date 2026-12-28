package chat

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/aytan04/studya/internal/database"
	"github.com/aytan04/studya/internal/db"
	"github.com/aytan04/studya/internal/resource"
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
	// ErrMessageNotFound: the chat has no question of the user with that id:
	// it is an answer of the AI, a message of another chat, or gone.
	ErrMessageNotFound = errors.New("message not found")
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

// ListWorkbenchFiles gives the resources linked to the workbench, lowest id
// first, with what the AI needs of each (see resource.Resource).
func (r queriesRepository) ListWorkbenchFiles(ctx context.Context, workbenchID int64) ([]resource.Resource, error) {
	rows, err := r.q.ListWorkbenchFilesForAI(ctx, workbenchID)
	if err != nil {
		return nil, err
	}
	files := make([]resource.Resource, 0, len(rows))
	for _, row := range rows {
		// The conversion compiles only while the query returns the columns of
		// GetResourceForProcessing.
		files = append(files, resource.Resource(row))
	}
	return files, nil
}

// AddMessage adds a message to the user's own chat, and marks the chat as
// just used. ErrNotFound: there is no such chat for the user any more.
func (r queriesRepository) AddMessage(ctx context.Context, chatID, userID int64, role, content, status string) (db.Message, error) {
	m, err := r.q.AddMessage(ctx, db.AddMessageParams{ChatID: chatID, UserID: userID, Role: role, Content: content, Status: status})
	return m, noRowsAs(err, ErrNotFound)
}

// FindQuestion finds the user's question messageID in the chat.
// ErrMessageNotFound: the chat has no such question.
func (r queriesRepository) FindQuestion(ctx context.Context, chatID, messageID int64) (db.Message, error) {
	m, err := r.q.GetUserMessage(ctx, db.GetUserMessageParams{ID: messageID, ChatID: chatID})
	return m, noRowsAs(err, ErrMessageNotFound)
}

// EditMessage changes the text of the user's question messageID, and
// deletes every message of the chat after it, in one transaction: both
// happen, or neither. It returns the question as it is now.
// ErrMessageNotFound: the chat has no such question of the user, or the
// user may no longer reach the chat.
func (r queriesRepository) EditMessage(ctx context.Context, chatID, messageID, userID int64, content string) (db.Message, error) {
	var m db.Message
	err := database.WithTx(ctx, r.conn, func(q *db.Queries) error {
		var err error
		m, err = q.EditUserMessage(ctx, db.EditUserMessageParams{ID: messageID, ChatID: chatID, UserID: userID, Content: content})
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrMessageNotFound
		}
		if err != nil {
			return fmt.Errorf("edit the question: %w", err)
		}
		if _, err := q.DeleteMessagesAfter(ctx, db.DeleteMessagesAfterParams{ChatID: chatID, AfterID: messageID}); err != nil {
			return fmt.Errorf("delete the messages after it: %w", err)
		}
		if err := q.TouchChat(ctx, chatID); err != nil {
			return fmt.Errorf("touch the chat: %w", err)
		}
		return nil
	})
	if err != nil {
		return db.Message{}, err
	}
	return m, nil
}

// CompleteAnswer saves the text of the answer answerID as complete, marks
// its chat as just used, and, when title is not empty, gives the chat that
// title while it still has the default one: in one transaction. It returns
// the answer, and whether the chat got the title. ErrNotFound: the answer
// is not 'streaming' any more, or the user may no longer reach its chat.
func (r queriesRepository) CompleteAnswer(ctx context.Context, answerID, userID int64, content, title string) (db.Message, bool, error) {
	var m db.Message
	titled := false
	err := database.WithTx(ctx, r.conn, func(q *db.Queries) error {
		var err error
		m, err = q.FinishAnswer(ctx, db.FinishAnswerParams{ID: answerID, UserID: userID, Content: content, Status: statusComplete})
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return fmt.Errorf("save the answer: %w", err)
		}
		if err := q.TouchChat(ctx, m.ChatID); err != nil {
			return fmt.Errorf("touch the chat: %w", err)
		}
		if title == "" {
			return nil
		}
		n, err := q.SetFirstTitle(ctx, db.SetFirstTitleParams{ID: m.ChatID, Title: title, DefaultTitle: defaultTitle})
		if err != nil {
			return fmt.Errorf("name the chat: %w", err)
		}
		titled = n == 1
		return nil
	})
	if err != nil {
		return db.Message{}, false, err
	}
	return m, titled, nil
}

// FailAnswer saves how the answer answerID ended without being complete:
// the text that came, its status ('failed' or 'stopped') and its error code
// (nil for none). ErrNotFound as for CompleteAnswer.
func (r queriesRepository) FailAnswer(ctx context.Context, answerID, userID int64, content, status string, errorCode *string) (db.Message, error) {
	m, err := r.q.FinishAnswer(ctx, db.FinishAnswerParams{ID: answerID, UserID: userID, Content: content, Status: status, ErrorCode: errorCode})
	return m, noRowsAs(err, ErrNotFound)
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
