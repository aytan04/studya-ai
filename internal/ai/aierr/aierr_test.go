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
		{"a 429", ai.RateLimitError(17 * time.Second), http.StatusTooManyRequests, msgRateLimited, time.Minute, ""},
		{"a 429 without a wait", ai.ErrRateLimited, http.StatusTooManyRequests, msgRateLimited, time.Minute, ""},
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
