package aigen

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/aytan04/studya/internal/ai"
)

// reply is one answer of the fake model: its items, or an error.
type reply struct {
	items []string
	err   error
}

// call is what one call of the fake model was asked: n items, with kept as
// the items not to repeat.
type call struct {
	n    int
	kept []string
}

// model answers AskTwice's calls with its replies, in order, and records
// them.
type model struct {
	replies []reply
	calls   []call
}

func (m *model) ask(_ context.Context, n int, kept []string) ([]string, error) {
	m.calls = append(m.calls, call{n, slices.Clone(kept)})
	if len(m.replies) == 0 {
		return nil, errors.New("the test gave no reply for this call")
	}
	r := m.replies[0]
	m.replies = m.replies[1:]
	return r.items, r.err
}

// keepGood keeps the items that do not start with "bad", at most limit.
func keepGood(written []string, limit int) []string {
	var kept []string
	for _, item := range written {
		if len(kept) < limit && !strings.HasPrefix(item, "bad") {
			kept = append(kept, item)
		}
	}
	return kept
}

func TestAskTwice(t *testing.T) {
	tests := []struct {
		name    string
		count   int
		replies []reply
		want    Round[string] // RetryErr is checked with errors.Is
		calls   []call
		err     error // errors.Is
	}{
		{"enough at once", 3, []reply{{items: []string{"a", "b", "c"}}},
			Round[string]{Items: []string{"a", "b", "c"}, Written: 3},
			[]call{{3, nil}}, nil},
		{"more than asked for: at most count", 2, []reply{{items: []string{"a", "b", "c"}}},
			Round[string]{Items: []string{"a", "b"}, Written: 3},
			[]call{{2, nil}}, nil},
		{"too few: one more call, for the missing number, with the kept items", 3,
			[]reply{{items: []string{"a", "bad1"}}, {items: []string{"c", "d"}}},
			Round[string]{Items: []string{"a", "c", "d"}, Written: 4, Retried: true},
			[]call{{3, nil}, {2, []string{"a"}}}, nil},
		{"the second call too gives at most the missing number", 3,
			[]reply{{items: []string{"a"}}, {items: []string{"b", "c", "d"}}},
			Round[string]{Items: []string{"a", "b", "c"}, Written: 4, Retried: true},
			[]call{{3, nil}, {2, []string{"a"}}}, nil},
		{"still too few after the second call: no third one", 3,
			[]reply{{items: []string{"a"}}, {items: []string{"bad2"}}},
			Round[string]{Items: []string{"a"}, Written: 2, Retried: true},
			[]call{{3, nil}, {2, []string{"a"}}}, nil},
		{"an unusable first answer: the second call asks for all", 2,
			[]reply{{err: ai.ErrInvalidOutput}, {items: []string{"a", "b"}}},
			Round[string]{Items: []string{"a", "b"}, Written: 2, Unusable: 1, Retried: true},
			[]call{{2, nil}, {2, nil}}, nil},
		{"an unusable second answer: the first call's items stay", 2,
			[]reply{{items: []string{"a"}}, {err: ai.ErrInvalidOutput}},
			Round[string]{Items: []string{"a"}, Written: 1, Unusable: 1, Retried: true},
			[]call{{2, nil}, {1, []string{"a"}}}, nil},
		{"the second call fails: the first call's items stay", 2,
			[]reply{{items: []string{"a"}}, {err: ai.ErrRateLimited}},
			Round[string]{Items: []string{"a"}, Written: 1, Retried: true, RetryErr: ai.ErrRateLimited},
			[]call{{2, nil}, {1, []string{"a"}}}, nil},
		{"the second call fails after an unusable first answer: its error", 2,
			[]reply{{err: ai.ErrInvalidOutput}, {err: ai.ErrRateLimited}},
			Round[string]{Unusable: 1, Retried: true},
			[]call{{2, nil}, {2, nil}}, ai.ErrRateLimited},
		{"the first call fails: no second one", 2,
			[]reply{{err: ai.ErrUnavailable}},
			Round[string]{},
			[]call{{2, nil}}, ai.ErrUnavailable},
		{"no good item in two answers", 2,
			[]reply{{items: []string{"bad1"}}, {items: []string{"bad2", "bad3"}}},
			Round[string]{Written: 3, Retried: true},
			[]call{{2, nil}, {2, nil}}, ai.ErrInvalidOutput},
		{"two unusable answers", 2,
			[]reply{{err: ai.ErrInvalidOutput}, {err: ai.ErrInvalidOutput}},
			Round[string]{Unusable: 2, Retried: true},
			[]call{{2, nil}, {2, nil}}, ai.ErrInvalidOutput},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			m := &model{replies: tt.replies}
			got, err := AskTwice(context.Background(), tt.count, m.ask, keepGood)
			if !errors.Is(err, tt.err) || (tt.err == nil && err != nil) {
				t.Errorf("err = %v, want %v", err, tt.err)
			}
			if !slices.Equal(got.Items, tt.want.Items) || got.Written != tt.want.Written || got.Unusable != tt.want.Unusable ||
				got.Retried != tt.want.Retried || got.RetrySkipped || !errors.Is(got.RetryErr, tt.want.RetryErr) ||
				(tt.want.RetryErr == nil && got.RetryErr != nil) {
				t.Errorf("Round = %+v, want %+v", got, tt.want)
			}
			if !slices.EqualFunc(m.calls, tt.calls, func(a, b call) bool { return a.n == b.n && slices.Equal(a.kept, b.kept) }) {
				t.Errorf("calls %v, want %v", m.calls, tt.calls)
			}
		})
	}
}

// With nothing usable in the end, the error says how many items the AI
// wrote, and how many answers could not be used, for the log.
func TestAskTwiceSaysWhyNothingIsLeft(t *testing.T) {
	m := &model{replies: []reply{{items: []string{"bad1", "bad2"}}, {err: ai.ErrInvalidOutput}}}
	_, err := AskTwice(context.Background(), 2, m.ask, keepGood)
	if !errors.Is(err, ai.ErrInvalidOutput) || !strings.Contains(err.Error(), "none of the 2 items that the AI wrote can be saved (1 answers unusable)") {
		t.Errorf("err = %v", err)
	}
}

// No second call is started with less than MinRetryTime left: what the
// first call gave stays, and with nothing, it is ai.ErrInvalidOutput.
func TestAskTwiceWithoutTime(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), MinRetryTime-time.Second)
	defer cancel()

	m := &model{replies: []reply{{items: []string{"a"}}}}
	got, err := AskTwice(ctx, 3, m.ask, keepGood)
	if err != nil || !slices.Equal(got.Items, []string{"a"}) || !got.RetrySkipped || got.Retried || len(m.calls) != 1 {
		t.Errorf("AskTwice = %+v, %v after %d calls; want one call, its item, and the retry skipped", got, err, len(m.calls))
	}

	m = &model{replies: []reply{{err: ai.ErrInvalidOutput}}}
	got, err = AskTwice(ctx, 3, m.ask, keepGood)
	if !errors.Is(err, ai.ErrInvalidOutput) || !got.RetrySkipped || len(m.calls) != 1 {
		t.Errorf("AskTwice = %+v, %v after %d calls; want ai.ErrInvalidOutput, the retry skipped", got, err, len(m.calls))
	}
}

// With MinRetryTime left, or more, the second call is made.
func TestAskTwiceWithJustEnoughTime(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), MinRetryTime+5*time.Second)
	defer cancel()
	m := &model{replies: []reply{{items: []string{"a"}}, {items: []string{"b"}}}}
	got, err := AskTwice(ctx, 2, m.ask, keepGood)
	if err != nil || !got.Retried || !slices.Equal(got.Items, []string{"a", "b"}) {
		t.Errorf("AskTwice = %+v, %v; want the second call made", got, err)
	}
}

// The log of an AI job: its keys, in their order, and the class of the
// second call's error only when there was one.
func TestRoundLogArgs(t *testing.T) {
	r := Round[string]{Items: []string{"a"}, Written: 5, Unusable: 1, Retried: true, RetryErr: ai.ErrRateLimited}
	usage := ai.Usage{InputTokens: 1200, OutputTokens: 300, ThinkingTokens: 40}
	var b strings.Builder
	slog.New(slog.NewTextHandler(&b, nil)).Info("done", r.LogArgs(map[string]int{"duplicate": 2}, usage, time.Now())...)
	want := "written=5 dropped=map[duplicate:2] unusable_answers=1 retried=true retry_skipped=false " +
		"input_tokens=1200 output_tokens=300 thinking_tokens=40 duration="
	if log := b.String(); !strings.Contains(log, want) || !strings.HasSuffix(strings.TrimSpace(log), "retry_error_class=rate_limited") {
		t.Errorf("got log %q, want %q … retry_error_class=rate_limited", log, want)
	}

	b.Reset()
	r.RetryErr = nil
	slog.New(slog.NewTextHandler(&b, nil)).Info("done", r.LogArgs(nil, ai.Usage{}, time.Now())...)
	if log := b.String(); strings.Contains(log, "retry_error_class") {
		t.Errorf("got log %q, want no retry_error_class", log)
	}
}
