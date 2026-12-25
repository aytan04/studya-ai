package question

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"golang.org/x/sync/errgroup"

	"github.com/aytan04/studya/internal/ai"
	"github.com/aytan04/studya/internal/resource"
)

// The AI part of a generation: the Gemini copies of the files, the call of
// the model, and the one retry.

const (
	// generateBudget is the time for the copies and the AI's answers (the
	// retry's too) together, in a generation and in a regeneration. The
	// routes' write deadline (writeDeadline) is longer, and so are the locks
	// (generationLockTTL, regenerationLockTTL).
	generateBudget = 90 * time.Second
	// minRetryTime: a retry is not started with less time left than this. It
	// would most likely not finish, and would still spend a request of the
	// free tier.
	minRetryTime = 20 * time.Second
	// copyWorkers is how many Gemini copies are made at the same time.
	copyWorkers = 3
)

// outcome is what the AI part gave: the questions to save, and what
// happened, for the log.
type outcome struct {
	questions    []Question     // the accepted ones, normalized, in the AI's order
	written      int            // the questions in the AI's answers, all calls
	dropped      map[string]int // why the others were left out, by rule name
	unusable     int            // answers that held no JSON of the schema's shape
	retried      bool           // a second call was made
	retrySkipped bool           // one was needed, but too little time was left
	retryErr     error          // the second call failed; the first call's questions stay
	usage        ai.Usage       // the tokens of all the calls
}

// write asks the AI for p.count questions, and keeps those that can be
// saved (accept): those that follow the rules and repeat no question of the
// workbench (existing, newest first) or of this generation.
//
// When fewer are kept than asked for, or the answer could not be used at
// all, it asks once more, for the missing number only, with the questions
// kept so far added to those not to repeat. Never more than once. When the
// second call fails, the first call's questions are kept, if there are any.
// With no question at all in the end, the error is ai.ErrInvalidOutput.
func (s *Service) write(ctx context.Context, p plan, refs []ai.FileRef, existing []string) (outcome, error) {
	o := outcome{dropped: map[string]int{}}
	seen := make(map[string]string, len(existing))
	for _, text := range existing {
		seen[dedupKey(text)] = "already_exists"
	}

	written, err := s.ask(ctx, p, refs, p.count, existing, &o.usage)
	switch {
	case errors.Is(err, ai.ErrInvalidOutput):
		o.unusable++ // the same as an answer without a good question
	case err != nil:
		return o, err
	}
	o.written = len(written)
	o.questions = accept(written, p, seen, p.count, o.dropped)

	if missing := p.count - len(o.questions); missing > 0 {
		if !timeLeft(ctx, minRetryTime) {
			o.retrySkipped = true
		} else {
			o.retried = true
			doNotRepeat := append(texts(o.questions), existing...)
			more, err := s.ask(ctx, p, refs, missing, doNotRepeat, &o.usage)
			switch {
			case err == nil:
				o.written += len(more)
				o.questions = append(o.questions, accept(more, p, seen, missing, o.dropped)...)
			case errors.Is(err, ai.ErrInvalidOutput):
				o.unusable++
			case len(o.questions) == 0:
				return o, err
			default:
				o.retryErr = err
			}
		}
	}
	if len(o.questions) == 0 {
		return o, fmt.Errorf("%w: none of the %d questions that the AI wrote can be saved (%d answers unusable)",
			ai.ErrInvalidOutput, o.written, o.unusable)
	}
	return o, nil
}

// ask makes one call of the model, for count questions. The answer's
// questions are not checked yet: see accept.
func (s *Service) ask(ctx context.Context, p plan, refs []ai.FileRef, count int, doNotRepeat []string, usage *ai.Usage) ([]Question, error) {
	t := float32(temperature)
	var out answer
	err := s.gen.GenerateJSON(ctx, ai.Request{
		System:          systemInstruction,
		Prompt:          buildPrompt(p, count, doNotRepeat),
		FileURIs:        refs,
		Temperature:     &t,
		MaxOutputTokens: maxOutputTokens,
		Usage:           usage,
	}, responseSchema(p), &out)
	if err != nil {
		// An answer that cannot be used counts for nothing: not even the
		// questions that json.Unmarshal filled in before it found the mistake.
		return nil, err
	}
	return out.Questions, nil
}

// timeLeft reports whether ctx has at least d left before its deadline.
func timeLeft(ctx context.Context, d time.Duration) bool {
	deadline, ok := ctx.Deadline()
	return !ok || time.Until(deadline) >= d
}

// texts are the texts of the questions, in their order.
func texts(qs []Question) []string {
	list := make([]string, 0, len(qs))
	for _, q := range qs {
		list = append(list, q.Text)
	}
	return list
}

// copies returns a fresh Gemini copy of each file, in the files' order,
// copyWorkers at a time. A file that is gone (deleted a moment ago), or whose
// copy cannot be made for a reason of its own (Gemini refuses it), is left
// out, with a warning. An error that would hit every file stops them all: no
// key, a 429, an outage, the end of the budget, a client that has gone.
func (s *Service) copies(ctx context.Context, files []resource.Resource) ([]ai.FileRef, error) {
	refs := make([]*ai.FileRef, len(files))
	g, gctx := errgroup.WithContext(ctx)
	g.SetLimit(copyWorkers)
	for i, f := range files {
		g.Go(func() error {
			ref, err := s.files.EnsureGeminiFile(gctx, f)
			if err == nil {
				refs[i] = &ref
				return nil
			}
			if stopsGeneration(err) {
				return err
			}
			s.logger.WarnContext(ctx, "a linked file is left out of the questions: its Gemini copy cannot be made",
				"resource_id", f.ID, "error_class", ai.ErrorClass(err), "error", err)
			return nil
		})
	}
	if err := g.Wait(); err != nil {
		return nil, err
	}
	list := make([]ai.FileRef, 0, len(refs))
	for _, ref := range refs {
		if ref != nil {
			list = append(list, *ref)
		}
	}
	return list, nil
}

// stopsGeneration reports whether an error of EnsureGeminiFile ends the
// whole generation, instead of leaving out its one file.
func stopsGeneration(err error) bool {
	for _, stop := range []error{ai.ErrNotConfigured, ai.ErrRateLimited, ai.ErrUnavailable, ai.ErrBadAPIKey,
		ai.ErrBadModel, context.Canceled, context.DeadlineExceeded} {
		if errors.Is(err, stop) {
			return true
		}
	}
	return false
}

// logGeneration logs one generation that reached the AI: how many questions
// were asked for, written, saved and left out (by rule), whether it asked
// twice, its tokens and its time. Never the prompt, the questions, or what
// the files hold. err is nil for one that saved questions, and the error of
// the AI or of the save for one that did not.
func (s *Service) logGeneration(ctx context.Context, workbenchID int64, files int, p plan, o outcome, created int, start time.Time, err error) {
	args := append([]any{"workbench_id", workbenchID, "files", files, "requested", p.count, "created", created}, o.logArgs(start)...)
	if err != nil {
		s.logger.Log(ctx, slog.LevelWarn, "question generation failed", append(args, "error_class", ai.ErrorClass(err))...)
		return
	}
	s.logger.InfoContext(ctx, "questions generated", args...)
}

// logArgs are what the log of an AI job says about how it went: how many
// questions the AI wrote, and why it left some out (by rule), whether it
// asked twice, its tokens, and the time since start.
func (o outcome) logArgs(start time.Time) []any {
	args := []any{"written", o.written, "dropped", o.dropped, "unusable_answers", o.unusable,
		"retried", o.retried, "retry_skipped", o.retrySkipped,
		"input_tokens", o.usage.InputTokens, "output_tokens", o.usage.OutputTokens, "thinking_tokens", o.usage.ThinkingTokens,
		"duration", time.Since(start).Round(time.Millisecond)}
	if o.retryErr != nil {
		args = append(args, "retry_error_class", ai.ErrorClass(o.retryErr))
	}
	return args
}
