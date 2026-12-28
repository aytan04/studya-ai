package chat

import (
	"time"

	"github.com/aytan04/studya/internal/db"
)

// The request and response bodies of the chat endpoints. Times go out in
// UTC. The names are those of the spec, but for hasMore, whose place it
// left open: next to messages.

// CreateRequest is the body of POST /chat. Title is trimmed of spaces; left
// out, or empty then, the chat is called defaultTitle.
type CreateRequest struct {
	WorkbenchID int64  `json:"workbenchId" binding:"required,gt=0"`
	Title       string `json:"title" binding:"omitempty,max=200"`
}

// ListQuery is the query of GET /chat?workbenchId=, which the handler binds
// with c.ShouldBindQuery.
type ListQuery struct {
	WorkbenchID int64 `form:"workbenchId" binding:"required,gt=0"`
}

// MessagesQuery is the query of GET /chat/:id: which page of the chat's
// messages to send. Before is a message id: only older messages come (when
// it is left out, the newest). Limit is how many, defaultPageSize when it is
// left out.
type MessagesQuery struct {
	Before int64 `form:"before" binding:"omitempty,min=1"`
	Limit  int   `form:"limit" binding:"omitempty,min=1,max=100"`
}

// ChatResponse is a chat as the API sends it: an item of the list, and the
// answer of POST /chat. MessageCount is how many messages it has, and
// LastMessageAt when the newest one came: null while it has none.
type ChatResponse struct {
	ID            int64      `json:"id"`
	WorkbenchID   int64      `json:"workbenchId"`
	Title         string     `json:"title"`
	MessageCount  int64      `json:"messageCount"`
	LastMessageAt *time.Time `json:"lastMessageAt"`
	CreatedAt     time.Time  `json:"createdAt"`
	UpdatedAt     time.Time  `json:"updatedAt"`
}

// ChatDetail is a chat with a page of its messages, oldest first: the answer
// of GET /chat/:id. ChatResponse is embedded: its fields go out in the same
// JSON object, before "messages". HasMore is true when the chat has messages
// older than the page: the next page asks for them with before = the id of
// the page's first message.
type ChatDetail struct {
	ChatResponse
	Messages []MessageResponse `json:"messages"`
	HasMore  bool              `json:"hasMore"`
}

// MessageResponse is a message as the API sends it. Role is "user" for what
// the user wrote, "assistant" for the AI's answer. Status is "complete" for
// every message of the user, and for an answer that was fully written; an
// answer may also be "streaming" (being written: Content is empty until
// it ends), "failed" or "stopped". ErrorCode says why it failed
// ("rate_limited", "unavailable", "interrupted", …), and is left out when
// nothing went wrong.
type MessageResponse struct {
	ID        int64     `json:"id"`
	Role      string    `json:"role"`
	Content   string    `json:"content"`
	Status    string    `json:"status"`
	ErrorCode string    `json:"errorCode,omitempty"`
	CreatedAt time.Time `json:"createdAt"`
}

// chatOf is a chat that was just made: it has no messages yet.
func chatOf(c db.Chat) ChatResponse {
	return ChatResponse{
		ID:          c.ID,
		WorkbenchID: c.WorkbenchID,
		Title:       c.Title,
		CreatedAt:   c.CreatedAt.UTC(),
		UpdatedAt:   c.UpdatedAt.UTC(),
	}
}

// chatsOf never returns nil, so no chats go out as [], not null.
func chatsOf(rows []db.ListChatsRow) []ChatResponse {
	list := make([]ChatResponse, 0, len(rows))
	for _, r := range rows {
		list = append(list, ChatResponse{
			ID:            r.ID,
			WorkbenchID:   r.WorkbenchID,
			Title:         r.Title,
			MessageCount:  r.MessageCount,
			LastMessageAt: utc(r.LastMessageAt),
			CreatedAt:     r.CreatedAt.UTC(),
			UpdatedAt:     r.UpdatedAt.UTC(),
		})
	}
	return list
}

// detailOf is the chat c with the page of messages, which must be oldest
// first. Messages is never nil, so a chat without messages goes out with [],
// not null.
func detailOf(c db.GetChatForUserRow, page []db.Message, hasMore bool) ChatDetail {
	messages := make([]MessageResponse, 0, len(page))
	for _, m := range page {
		messages = append(messages, messageOf(m))
	}
	return ChatDetail{
		ChatResponse: ChatResponse{
			ID:            c.ID,
			WorkbenchID:   c.WorkbenchID,
			Title:         c.Title,
			MessageCount:  c.MessageCount,
			LastMessageAt: utc(c.LastMessageAt),
			CreatedAt:     c.CreatedAt.UTC(),
			UpdatedAt:     c.UpdatedAt.UTC(),
		},
		Messages: messages,
		HasMore:  hasMore,
	}
}

// messageOf is a message as the API sends it, in the routes and in the
// events.
func messageOf(m db.Message) MessageResponse {
	return MessageResponse{
		ID:        m.ID,
		Role:      m.Role,
		Content:   m.Content,
		Status:    m.Status,
		ErrorCode: deref(m.ErrorCode),
		CreatedAt: m.CreatedAt.UTC(),
	}
}

// The data of the tutor's events on the WebSocket (see tutor.go and
// README.md).

// UserMessageData is chat:userMessage: the student's message, as it was
// saved. After an edit, Edited is true, and every message after
// RemovedAfterID (the edited one) is gone: the frontend removes them.
type UserMessageData struct {
	ChatID         int64           `json:"chatId"`
	Message        MessageResponse `json:"message"`
	Edited         bool            `json:"edited,omitempty"`
	RemovedAfterID int64           `json:"removedAfterId,omitempty"`
}

// ChunkData is chat:chunk: the next piece of the answer MessageID, as it
// comes.
type ChunkData struct {
	ChatID    int64  `json:"chatId"`
	MessageID int64  `json:"messageId"`
	Chunk     string `json:"chunk"`
}

// MessageData is chat:message: the whole answer, as it was saved.
// SkippedFiles is how many of the workbench's files the AI did not read:
// still being read, failed, past the ten it reads, or without a Gemini
// copy. ChatTitle is the chat's new title, when this answer named it.
type MessageData struct {
	ChatID       int64           `json:"chatId"`
	Message      MessageResponse `json:"message"`
	SkippedFiles int             `json:"skippedFiles"`
	ChatTitle    string          `json:"chatTitle,omitempty"`
}

// AnswerErrorData is the chat:error of an answer that failed, or that the
// server's stop cut. MessageID is the answer (left out when no answer could
// begin), Code says why (the error codes of tutor.go), Message is for the
// student, and RetryAfter, for a 429, is how many seconds to wait.
type AnswerErrorData struct {
	ChatID     int64  `json:"chatId"`
	MessageID  int64  `json:"messageId,omitempty"`
	Code       string `json:"code"`
	Message    string `json:"message"`
	RetryAfter int    `json:"retryAfter,omitempty"`
}

// RefusalData is the chat:error that refuses a message before anything is
// saved: why, and, for a 429, how many seconds to wait.
type RefusalData struct {
	ChatID     int64  `json:"chatId,omitempty"`
	Message    string `json:"message"`
	RetryAfter int    `json:"retryAfter,omitempty"`
}

// deref is the string s points to, and "" for nil.
func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

// utc is at in UTC, and nil for nil.
func utc(at *time.Time) *time.Time {
	if at == nil {
		return nil
	}
	u := at.UTC()
	return &u
}
