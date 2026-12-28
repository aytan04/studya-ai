package aierr

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/aytan04/studya/internal/ai"
	"github.com/aytan04/studya/internal/response"
)

// Every error of an AI step has its answer, which keeps the error inside for
// the request log. A key or a model that the API refuses is also an error in
// the log, which says what to check.
func TestMap(t *testing.T) {
	timeoutOfAI := fmt.Errorf("%w: %w", ai.ErrUnavailable, context.DeadlineExceeded)
	tests := []struct {
		name       string
		err        error
		status     int
		message    string
		retryAfter time.Duration
		log        string // what the ERROR log line says; "" for none
	}{
		{"a 429", ai.RateLimitError(17 * time.Second), http.StatusTooManyRequests, MsgRateLimited, time.Minute, ""},
		{"a 429 without a wait", ai.ErrRateLimited, http.StatusTooManyRequests, MsgRateLimited, time.Minute, ""},
		{"an outage", ai.ErrUnavailable, http.StatusServiceUnavailable, msgUnavailable, 0, ""},
		{"an unusable answer", ai.ErrInvalidOutput, http.StatusBadGateway, msgInvalidOutput, 0, ""},
		{"a cut answer", fmt.Errorf("%w: %w", ai.ErrInvalidOutput, ai.ErrTruncated), http.StatusBadGateway, msgInvalidOutput, 0, ""},
		{"a cut text", ai.ErrTruncated, http.StatusBadGateway, msgInvalidOutput, 0, ""},
		{"no key", ai.ErrNotConfigured, http.StatusServiceUnavailable, msgNotConfigured, 0, ""},
		{"a bad key", ai.ErrBadAPIKey, http.StatusServiceUnavailable, msgUnavailable, 0, "check GEMINI_API_KEY"},
		{"a bad model", ai.ErrBadModel, http.StatusServiceUnavailable, msgUnavailable, 0, "check GEMINI_MODEL"},
		{"the deadline", context.DeadlineExceeded, http.StatusGatewayTimeout, msgTimeout, 0, ""},
		{"a timeout of package ai, which is ErrUnavailable too", timeoutOfAI, http.StatusGatewayTimeout, msgTimeout, 0, ""},
		{"a client that has gone", fmt.Errorf("upload: %w", context.Canceled), StatusClientClosedRequest, msgCancelled, 0, ""},
		{"a request that the AI refuses", errors.New("Error 400, Message: Request contains an invalid argument."),
			http.StatusBadGateway, msgRefused, 0, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var logs bytes.Buffer
			ctx := response.WithRequestID(context.Background(), "req-42")
			err := Map(ctx, slog.New(slog.NewTextHandler(&logs, nil)), tt.err)
			var e *response.AppError
			if !errors.As(err, &e) || e.Status != tt.status || e.Message != tt.message || e.RetryAfter != tt.retryAfter {
				t.Fatalf("Map = %#v, want %d %q, RetryAfter %v", err, tt.status, tt.message, tt.retryAfter)
			}
			if !errors.Is(err, tt.err) {
				t.Errorf("Map = %v, which lost its cause", err)
			}
			log := logs.String()
			if tt.log == "" && log != "" {
				t.Errorf("logged %q, want nothing", log)
			}
			if tt.log != "" && (!strings.Contains(log, "level=ERROR") || !strings.Contains(log, tt.log) || !strings.Contains(log, "request_id=req-42")) {
				t.Errorf("logged %q, want an ERROR that says %q, with the request id", log, tt.log)
			}
		})
	}
}

// The 429 sends its wait as Retry-After: 60.
func TestMapSendsRetryAfter(t *testing.T) {
	err := Map(context.Background(), slog.New(slog.DiscardHandler), ai.ErrRateLimited)
	if e := response.FromError(err); e.RetryAfter != 60*time.Second {
		t.Errorf("RetryAfter = %v, want 60s", e.RetryAfter)
	}
}

// The chat reads the same rows: each error of the AI has its code, the
// chat's own words where a generation's do not fit a question, and the wait
// of a 429. A bad key or model logs its ERROR here too. The words are the
// chat:error table of the README, letter for letter.
func TestForChat(t *testing.T) {
	timeoutOfAI := fmt.Errorf("%w: %w", ai.ErrUnavailable, context.DeadlineExceeded)
	const (
		busy        = "The AI is busy right now (free limit reached). Try again in a minute."
		unavailable = "The AI service is not available. Try again later."
		unusable    = "The AI could not answer this. Try asking in another way."
		tooLong     = "The AI took too long. Try a shorter question."
	)
	tests := []struct {
		name       string
		err        error
		code       string
		message    string
		retryAfter time.Duration
		log        string // what the ERROR log line says; "" for none
	}{
		{"a 429", ai.RateLimitError(17 * time.Second), "rate_limited", busy, time.Minute, ""},
		{"a 429 without a wait", ai.ErrRateLimited, "rate_limited", busy, time.Minute, ""},
		{"an outage", ai.ErrUnavailable, "unavailable", unavailable, 0, ""},
		{"a bad key", ai.ErrBadAPIKey, "unavailable", unavailable, 0, "check GEMINI_API_KEY"},
		{"a bad model", ai.ErrBadModel, "unavailable", unavailable, 0, "check GEMINI_MODEL"},
		{"no key", ai.ErrNotConfigured, "not_configured", "AI is not configured on this server.", 0, ""},
		{"an unusable answer", ai.ErrInvalidOutput, "invalid_output", unusable, 0, ""},
		{"a cut answer", ai.ErrTruncated, "invalid_output", unusable, 0, ""},
		{"the deadline", context.DeadlineExceeded, "timeout", tooLong, 0, ""},
		{"a timeout of package ai, which is ErrUnavailable too", timeoutOfAI, "timeout", tooLong, 0, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var logs bytes.Buffer
			ctx := response.WithRequestID(context.Background(), "req-42")
			got, ok := ForChat(ctx, slog.New(slog.NewTextHandler(&logs, nil)), fmt.Errorf("stream: %w", tt.err))
			if want := (ChatError{Code: tt.code, Message: tt.message, RetryAfter: tt.retryAfter}); !ok || got != want {
				t.Errorf("ForChat = %+v, %v; want %+v", got, ok, want)
			}
			log := logs.String()
			if tt.log == "" && log != "" {
				t.Errorf("logged %q, want nothing", log)
			}
			if tt.log != "" && (!strings.Contains(log, "level=ERROR") || !strings.Contains(log, tt.log) || !strings.Contains(log, "request_id=req-42")) {
				t.Errorf("logged %q, want an ERROR that says %q, with the request id", log, tt.log)
			}
		})
	}
	// The chat answers these itself: "stopped" and "internal".
	for _, err := range []error{
		fmt.Errorf("stream: %w", context.Canceled),
		errors.New("Error 400, Message: Request contains an invalid argument."),
		errors.New("read the history: connection refused"),
	} {
		if got, ok := ForChat(context.Background(), slog.New(slog.DiscardHandler), err); ok {
			t.Errorf("ForChat(%v) = %+v, want no code", err, got)
		}
	}
}

// Every row answers on both sides: a status and a message for Map, and a
// code for ForChat. Only the end of a request's context has no code: the
// chat calls that "stopped" itself.
func TestEveryAIErrorHasBothAnswers(t *testing.T) {
	for _, r := range rows {
		if r.status == 0 || r.message == "" {
			t.Errorf("the row of %v has no HTTP answer", r.err)
		}
		if r.code == "" && !errors.Is(r.err, context.Canceled) {
			t.Errorf("the row of %v has no code for the chat", r.err)
		}
	}
}
