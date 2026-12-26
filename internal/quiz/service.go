// Package quiz serves the quizzes of a workspace: lists of the workspace's
// questions, in an order, that its members answer. The owner and editors
// make and delete quizzes; every member sees them.
//
// Create and List name a workspace, and check access with Access.Require.
// The routes with /:id name a quiz by its own id, and use the child-row
// pattern (see workspace.CheckRole): one query finds the quiz and the
// caller's role together, so a quiz that does not exist and one in another
// workspace get the same 404 "Quiz not found".
package quiz

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/aytan04/studya/internal/db"
	"github.com/aytan04/studya/internal/response"
	"github.com/aytan04/studya/internal/workspace"
)

// Repository is what the service needs from the database, so tests can pass
// a fake. A quiz it cannot find, or the user may not reach, comes back as
// ErrNotFound; a membership as workspace.ErrNotMember.
type Repository interface {
	workspace.MembershipReader
	// Create makes the quiz with its questions, in the order of questionIDs,
	// in one transaction, and returns it with its questions. A question id
	// that is not the workspace's is ErrInvalidQuestions; a workspace that
	// the user may no longer edit is workspace.ErrNotFound.
	Create(ctx context.Context, workspaceID, userID int64, title string, questionIDs []int64) (db.Quiz, []db.ListQuizQuestionsRow, error)
	// List returns the workspace's quizzes, newest first, with the user's
	// attempts at each.
	List(ctx context.Context, workspaceID, userID int64) ([]db.ListQuizzesRow, error)
	GetForUser(ctx context.Context, id, userID int64) (db.GetQuizForUserRow, error)
	// Questions returns the quiz's questions in their order.
	Questions(ctx context.Context, quizID int64) ([]db.ListQuizQuestionsRow, error)
	Delete(ctx context.Context, id, userID int64) error
	// Submit saves the user's attempt at the quiz in one transaction. It
	// gives the quiz's questions, in their order, to grade, and saves the
	// attempt that grade returns, each answer with a copy of its question.
	// An error of grade comes back as it is, and then nothing is saved. A
	// quiz that is gone, or a user no longer in its workspace, is
	// ErrNotFound.
	Submit(ctx context.Context, quizID, userID int64, grade func([]Question) (Graded, error)) (db.QuizAttempt, []db.AttemptAnswer, error)
	// ListAttempts returns the attempts at the quiz, newest first, a page at
	// a time: only the user's own when userID is set, everyone's when it is
	// nil.
	ListAttempts(ctx context.Context, quizID int64, userID *int64, limit, offset int) ([]db.ListAttemptsRow, error)
	// GetAttemptForUser finds the attempt at the quiz, with the user's role
	// in the quiz's workspace: ErrNotFound when there is no such quiz or the
	// user is not in its workspace, ErrAttemptNotFound when the attempt is
	// not one of the quiz's.
	GetAttemptForUser(ctx context.Context, quizID, attemptID, userID int64) (db.QuizAttempt, workspace.Role, error)
	// AttemptAnswers returns the attempt's answers in the quiz's order.
	AttemptAnswers(ctx context.Context, attemptID int64) ([]db.AttemptAnswer, error)
}

// defaultPageSize is how many attempts a page of ListAttempts holds when the
// request names no limit.
const defaultPageSize = 20

// Limits are the rate limits that the service counts itself, once a request
// has passed its own checks (see ratelimit.Builder.ForUser). It counts one
// request of the user, and returns a 429 when the user is over the limit. A
// nil one counts nothing.
type Limits struct {
	Attempt func(ctx context.Context, userID int64) error // "quiz-attempt": POST /quizzes/:id/attempts
}

// Service serves quizzes. Every method checks access first.
type Service struct {
	repo   Repository
	access *workspace.Access
	limits Limits
}

func NewService(repo Repository, limits Limits) *Service {
	if limits.Attempt == nil {
		limits.Attempt = func(context.Context, int64) error { return nil }
	}
	return &Service{repo: repo, access: workspace.NewAccess(repo), limits: limits}
}

// Create makes a quiz in the workspace from questions of its workbenches, in
// the order of req.QuestionIDs, with the user as its creator, and returns it
// as Get does, without the answers. The owner and editors may.
//
// Require comes first, so an outsider learns nothing from a bad title or
// bad ids. Then the title, trimmed, must not be empty, and no id may come
// twice. An id that does not exist, and one of another workspace, get the
// same 400, and nothing is made.
func (s *Service) Create(ctx context.Context, userID int64, req CreateRequest) (QuizResponse, error) {
	if _, err := s.access.Require(ctx, userID, req.WorkspaceID, workspace.PermEdit); err != nil {
		return QuizResponse{}, err
	}
	title := strings.TrimSpace(req.Title)
	if title == "" {
		return QuizResponse{}, response.BadRequest("Title cannot be empty")
	}
	if hasRepeats(req.QuestionIDs) {
		return QuizResponse{}, response.BadRequest("Each question can be in a quiz only once")
	}
	quiz, questions, err := s.repo.Create(ctx, req.WorkspaceID, userID, title, req.QuestionIDs)
	switch {
	case errors.Is(err, ErrInvalidQuestions):
		// The same answer for an id that does not exist and one of another
		// workspace: the client must not learn which ids exist elsewhere.
		return QuizResponse{}, response.BadRequest("Some questions do not exist in this workspace")
	case errors.Is(err, workspace.ErrNotFound):
		return QuizResponse{}, response.NotFound("Workspace not found")
	case err != nil:
		return QuizResponse{}, fmt.Errorf("create a quiz in workspace %d: %w", req.WorkspaceID, err)
	}
	return toResponse(quiz, questions, false), nil
}

// List returns the quizzes of the workspace, newest first, each with the
// user's own attempts at it. Any member may see them. With none, the list
// is empty, not nil, so it goes out as [].
func (s *Service) List(ctx context.Context, userID, workspaceID int64) ([]QuizSummary, error) {
	if _, err := s.access.Require(ctx, userID, workspaceID, workspace.PermView); err != nil {
		return nil, err
	}
	rows, err := s.repo.List(ctx, workspaceID, userID)
	if err != nil {
		return nil, fmt.Errorf("list the quizzes of workspace %d: %w", workspaceID, err)
	}
	return toSummaries(rows), nil
}

// Get returns the quiz with its questions in their order. Any member may see
// it, without the correct answers and the explanations: what a student sees
// while answering. withAnswers adds them, for the owner and editors only: a
// member who asks for them gets 403.
func (s *Service) Get(ctx context.Context, userID, id int64, withAnswers bool) (QuizResponse, error) {
	p := workspace.PermView
	if withAnswers {
		p = workspace.PermEdit
	}
	row, err := s.get(ctx, userID, id, p)
	if err != nil {
		return QuizResponse{}, err
	}
	questions, err := s.repo.Questions(ctx, id)
	if err != nil {
		return QuizResponse{}, fmt.Errorf("list the questions of quiz %d: %w", id, err)
	}
	quiz := db.Quiz{ID: row.ID, WorkspaceID: row.WorkspaceID, Title: row.Title, CreatedByID: row.CreatedByID, CreatedAt: row.CreatedAt}
	return toResponse(quiz, questions, withAnswers), nil
}

// Delete deletes the quiz, and with it every member's attempts at it. Its
// questions stay. The owner and editors may.
func (s *Service) Delete(ctx context.Context, userID, id int64) error {
	if _, err := s.get(ctx, userID, id, workspace.PermEdit); err != nil {
		return err
	}
	if err := s.repo.Delete(ctx, id, userID); err != nil {
		return notFound(fmt.Errorf("delete quiz %d: %w", id, err))
	}
	return nil
}

// Submit grades the user's answers to the quiz, saves the attempt, and
// returns it with every answer marked right or wrong, as GetAttempt does.
// Any member may take a quiz, again and again: 60 attempts an hour.
//
//  1. The child-row check: 404 "Quiz not found".
//  2. The user's "quiz-attempt" rate limit (429). It comes after the check,
//     so a 404 uses none of it.
//  3. In one transaction (see Repository.Submit): the quiz's questions as
//     they are now, graded by gradeAttempt, which refuses an empty quiz, an
//     answer to a question that is not in it, and two answers to one
//     question (400). Then nothing is saved.
func (s *Service) Submit(ctx context.Context, userID, quizID int64, req SubmitRequest) (AttemptResult, error) {
	if _, err := s.get(ctx, userID, quizID, workspace.PermView); err != nil {
		return AttemptResult{}, err
	}
	if err := s.limits.Attempt(ctx, userID); err != nil {
		return AttemptResult{}, err
	}
	attempt, answers, err := s.repo.Submit(ctx, quizID, userID, func(questions []Question) (Graded, error) {
		return gradeAttempt(questions, req.Answers)
	})
	if err != nil {
		// gradeAttempt's 400s come back as they are, inside the wrap.
		return AttemptResult{}, notFound(fmt.Errorf("save an attempt at quiz %d: %w", quizID, err))
	}
	return toAttemptResult(attempt, answers), nil
}

// ListAttempts returns attempts at the quiz, newest first, a page at a time:
// q.Limit of them (20 when it is 0), after the first q.Offset. Every member
// sees their own attempts. With q.All, the owner and editors see everyone's,
// each with the name of its user: a member who asks for all gets 403. With
// none, the list is empty, not nil, so it goes out as [].
func (s *Service) ListAttempts(ctx context.Context, userID, quizID int64, q AttemptsQuery) ([]AttemptSummary, error) {
	p := workspace.PermView
	if q.All {
		p = workspace.PermEdit
	}
	if _, err := s.get(ctx, userID, quizID, p); err != nil {
		return nil, err
	}
	var only *int64
	if !q.All {
		only = &userID
	}
	limit := q.Limit
	if limit == 0 {
		limit = defaultPageSize
	}
	rows, err := s.repo.ListAttempts(ctx, quizID, only, limit, q.Offset)
	if err != nil {
		return nil, fmt.Errorf("list the attempts at quiz %d: %w", quizID, err)
	}
	return toAttemptSummaries(rows), nil
}

// GetAttempt returns one attempt at the quiz with its graded answers, built
// only from the attempt's copies of its questions. A member may see their
// own attempts; the owner and editors may see anyone's.
//
// One query checks the quiz, the user's place in its workspace, and that
// the attempt is one of the quiz's (see Repository.GetAttemptForUser). A
// quiz the user may not reach is 404 "Quiz not found". An attempt that is
// not one of the quiz's, and someone else's attempt asked for by a member,
// are 404 "Attempt not found", the same as an attempt that does not exist:
// a member must not learn that it exists.
func (s *Service) GetAttempt(ctx context.Context, userID, quizID, attemptID int64) (AttemptResult, error) {
	attempt, role, err := s.repo.GetAttemptForUser(ctx, quizID, attemptID, userID)
	switch {
	case errors.Is(err, ErrAttemptNotFound):
		return AttemptResult{}, response.NotFound("Attempt not found")
	case err != nil:
		return AttemptResult{}, notFound(fmt.Errorf("get attempt %d of quiz %d for user %d: %w", attemptID, quizID, userID, err))
	}
	if err := workspace.CheckRole(role, workspace.PermView); err != nil {
		return AttemptResult{}, err
	}
	if attempt.UserID != userID && !role.Can(workspace.PermEdit) {
		return AttemptResult{}, response.NotFound("Attempt not found")
	}
	answers, err := s.repo.AttemptAnswers(ctx, attempt.ID)
	if err != nil {
		return AttemptResult{}, fmt.Errorf("list the answers of attempt %d: %w", attempt.ID, err)
	}
	return toAttemptResult(attempt, answers), nil
}

// get is the child-row check (see workspace.CheckRole): it finds the quiz
// with the user's role in its workspace, then checks that the role may do
// p. A quiz that does not exist, and one in a workspace the user is not in,
// are the same 404.
func (s *Service) get(ctx context.Context, userID, id int64, p workspace.Permission) (db.GetQuizForUserRow, error) {
	q, err := s.repo.GetForUser(ctx, id, userID)
	if err != nil {
		return db.GetQuizForUserRow{}, notFound(fmt.Errorf("get quiz %d for user %d: %w", id, userID, err))
	}
	if err := workspace.CheckRole(workspace.Role(q.Role), p); err != nil {
		return db.GetQuizForUserRow{}, err
	}
	return q, nil
}

// notFound turns ErrNotFound into the 404 the client gets, and returns any
// other error as it is, for a 500.
func notFound(err error) error {
	if errors.Is(err, ErrNotFound) {
		return response.NotFound("Quiz not found")
	}
	return err
}

// hasRepeats reports whether some id comes more than once.
func hasRepeats(ids []int64) bool {
	seen := make(map[int64]bool, len(ids))
	for _, id := range ids {
		if seen[id] {
			return true
		}
		seen[id] = true
	}
	return false
}
