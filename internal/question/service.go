// Package question serves the questions of a workbench: the AI writes them
// from the workbench's files (POST /questions), or writes one anew (POST
// /questions/:id/regenerate); the workspace's members list, edit and delete
// them, and download them as a PDF (GET /questions/export/pdf).
//
// Every route names a workbench or a question by its own id, and uses the
// child-row pattern (see workspace.CheckRole): one query finds the row and
// the caller's role together, so a row that does not exist and one in
// another workspace get the same 404.
package question

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"time"

	"github.com/aytan04/studya/internal/ai"
	"github.com/aytan04/studya/internal/ai/aierr"
	"github.com/aytan04/studya/internal/db"
	"github.com/aytan04/studya/internal/pdfexport"
	"github.com/aytan04/studya/internal/resource"
	"github.com/aytan04/studya/internal/response"
	"github.com/aytan04/studya/internal/workbench"
	"github.com/aytan04/studya/internal/workspace"
)

// Repository is what the service needs from the database, so tests can pass
// a fake. A workbench it cannot find, or the user may not reach, comes back
// as workbench.ErrNotFound; a question as ErrNotFound.
type Repository interface {
	GetWorkbenchForUser(ctx context.Context, workbenchID, userID int64) (db.GetWorkbenchForUserRow, error)
	ListFilesForAI(ctx context.Context, workbenchID int64) ([]resource.Resource, error)
	// ListTexts returns the texts of the workbench's questions, newest first.
	ListTexts(ctx context.Context, workbenchID int64) ([]string, error)
	CreateMany(ctx context.Context, workbenchID, workspaceID, userID int64, qs []Question) ([]db.Question, error)
	List(ctx context.Context, workbenchID int64) ([]db.Question, error)
	GetForUser(ctx context.Context, id, userID int64) (db.GetQuestionForUserRow, error)
	Update(ctx context.Context, id, userID int64, q Question) (db.Question, error)
	// Replace writes q over the question, in place, only while its
	// updated_at is still updatedAt; else ErrNotFound.
	Replace(ctx context.Context, id, userID int64, updatedAt time.Time, q Question) (db.Question, error)
	Delete(ctx context.Context, id, userID int64) error
	// GetWorkbenchForExport finds the workbench with its workspace's name
	// and the user's role.
	GetWorkbenchForExport(ctx context.Context, workbenchID, userID int64) (db.GetWorkbenchForExportRow, error)
	// ListForExport returns the first limit questions of the workbench,
	// oldest first; each row holds how many the workbench has in all.
	ListForExport(ctx context.Context, workbenchID int64, limit int) ([]db.ListQuestionsForExportRow, error)
}

// GeminiFiles gives a fresh Gemini copy of a resource's file:
// resource.Service is one. Tests pass a fake.
type GeminiFiles interface {
	EnsureGeminiFile(ctx context.Context, res resource.Resource) (ai.FileRef, error)
}

const (
	// maxFiles is the most files one generation reads. Each file goes to the
	// AI whole, and the free tier limits the tokens per minute.
	maxFiles = 10
	// saveTimeout is the time for the save, after the AI has answered.
	saveTimeout = 10 * time.Second
)

// Limits are the rate limits that the service counts itself, once a request
// has passed its own checks (see ratelimit.Builder.ForUser). Each counts one
// request of the user, and returns a 429 when the user is over its limit. A
// nil one counts nothing.
type Limits struct {
	Generate   func(ctx context.Context, userID int64) error // "ai-generate": POST /questions
	Regenerate func(ctx context.Context, userID int64) error // "ai-regenerate": POST /questions/:id/regenerate
	Export     func(ctx context.Context, userID int64) error // "export": GET /questions/export/pdf
}

// Service serves questions. Every method checks access first.
type Service struct {
	repo   Repository
	files  GeminiFiles
	gen    ai.Generator
	locks  Locker
	limits Limits
	logger *slog.Logger
	// now is the clock, for the date in a PDF, and makePDF makes the PDF:
	// tests change them.
	now     func() time.Time
	makePDF func(context.Context, pdfexport.QuestionSet) ([]byte, error)
}

// NewService returns the service. gen is the AI model that every feature
// shares (see ai.WithConcurrencyLimit); with a nil gen, Generate and
// Regenerate answer 503.
func NewService(repo Repository, files GeminiFiles, gen ai.Generator, locks Locker, limits Limits, logger *slog.Logger) *Service {
	if gen == nil {
		gen = noModel{}
	}
	none := func(context.Context, int64) error { return nil }
	if limits.Generate == nil {
		limits.Generate = none
	}
	if limits.Regenerate == nil {
		limits.Regenerate = none
	}
	if limits.Export == nil {
		limits.Export = none
	}
	return &Service{repo: repo, files: files, gen: gen, locks: locks, limits: limits, logger: logger,
		now: time.Now, makePDF: pdfexport.Questions}
}

// Generate asks the AI for questions from the files linked to the workbench,
// saves them, and returns them in the order the AI wrote them. The owner and
// editors may.
//
// The cheap checks come first, so a request that cannot work spends none of
// the free tier's few AI calls, and none of the user's generations:
//
//  1. The child-row check: 404 "Workbench not found", or 403.
//  2. The linked files (usableFiles): none (400); some still pending or
//     processing (409); the failed ones are left out, and none left (400),
//     or more than maxFiles left (400).
//  3. The workbench's lock (Locker): another generation of it runs (409). It
//     stops a double click from asking the AI twice.
//  4. The user's "ai-generate" rate limit (429). It comes after the lock, so
//     a double click uses up one generation, not two.
//  5. A fresh Gemini copy of each file (copies), copyWorkers at a time.
//  6. The AI's answer, and at most one retry (write). Each call waits for
//     one of the server's few places for AI calls (ai.WithConcurrencyLimit).
//
// Steps 5 and 6 have generateBudget together. Every error of the AI has its
// answer (aierr.Map); then nothing is saved. Created may be lower than
// requested: the AI gave too few good questions, which is no error.
func (s *Service) Generate(ctx context.Context, userID int64, req GenerateRequest) (GenerateResponse, error) {
	w, err := s.workbenchFor(ctx, userID, req.WorkbenchID, workspace.PermEdit)
	if err != nil {
		return GenerateResponse{}, err
	}
	p, err := newPlan(req)
	if err != nil {
		return GenerateResponse{}, err
	}
	files, err := s.usableFiles(ctx, w.ID)
	if err != nil {
		return GenerateResponse{}, err
	}

	unlock, ok, err := s.locks.Lock(ctx, generationLockKey(w.ID), generationLockTTL)
	if err != nil {
		return GenerateResponse{}, lockUnavailable(fmt.Errorf("lock workbench %d: %w", w.ID, err))
	}
	if !ok {
		return GenerateResponse{}, response.Conflict("Questions are already being generated for this workbench")
	}
	defer unlock()

	if err := s.limits.Generate(ctx, userID); err != nil {
		return GenerateResponse{}, err
	}
	// Read under the lock: no other generation adds to them meanwhile.
	existing, err := s.repo.ListTexts(ctx, w.ID)
	if err != nil {
		return GenerateResponse{}, fmt.Errorf("list the questions of workbench %d: %w", w.ID, err)
	}

	start := time.Now()
	aiCtx, cancel := context.WithTimeout(ctx, generateBudget)
	defer cancel()
	refs, err := s.copies(aiCtx, files)
	if err != nil {
		return GenerateResponse{}, aierr.Map(ctx, s.logger, err)
	}
	if len(refs) == 0 {
		return GenerateResponse{}, noUsableFiles()
	}
	o, err := s.write(aiCtx, p, refs, existing)
	if err != nil {
		s.logGeneration(ctx, w.ID, len(refs), p, o, 0, start, err)
		return GenerateResponse{}, aierr.Map(ctx, s.logger, err)
	}

	// The AI has answered, and its quota is spent: the save has a context of
	// its own, so a client that has gone away finds the questions later.
	saveCtx, cancelSave := context.WithTimeout(context.WithoutCancel(ctx), saveTimeout)
	defer cancelSave()
	rows, err := s.repo.CreateMany(saveCtx, w.ID, w.WorkspaceID, userID, o.questions)
	if err != nil {
		s.logGeneration(ctx, w.ID, len(refs), p, o, 0, start, err)
		return GenerateResponse{}, workbenchNotFound(fmt.Errorf("save the questions of workbench %d: %w", w.ID, err))
	}
	s.logGeneration(ctx, w.ID, len(refs), p, o, len(rows), start, nil)
	return GenerateResponse{Requested: p.count, Created: len(rows), Questions: toResponses(rows)}, nil
}

// List returns the questions of the workbench, oldest first. Any member may
// see them, with their correct answers: this is the workbench's question
// bank. The quizzes of day 15 hide the answers while a member answers them.
// With none, the list is empty, not nil, so it goes out as [].
func (s *Service) List(ctx context.Context, userID, workbenchID int64) ([]QuestionResponse, error) {
	if _, err := s.workbenchFor(ctx, userID, workbenchID, workspace.PermView); err != nil {
		return nil, err
	}
	rows, err := s.repo.List(ctx, workbenchID)
	if err != nil {
		return nil, fmt.Errorf("list the questions of workbench %d: %w", workbenchID, err)
	}
	return toResponses(rows), nil
}

// Update changes the fields of the question that req holds, and returns the
// question. The owner and editors may. The question that results goes
// through Normalize, the rules for the AI's questions too, with any of the
// three types allowed: when it breaks one, nothing changes, and the answer
// is a 400 that says which. A request with no field is a 400 "Nothing to
// update", as in settings; it comes after the access check, so an outsider
// still gets the 404.
func (s *Service) Update(ctx context.Context, userID, id int64, req UpdateRequest) (QuestionResponse, error) {
	row, err := s.questionFor(ctx, userID, id, workspace.PermEdit)
	if err != nil {
		return QuestionResponse{}, err
	}
	if req.empty() {
		return QuestionResponse{}, response.BadRequest("Nothing to update")
	}
	q := Question{
		Type:          Type(row.Type),
		Difficulty:    row.Difficulty,
		Text:          row.Text,
		Options:       OptionsOf(row.Options),
		CorrectAnswer: row.CorrectAnswer,
		Explanation:   row.Explanation,
	}
	if req.Type != nil {
		q.Type = Type(*req.Type)
	}
	if req.Difficulty != nil {
		q.Difficulty = *req.Difficulty
	}
	if req.Text != nil {
		q.Text = *req.Text
	}
	if req.Options != nil {
		q.Options = req.Options
	}
	if req.CorrectAnswer != nil {
		q.CorrectAnswer = *req.CorrectAnswer
	}
	if req.Explanation != nil {
		q.Explanation = *req.Explanation
	}
	q, err = Normalize(q, AllTypes)
	var bad *InvalidError
	if errors.As(err, &bad) {
		return QuestionResponse{}, response.BadRequest(bad.Message)
	}
	if err != nil {
		return QuestionResponse{}, err
	}
	updated, err := s.repo.Update(ctx, id, userID, q)
	if err != nil {
		return QuestionResponse{}, questionNotFound(fmt.Errorf("update question %d: %w", id, err))
	}
	return toResponse(updated), nil
}

// Delete deletes the question. The owner and editors may. Quizzes lose it
// (ON DELETE CASCADE); past quiz attempts keep their answers to it, each with
// a copy of the question (ON DELETE SET NULL).
func (s *Service) Delete(ctx context.Context, userID, id int64) error {
	if _, err := s.questionFor(ctx, userID, id, workspace.PermEdit); err != nil {
		return err
	}
	if err := s.repo.Delete(ctx, id, userID); err != nil {
		return questionNotFound(fmt.Errorf("delete question %d: %w", id, err))
	}
	return nil
}

// usableFiles returns the linked files that the AI reads: those whose
// processing is over, without the failed ones (their file could not be
// read). Images ('skipped') are read by the AI as they are.
func (s *Service) usableFiles(ctx context.Context, workbenchID int64) ([]resource.Resource, error) {
	files, err := s.repo.ListFilesForAI(ctx, workbenchID)
	if err != nil {
		return nil, fmt.Errorf("list the files of workbench %d: %w", workbenchID, err)
	}
	if len(files) == 0 {
		return nil, response.BadRequest("Link at least one resource to this workbench first")
	}
	usable := make([]resource.Resource, 0, len(files))
	for _, f := range files {
		// The extraction_status values of the resources table.
		switch f.ExtractionStatus {
		case "pending", "processing":
			return nil, response.Conflict("Some files are still being processed. Try again in a moment.")
		case "failed":
			continue
		}
		usable = append(usable, f)
	}
	if len(usable) == 0 {
		return nil, noUsableFiles()
	}
	if len(usable) > maxFiles {
		return nil, response.BadRequest(fmt.Sprintf("Question generation uses at most %d files. Unlink some files first.", maxFiles))
	}
	return usable, nil
}

// noUsableFiles is the 400 for a workbench whose linked files the AI cannot
// read: all of them failed, or were left out.
func noUsableFiles() error {
	return response.BadRequest("None of the linked files could be read")
}

// lockUnavailable is the 503 for a lock that Redis cannot give, because it
// does not answer. The lock fails closed, as the token blocklist does:
// without it, two clicks could ask the AI twice.
func lockUnavailable(err error) error {
	return &response.AppError{Status: http.StatusServiceUnavailable, Message: "Service temporarily unavailable", Err: err}
}

// workbenchFor is the child-row check of a workbench (see
// workspace.CheckRole), as workbench.Service does it: a workbench that does
// not exist, and one in a workspace the user is not in, are the same 404.
func (s *Service) workbenchFor(ctx context.Context, userID, workbenchID int64, p workspace.Permission) (db.GetWorkbenchForUserRow, error) {
	w, err := s.repo.GetWorkbenchForUser(ctx, workbenchID, userID)
	if err != nil {
		return db.GetWorkbenchForUserRow{}, workbenchNotFound(fmt.Errorf("get workbench %d for user %d: %w", workbenchID, userID, err))
	}
	if err := workspace.CheckRole(workspace.Role(w.Role), p); err != nil {
		return db.GetWorkbenchForUserRow{}, err
	}
	return w, nil
}

// questionFor is the child-row check of a question, through its workbench.
func (s *Service) questionFor(ctx context.Context, userID, id int64, p workspace.Permission) (db.GetQuestionForUserRow, error) {
	q, err := s.repo.GetForUser(ctx, id, userID)
	if err != nil {
		return db.GetQuestionForUserRow{}, questionNotFound(fmt.Errorf("get question %d for user %d: %w", id, userID, err))
	}
	if err := workspace.CheckRole(workspace.Role(q.Role), p); err != nil {
		return db.GetQuestionForUserRow{}, err
	}
	return q, nil
}

// workbenchNotFound turns workbench.ErrNotFound into the 404 the client
// gets, and returns any other error as it is, for a 500.
func workbenchNotFound(err error) error {
	if errors.Is(err, workbench.ErrNotFound) {
		return response.NotFound("Workbench not found")
	}
	return err
}

// questionNotFound turns ErrNotFound into the 404 the client gets, and
// returns any other error as it is, for a 500.
func questionNotFound(err error) error {
	if errors.Is(err, ErrNotFound) {
		return response.NotFound("Question not found")
	}
	return err
}

// noModel is the Generator of a server without an AI model: every call is
// ai.ErrNotConfigured, as on ai.Gemini without a key.
type noModel struct{}

func (noModel) GenerateText(context.Context, ai.Request) (string, error) {
	return "", ai.ErrNotConfigured
}

func (noModel) GenerateJSON(context.Context, ai.Request, *ai.Schema, any) error {
	return ai.ErrNotConfigured
}
