package question

import (
	"context"
	"log/slog"
	"time"

	"github.com/aytan04/studya/internal/ai"
	"github.com/aytan04/studya/internal/aigen"
)

// The AI part of a generation: the call of the model, and the one retry
// (aigen.AskTwice). The Gemini copies of the files are aigen.Copies.

// generateBudget is the time for the copies and the AI's answers (the
// retry's too) together, in a generation and in a regeneration. The routes'
// write deadline (writeDeadline) is longer, and so are the locks
// (generationLockTTL, regenerationLockTTL).
const generateBudget = 90 * time.Second

// outcome is what the AI part gave: the questions to save, and what
// happened, for the log.
type outcome struct {
	round   aigen.Round[Question] // the questions kept, normalized, in the AI's order; and how the calls went
	dropped map[string]int        // why the others were left out, by rule name
	usage   ai.Usage              // the tokens of all the calls
}

// write asks the AI for p.count questions, and keeps those that can be
// saved (accept): those that follow the rules and repeat no question of the
// workbench (existing, newest first) or of this generation.
//
// When fewer are kept than asked for, or the answer could not be used at
// all, it asks once more, for the missing number only, with the questions
// kept so far added to those not to repeat. Never more than once. When the
// second call fails, the first call's questions are kept, if there are any.
// With no question at all in the end, the error is ai.ErrInvalidOutput. (See
// aigen.AskTwice.)
func (s *Service) write(ctx context.Context, p plan, refs []ai.FileRef, existing []string) (outcome, error) {
	o := outcome{dropped: map[string]int{}}
	seen := make(map[string]string, len(existing))
	for _, text := range existing {
		seen[dedupKey(text)] = "already_exists"
	}
	ask := func(ctx context.Context, count int, kept []Question) ([]Question, error) {
		return s.ask(ctx, p, refs, count, append(texts(kept), existing...), &o.usage)
	}
	keep := func(written []Question, limit int) []Question {
		return accept(written, p, seen, limit, o.dropped)
	}
	var err error
	o.round, err = aigen.AskTwice(ctx, p.count, ask, keep)
	return o, err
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

// texts are the texts of the questions, in their order.
func texts(qs []Question) []string {
	list := make([]string, 0, len(qs))
	for _, q := range qs {
		list = append(list, q.Text)
	}
	return list
}

// logGeneration logs one generation that reached the AI: how many questions
// were asked for, written, saved and left out (by rule), whether it asked
// twice, its tokens and its time. Never the prompt, the questions, or what
// the files hold. err is nil for one that saved questions, and the error of
// the AI or of the save for one that did not.
func (s *Service) logGeneration(ctx context.Context, workbenchID int64, files int, p plan, o outcome, created int, start time.Time, err error) {
	args := append([]any{"workbench_id", workbenchID, "files", files, "requested", p.count, "created", created},
		o.round.LogArgs(o.dropped, o.usage, start)...)
	if err != nil {
		s.logger.Log(ctx, slog.LevelWarn, "question generation failed", append(args, "error_class", ai.ErrorClass(err))...)
		return
	}
	s.logger.InfoContext(ctx, "questions generated", args...)
}
