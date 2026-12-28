// Package aierr turns the errors of package ai into the answers the client
// gets. It is one table for every AI feature, so all of them answer the same
// way: the HTTP answer of the generation routes (Map), and the chat:error of
// the chat's answers on the WebSocket (ForChat). Each error of package ai
// has one row, which holds both answers: they cannot drift apart.
//
// It is a package of its own so that package ai stays free of HTTP: ai knows
// the model, this package knows the client.
package aierr

import (
	"cmp"
	"context"
	"errors"
	"log/slog"
	"net/http"
	"time"

	"github.com/aytan04/studya/internal/ai"
	"github.com/aytan04/studya/internal/response"
)

// The messages the client reads.
const (
	// MsgRateLimited is the message of every rate limit of the AI: Gemini's
	// free tier, and the chat's own "ai-chat" limit, which reads the same.
	MsgRateLimited   = "The AI is busy right now (free limit reached). Try again in a minute."
	msgUnavailable   = "The AI service is not available. Try again later."
	msgInvalidOutput = "The AI returned an unusable answer. Please try again."
	msgNotConfigured = "AI is not configured on this server."
	msgTimeout       = "The AI took too long. Try again with fewer files or questions."
	msgRefused       = "The AI could not process this request."
	msgCancelled     = "The request was cancelled"

	// The chat's own words, where a generation's do not fit a question.
	msgChatInvalidOutput = "The AI could not answer this. Try asking in another way."
	msgChatTimeout       = "The AI took too long. Try a shorter question."
)

// The codes of the chat's chat:error for the AI's errors. A failed answer
// keeps its code as its error_code in the messages table (migration 00011).
const (
	CodeRateLimited   = "rate_limited"
	CodeUnavailable   = "unavailable"
	CodeNotConfigured = "not_configured"
	CodeInvalidOutput = "invalid_output"
	CodeTimeout       = "timeout"
)

// RetryAfter is the wait that a 429 of the AI asks the client for: the free
// tier's limits count per minute.
const RetryAfter = 60 * time.Second

// StatusClientClosedRequest is the status of a request whose client has gone:
// nginx's 499. No one reads it; it keeps such a request out of the error
// logs, where a 500 would go.
const StatusClientClosedRequest = 499

// row is how the client reads one error of package ai: the HTTP answer of
// the generation routes (status, message, and Retry-After when it is not 0),
// and the code of the chat's chat:error, with chatMessage when the chat says
// it in words of its own (else message). An error without a code has no
// chat:error here. logError, when set, also goes to the log as an ERROR:
// the user can do nothing about it, someone must fix the server.
type row struct {
	err         error
	status      int
	message     string
	retryAfter  time.Duration
	code        string
	chatMessage string
	logError    string
}

// rows are the AI's errors, in the order they are tried. The order matters:
// a timeout of package ai is also ErrUnavailable (see mapError there), and
// must be a timeout. A new error of package ai gets its row here, and with
// it both its answers.
var rows = []row{
	{err: context.Canceled, status: StatusClientClosedRequest, message: msgCancelled},
	{err: context.DeadlineExceeded, status: http.StatusGatewayTimeout, message: msgTimeout,
		code: CodeTimeout, chatMessage: msgChatTimeout},
	{err: ai.ErrNotConfigured, status: http.StatusServiceUnavailable, message: msgNotConfigured, code: CodeNotConfigured},
	{err: ai.ErrRateLimited, status: http.StatusTooManyRequests, message: MsgRateLimited, retryAfter: RetryAfter,
		code: CodeRateLimited},
	{err: ai.ErrBadAPIKey, status: http.StatusServiceUnavailable, message: msgUnavailable, code: CodeUnavailable,
		logError: "Gemini refuses the API key: check GEMINI_API_KEY"},
	{err: ai.ErrBadModel, status: http.StatusServiceUnavailable, message: msgUnavailable, code: CodeUnavailable,
		logError: "Gemini does not know the model: check GEMINI_MODEL"},
	{err: ai.ErrUnavailable, status: http.StatusServiceUnavailable, message: msgUnavailable, code: CodeUnavailable},
	{err: ai.ErrInvalidOutput, status: http.StatusBadGateway, message: msgInvalidOutput,
		code: CodeInvalidOutput, chatMessage: msgChatInvalidOutput},
	{err: ai.ErrTruncated, status: http.StatusBadGateway, message: msgInvalidOutput,
		code: CodeInvalidOutput, chatMessage: msgChatInvalidOutput},
}

// Map returns the answer to err, the error of an AI step: a call of the
// model, or a Gemini copy of a file. response.Error turns it into the
// client's answer, and the request log shows the cause, which stays inside.
//
//	ai.ErrRateLimited                     429 + Retry-After: 60
//	ai.ErrUnavailable                     503
//	ai.ErrInvalidOutput, ai.ErrTruncated  502
//	ai.ErrNotConfigured                   503
//	ai.ErrBadAPIKey, ai.ErrBadModel       503, as ErrUnavailable; an ERROR in the log
//	context.DeadlineExceeded              504
//	context.Canceled                      499
//	any other error                       502: the AI refused the request
func Map(ctx context.Context, logger *slog.Logger, err error) error {
	r, ok := find(ctx, logger, err)
	if !ok {
		return &response.AppError{Status: http.StatusBadGateway, Message: msgRefused, Err: err}
	}
	return &response.AppError{Status: r.status, Message: r.message, Err: err, RetryAfter: r.retryAfter}
}

// ChatError is the chat:error of an AI answer that failed: its code, the
// message for the student, and, for a 429, the wait.
type ChatError struct {
	Code       string
	Message    string
	RetryAfter time.Duration
}

// ForChat is Map for the chat: the chat:error of an answer that err ended,
// from the same row as Map's answer.
//
//	ai.ErrRateLimited                     rate_limited, retryAfter 60
//	ai.ErrUnavailable, ErrBadAPIKey, ErrBadModel  unavailable (the last two an ERROR in the log)
//	ai.ErrNotConfigured                   not_configured
//	ai.ErrInvalidOutput, ai.ErrTruncated  invalid_output
//	context.DeadlineExceeded              timeout
//
// ok is false for an error without a code here: the end of the answer's
// context, and any error that is not one of package ai's. The chat answers
// those itself.
func ForChat(ctx context.Context, logger *slog.Logger, err error) (ChatError, bool) {
	r, ok := find(ctx, logger, err)
	if !ok || r.code == "" {
		return ChatError{}, false
	}
	return ChatError{Code: r.code, Message: cmp.Or(r.chatMessage, r.message), RetryAfter: r.retryAfter}, true
}

// find is the first row whose error err is, and logs that row's ERROR when
// it has one.
func find(ctx context.Context, logger *slog.Logger, err error) (row, bool) {
	for _, r := range rows {
		if !errors.Is(err, r.err) {
			continue
		}
		if r.logError != "" {
			logger.ErrorContext(ctx, r.logError, "request_id", response.RequestIDFrom(ctx), "error_class", ai.ErrorClass(err))
		}
		return r, true
	}
	return row{}, false
}
