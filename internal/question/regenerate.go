package question

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/aytan04/studya/internal/ai"
	"github.com/aytan04/studya/internal/ai/aierr"
	"github.com/aytan04/studya/internal/aigen"
	"github.com/aytan04/studya/internal/db"
	"github.com/aytan04/studya/internal/response"
	"github.com/aytan04/studya/internal/workspace"
)

// Regenerate replaces the question with a new one that the AI writes from
// the workbench's files, and returns it. The owner and editors may.
//
// The new question has the type and difficulty that req names, else the old
// question's. It may test another idea of the materials, or the same idea in
// a clearly different way, but it repeats neither the old question nor any
// other of the workbench. The steps are those of Generate:
//
//  1. The child-row check of the question: 404 "Question not found", or 403.
//  2. The workbench's linked files (usableFiles), as for a generation.
//  3. The question's lock: another regeneration of it runs (409).
//  4. The user's "ai-regenerate" rate limit (429). It comes after the lock,
//     as in Generate, so a double click uses up one regeneration, not two.
//  5. A fresh Gemini copy of each file, and the AI's answer, with one retry
//     when the answer is not usable or repeats a question (write), all in
//     generateBudget. Still nothing usable is a 502, and the old question
//     stays as it was.
//  6. The save, in place (Repository.Replace): only while the question is
//     still as step 1 read it. An edit made meanwhile wins: 409.
func (s *Service) Regenerate(ctx context.Context, userID, id int64, req RegenerateRequest) (QuestionResponse, error) {
	old, err := s.questionFor(ctx, userID, id, workspace.PermEdit)
	if err != nil {
		return QuestionResponse{}, err
	}
	files, err := s.usableFiles(ctx, old.WorkbenchID)
	if err != nil {
		return QuestionResponse{}, err
	}

	unlock, ok, err := s.locks.Lock(ctx, regenerationLockKey(id), regenerationLockTTL)
	if err != nil {
		return QuestionResponse{}, aigen.LockUnavailable(fmt.Errorf("lock question %d: %w", id, err))
	}
	if !ok {
		return QuestionResponse{}, response.Conflict("This question is already being regenerated")
	}
	defer unlock()

	if err := s.limits.Regenerate(ctx, userID); err != nil {
		return QuestionResponse{}, err
	}
	texts, err := s.repo.ListTexts(ctx, old.WorkbenchID)
	if err != nil {
		return QuestionResponse{}, fmt.Errorf("list the questions of workbench %d: %w", old.WorkbenchID, err)
	}

	start := time.Now()
	aiCtx, cancel := context.WithTimeout(ctx, generateBudget)
	defer cancel()
	refs, err := aigen.Copies(aiCtx, s.files, files, s.logger)
	if err != nil {
		return QuestionResponse{}, aierr.Map(ctx, s.logger, err)
	}
	if len(refs) == 0 {
		return QuestionResponse{}, noUsableFiles()
	}
	o, err := s.write(aiCtx, regenerationPlan(old, req), refs, oldFirst(old.Text, texts))
	if err != nil {
		s.logRegeneration(ctx, old, len(refs), o, start, err)
		return QuestionResponse{}, aierr.Map(ctx, s.logger, err)
	}

	// The AI has answered, and its quota is spent: the save has a context of
	// its own, as in Generate.
	//
	// The question changes in place, but a past quiz attempt that answered
	// it still shows it as it was graded: each answer in attempt_answers
	// keeps a copy of its question (migration 00010).
	saveCtx, cancelSave := context.WithTimeout(context.WithoutCancel(ctx), saveTimeout)
	defer cancelSave()
	updated, err := s.repo.Replace(saveCtx, id, userID, old.UpdatedAt, o.round.Items[0])
	switch {
	case errors.Is(err, ErrNotFound):
		err = s.whyNotReplaced(saveCtx, userID, id)
	case err != nil:
		err = fmt.Errorf("save the new question %d: %w", id, err)
	}
	if err != nil {
		s.logRegeneration(ctx, old, len(refs), o, start, err)
		return QuestionResponse{}, err
	}
	s.logRegeneration(ctx, old, len(refs), o, start, nil)
	return toResponse(updated), nil
}

// regenerationPlan is what a regeneration asks the AI for: one question, to
// replace old, of the type and difficulty that req names, else old's, with
// the teacher's wishes. It is in old's language (see buildPrompt).
func regenerationPlan(old db.GetQuestionForUserRow, req RegenerateRequest) plan {
	p := plan{count: 1, types: []Type{Type(old.Type)}, difficulty: old.Difficulty,
		instructions: strings.TrimSpace(req.Instructions), replace: old.Text}
	if req.Type != "" {
		p.types = []Type{Type(req.Type)}
	}
	if req.Difficulty != "" {
		p.difficulty = req.Difficulty
	}
	return p
}

// oldFirst lists the questions that the new one must not repeat: the old
// question first, so that the prompt always names it, then the workbench's
// others (texts, newest first, the old one among them).
func oldFirst(old string, texts []string) []string {
	list := make([]string, 0, len(texts)+1)
	list = append(list, old)
	for _, text := range texts {
		if text != old {
			list = append(list, text)
		}
	}
	return list
}

// whyNotReplaced finds out why the save changed nothing, and returns the
// answer: the question was deleted meanwhile (404), or the user may no
// longer edit it (404 or 403); else it was changed meanwhile, by an edit,
// and that edit wins (409).
func (s *Service) whyNotReplaced(ctx context.Context, userID, id int64) error {
	if _, err := s.questionFor(ctx, userID, id, workspace.PermEdit); err != nil {
		return err
	}
	return response.Conflict("This question was changed while it was being regenerated. Please try again.")
}

// logRegeneration logs one regeneration that reached the AI: the question
// and its workbench, how many files the AI read, how it went, and its time.
// Never a text: not the old question, and not the new one.
func (s *Service) logRegeneration(ctx context.Context, old db.GetQuestionForUserRow, files int, o outcome, start time.Time, err error) {
	args := append([]any{"question_id", old.ID, "workbench_id", old.WorkbenchID, "files", files},
		o.round.LogArgs(o.dropped, o.usage, start)...)
	if err != nil {
		s.logger.WarnContext(ctx, "question regeneration failed", append(args, "error_class", ai.ErrorClass(err))...)
		return
	}
	s.logger.InfoContext(ctx, "question regenerated", args...)
}
