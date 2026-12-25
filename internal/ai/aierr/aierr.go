// Package aierr turns the errors of package ai into the answers the client
// gets. It is one table for every AI feature, so all of them answer the same
// way: question generation now, then the regenerate route (day 13),
// flashcards (day 16) and chat (day 18).
//
// It is a package of its own so that package ai stays free of HTTP: ai knows
// the model, this package knows the client.
package aierr

import (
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
	msgRateLimited   = "The AI is busy right now (free limit reached). Try again in a minute."
	msgUnavailable   = "The AI service is not available. Try again later."
	msgInvalidOutput = "The AI returned an unusable answer. Please try again."
	msgNotConfigured = "AI is not configured on this server."
	msgTimeout       = "The AI took too long. Try again with fewer files or questions."
	msgRefused       = "The AI could not process this request."
	msgCancelled     = "The request was cancelled"
)

// RetryAfter is the wait that a 429 of the AI asks the client for: the free
// tier's limits count per minute.
const RetryAfter = 60 * time.Second

// StatusClientClosedRequest is the status of a request whose client has gone:
// nginx's 499. No one reads it; it keeps such a request out of the error
// logs, where a 500 would go.
const StatusClientClosedRequest = 499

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
//
// The order matters: a timeout of package ai is also ErrUnavailable (see
// mapError there), and must be a 504.
func Map(ctx context.Context, logger *slog.Logger, err error) error {
	switch {
	case errors.Is(err, context.Canceled):
		return &response.AppError{Status: StatusClientClosedRequest, Message: msgCancelled, Err: err}
	case errors.Is(err, context.DeadlineExceeded):
		return &response.AppError{Status: http.StatusGatewayTimeout, Message: msgTimeout, Err: err}
	case errors.Is(err, ai.ErrNotConfigured):
		return &response.AppError{Status: http.StatusServiceUnavailable, Message: msgNotConfigured, Err: err}
	case errors.Is(err, ai.ErrRateLimited):
		return &response.AppError{Status: http.StatusTooManyRequests, Message: msgRateLimited, Err: err, RetryAfter: RetryAfter}
	case errors.Is(err, ai.ErrBadAPIKey):
		// The user can do nothing about it: someone must fix the server.
		logger.ErrorContext(ctx, "Gemini refuses the API key: check GEMINI_API_KEY",
			"request_id", response.RequestIDFrom(ctx), "error_class", ai.ErrorClass(err))
		return unavailable(err)
	case errors.Is(err, ai.ErrBadModel):
		logger.ErrorContext(ctx, "Gemini does not know the model: check GEMINI_MODEL",
			"request_id", response.RequestIDFrom(ctx), "error_class", ai.ErrorClass(err))
		return unavailable(err)
	case errors.Is(err, ai.ErrUnavailable):
		return unavailable(err)
	case errors.Is(err, ai.ErrInvalidOutput), errors.Is(err, ai.ErrTruncated):
		return &response.AppError{Status: http.StatusBadGateway, Message: msgInvalidOutput, Err: err}
	}
	return &response.AppError{Status: http.StatusBadGateway, Message: msgRefused, Err: err}
}

// unavailable is the 503 for an AI that does not answer, or that the server
// cannot use.
func unavailable(err error) error {
	return &response.AppError{Status: http.StatusServiceUnavailable, Message: msgUnavailable, Err: err}
}
