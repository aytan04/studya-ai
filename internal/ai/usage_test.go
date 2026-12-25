package ai

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"
)

// A Request's Usage gets the tokens of each answer added, as the API's
// usageMetadata gives them (answerBody: 120 in, 30 out, 5 thinking), so two
// calls sum up. An answer that cannot be used still counts: its tokens were
// spent.
func TestGenerateReportsUsage(t *testing.T) {
	g, api, _ := newTestGemini(t)
	ctx := context.Background()
	var usage Usage
	var out []question

	api.answer = okAnswer(`[{"question": "2 + 2?", "options": ["3", "4"]}]`, "STOP")
	if err := g.GenerateJSON(ctx, Request{Prompt: "p", Usage: &usage}, questionsSchema, &out); err != nil {
		t.Fatal(err)
	}
	api.answer = okAnswer("Sure! Here are your questions:", "STOP")
	if err := g.GenerateJSON(ctx, Request{Prompt: "p", Usage: &usage}, questionsSchema, &out); !errors.Is(err, ErrInvalidOutput) {
		t.Fatalf("err = %v, want ErrInvalidOutput", err)
	}
	if want := (Usage{InputTokens: 240, OutputTokens: 60, ThinkingTokens: 10}); usage != want {
		t.Errorf("usage = %+v, want %+v", usage, want)
	}

	// GenerateText reports too; a Request without Usage asks for nothing.
	api.answer = okAnswer("Baku", "STOP")
	var text Usage
	if _, err := g.GenerateText(ctx, Request{Prompt: "p", Usage: &text}); err != nil || text.InputTokens != 120 {
		t.Errorf("GenerateText: usage %+v, %v; want 120 input tokens", text, err)
	}
	if _, err := g.GenerateText(ctx, Request{Prompt: "p"}); err != nil {
		t.Errorf("GenerateText without Usage: %v", err)
	}
}

// A timeout is always ErrUnavailable with context.DeadlineExceeded in it,
// even when the SDK made the error text: a service can tell "too slow" from
// "down".
func TestMapErrorKeepsTheDeadline(t *testing.T) {
	expired, cancel := context.WithTimeout(context.Background(), -time.Second)
	defer cancel()
	for _, tt := range []struct {
		name string
		ctx  context.Context
		err  error
	}{
		{"the SDK wraps it", context.Background(), fmt.Errorf("doRequest: %w", context.DeadlineExceeded)},
		{"the SDK made it text", expired, errors.New("Failed to create file. Ran into an error: context deadline exceeded")},
		{"the SDK says nothing of it", expired, errors.New("net/http: request canceled")},
	} {
		got := mapError(tt.ctx, tt.err, nil)
		if !errors.Is(got, ErrUnavailable) || !errors.Is(got, context.DeadlineExceeded) || !errors.Is(got, tt.err) {
			t.Errorf("%s: mapError = %v, want ErrUnavailable with context.DeadlineExceeded and the SDK's error", tt.name, got)
		}
	}
	// An outage that is no timeout does not say it is one.
	if got := mapError(context.Background(), &apiError{kind: ErrUnavailable, err: errors.New("503")}, nil); errors.Is(got, context.DeadlineExceeded) {
		t.Errorf("an outage: %v holds context.DeadlineExceeded", got)
	}
}
