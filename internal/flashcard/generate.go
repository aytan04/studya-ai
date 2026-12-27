package flashcard

import (
	"context"
	"strconv"
	"strings"
	"time"

	"github.com/aytan04/studya/internal/ai"
	"github.com/aytan04/studya/internal/aigen"
)

// The AI part of a generation: the call of the model, and the one retry
// (aigen.AskTwice). The Gemini copies of the files are aigen.Copies.

const (
	// generateBudget is the time for the copies and the AI's answers (the
	// retry's too) together. The route's write deadline (writeDeadline) is
	// longer, and so is the lock (generationLockTTL).
	generateBudget = 90 * time.Second
	// saveTimeout is the time for the save, after the AI has answered.
	saveTimeout = 10 * time.Second
	// generationLockTTL is the longest the lock of a generation lasts. A job
	// gives its lock back when it ends: the expiry only frees a lock whose
	// server stopped in the middle. It is longer than generateBudget and
	// saveTimeout together, so it never expires while its job runs.
	generationLockTTL = 3 * time.Minute
)

// generationLockKey is the name of the lock of a user's generation in a
// workspace: one at a time, so that a double click does not ask the AI
// twice. Other users of the workspace may generate at the same time.
func generationLockKey(workspaceID, userID int64) string {
	return "ai:gen:flashcards:workspace:" + strconv.FormatInt(workspaceID, 10) + ":user:" + strconv.FormatInt(userID, 10)
}

// outcome is what the AI part gave: the cards to save, the model's title and
// description, and what happened, for the log.
type outcome struct {
	round       aigen.Round[Card] // the cards kept, normalized, in the AI's order; and how the calls went
	dropped     map[string]int    // why the others were left out, by rule name
	usage       ai.Usage          // the tokens of all the calls
	title       string            // the first title that an answer held; "": none
	description string            // the first description that an answer held; "": none
}

// write asks the AI for p.count cards, and keeps those that can be saved
// (accept): those that follow the rules, and repeat no front of this
// generation. When fewer are kept than asked for, or the answer could not be
// used at all, it asks once more, for the missing number only, with the
// fronts kept so far as the cards not to repeat (see aigen.AskTwice).
func (s *Service) write(ctx context.Context, p plan, refs []ai.FileRef) (outcome, error) {
	o := outcome{dropped: map[string]int{}}
	seen := map[string]bool{}
	ask := func(ctx context.Context, count int, kept []Card) ([]Card, error) {
		a, err := s.ask(ctx, p, refs, count, fronts(kept), &o.usage)
		if err != nil {
			return nil, err
		}
		if o.title == "" {
			o.title = strings.TrimSpace(a.Title)
		}
		if o.description == "" {
			o.description = strings.TrimSpace(a.Description)
		}
		return a.Cards, nil
	}
	keep := func(written []Card, limit int) []Card {
		return accept(written, seen, limit, o.dropped)
	}
	var err error
	o.round, err = aigen.AskTwice(ctx, p.count, ask, keep)
	return o, err
}

// ask makes one call of the model, for count cards. The answer's cards are
// not checked yet: see accept.
func (s *Service) ask(ctx context.Context, p plan, refs []ai.FileRef, count int, doNotRepeat []string, usage *ai.Usage) (answer, error) {
	t := float32(temperature)
	var out answer
	err := s.gen.GenerateJSON(ctx, ai.Request{
		System:          systemInstruction,
		Prompt:          buildPrompt(p, count, doNotRepeat),
		FileURIs:        refs,
		Temperature:     &t,
		MaxOutputTokens: maxOutputTokens,
		Usage:           usage,
	}, responseSchema(), &out)
	if err != nil {
		// An answer that cannot be used counts for nothing: not even the
		// cards that json.Unmarshal filled in before it found the mistake.
		return answer{}, err
	}
	return out, nil
}

// logGeneration logs one generation that reached the AI: its workspace, how
// many files the AI read, how many cards were asked for, written, saved and
// left out (by rule), whether it asked twice, its tokens and its time. Never
// the prompt, the cards, the title or what the files hold. err is nil for
// one that saved a set, and the error of the AI or of the save for one that
// did not.
func (s *Service) logGeneration(ctx context.Context, workspaceID int64, files int, p plan, o outcome, created int, start time.Time, err error) {
	args := append([]any{"workspace_id", workspaceID, "files", files, "requested", p.count, "created", created},
		o.round.LogArgs(o.dropped, o.usage, start)...)
	if err != nil {
		s.logger.WarnContext(ctx, "flashcard generation failed", append(args, "error_class", ai.ErrorClass(err))...)
		return
	}
	s.logger.InfoContext(ctx, "flashcards generated", args...)
}
