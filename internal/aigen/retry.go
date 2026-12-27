package aigen

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/aytan04/studya/internal/ai"
)

// MinRetryTime: a retry is not started with less time left than this. It
// would most likely not finish, and would still spend a request of the free
// tier.
const MinRetryTime = 20 * time.Second

// Round is what AskTwice got: the items to save, and what happened, for the
// log. T is the type of one item: a question, a flashcard.
type Round[T any] struct {
	Items        []T   // the items kept, in the AI's order
	Written      int   // the items in the AI's answers, all calls
	Unusable     int   // answers that held no JSON of the schema's shape
	Retried      bool  // a second call was made
	RetrySkipped bool  // one was needed, but too little time was left
	RetryErr     error // the second call failed; the first call's items stay
}

// AskTwice asks the AI for count items, and keeps the good ones.
//
// ask makes one call of the model, for n items; kept are the items kept so
// far, which its prompt lists as items not to repeat. keep goes through the
// items of one answer, and returns those to save, at most limit of them.
//
// When fewer than count items are kept, or the first answer could not be
// used at all (ai.ErrInvalidOutput), it asks once more, for the missing
// number only. Never more than once, and not with less than MinRetryTime
// left. When the second call fails, the first call's items stay, if there
// are any. With no item at all in the end, the error is ai.ErrInvalidOutput.
// Any other error of the first call ends it at once.
func AskTwice[T any](ctx context.Context, count int,
	ask func(ctx context.Context, n int, kept []T) ([]T, error),
	keep func(written []T, limit int) []T,
) (Round[T], error) {
	var r Round[T]
	written, err := ask(ctx, count, nil)
	switch {
	case errors.Is(err, ai.ErrInvalidOutput):
		r.Unusable++ // the same as an answer without a good item
	case err != nil:
		return r, err
	}
	r.Written = len(written)
	r.Items = keep(written, count)

	if missing := count - len(r.Items); missing > 0 {
		if !timeLeft(ctx, MinRetryTime) {
			r.RetrySkipped = true
		} else {
			r.Retried = true
			more, err := ask(ctx, missing, r.Items)
			switch {
			case err == nil:
				r.Written += len(more)
				r.Items = append(r.Items, keep(more, missing)...)
			case errors.Is(err, ai.ErrInvalidOutput):
				r.Unusable++
			case len(r.Items) == 0:
				return r, err
			default:
				r.RetryErr = err
			}
		}
	}
	if len(r.Items) == 0 {
		return r, fmt.Errorf("%w: none of the %d items that the AI wrote can be saved (%d answers unusable)",
			ai.ErrInvalidOutput, r.Written, r.Unusable)
	}
	return r, nil
}

// LogArgs are what the log of an AI job says about how it went: how many
// items the AI wrote, why it left some out (dropped, by rule name), whether
// it asked twice, the tokens of all its calls (usage), and the time since
// start. Never a text that the AI or a user wrote.
func (r Round[T]) LogArgs(dropped map[string]int, usage ai.Usage, start time.Time) []any {
	args := []any{"written", r.Written, "dropped", dropped, "unusable_answers", r.Unusable,
		"retried", r.Retried, "retry_skipped", r.RetrySkipped,
		"input_tokens", usage.InputTokens, "output_tokens", usage.OutputTokens, "thinking_tokens", usage.ThinkingTokens,
		"duration", time.Since(start).Round(time.Millisecond)}
	if r.RetryErr != nil {
		args = append(args, "retry_error_class", ai.ErrorClass(r.RetryErr))
	}
	return args
}

// timeLeft reports whether ctx has at least d left before its deadline. A
// ctx without a deadline has all the time it needs.
func timeLeft(ctx context.Context, d time.Duration) bool {
	deadline, ok := ctx.Deadline()
	return !ok || time.Until(deadline) >= d
}
