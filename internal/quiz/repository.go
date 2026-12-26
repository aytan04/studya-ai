package quiz

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/aytan04/studya/internal/database"
	"github.com/aytan04/studya/internal/db"
	"github.com/aytan04/studya/internal/workspace"
)

// The repository's errors. The service turns each into the answer the client
// gets.
var (
	// ErrNotFound: there is no such quiz, or the user is not in its
	// workspace, or a write found none it may change. All look the same.
	ErrNotFound = errors.New("quiz not found")
	// ErrInvalidQuestions: Create got a question id that does not exist, or
	// that is a question of another workspace.
	ErrInvalidQuestions = errors.New("some question ids are not questions of the workspace")
	// ErrAttemptNotFound: the quiz is there, and the user is in its
	// workspace, but there is no such attempt at this quiz.
	ErrAttemptNotFound = errors.New("attempt not found")
)

// queriesRepository is the Repository on the sqlc queries.
type queriesRepository struct {
	conn database.Conn // for transactions
	q    *db.Queries   // on conn, for everything else
}

// NewRepository returns the Repository on conn: the connection pool, or in
// tests a transaction, inside which Create uses a savepoint.
func NewRepository(conn database.Conn) Repository {
	return queriesRepository{conn: conn, q: db.New(conn)}
}

func (r queriesRepository) GetMembership(ctx context.Context, workspaceID, userID int64) (workspace.Role, error) {
	role, err := r.q.GetMembership(ctx, db.GetMembershipParams{WorkspaceID: workspaceID, UserID: userID})
	return workspace.Role(role), noRowsAs(err, workspace.ErrNotMember)
}

// Create makes the quiz with its questions in one transaction: all of it
// happens, or none of it. questionIDs must hold each id once (the service
// refuses a repeat).
//
//  1. CreateQuiz inserts the quiz, only while the user may edit the
//     workspace: the rule again, in SQL. No row: the workspace was deleted,
//     or the user's role was taken away, since the service checked it, so
//     workspace.ErrNotFound.
//  2. AddQuizQuestions puts the questions in it, in the order of
//     questionIDs, but only those of the workspace. Fewer rows than ids: some
//     id was wrong, so ErrInvalidQuestions, and the transaction is undone:
//     no quiz is left without its questions.
//  3. The quiz's questions come back in their order, as GET /quizzes/:id
//     gives them.
func (r queriesRepository) Create(ctx context.Context, workspaceID, userID int64, title string, questionIDs []int64) (db.Quiz, []db.ListQuizQuestionsRow, error) {
	var (
		quiz      db.Quiz
		questions []db.ListQuizQuestionsRow
	)
	err := database.WithTx(ctx, r.conn, func(q *db.Queries) error {
		var err error
		quiz, err = q.CreateQuiz(ctx, db.CreateQuizParams{WorkspaceID: workspaceID, UserID: userID, Title: title})
		if errors.Is(err, pgx.ErrNoRows) {
			return workspace.ErrNotFound
		}
		if err != nil {
			return fmt.Errorf("insert the quiz: %w", err)
		}
		n, err := q.AddQuizQuestions(ctx, db.AddQuizQuestionsParams{QuizID: quiz.ID, QuestionIds: questionIDs, WorkspaceID: workspaceID})
		if err != nil {
			return fmt.Errorf("add the questions: %w", err)
		}
		if n != int64(len(questionIDs)) {
			return ErrInvalidQuestions
		}
		questions, err = q.ListQuizQuestions(ctx, quiz.ID)
		if err != nil {
			return fmt.Errorf("list the questions: %w", err)
		}
		return nil
	})
	if err != nil {
		return db.Quiz{}, nil, err
	}
	return quiz, questions, nil
}

// Submit saves the user's attempt at the quiz in one transaction: all of it
// happens, or none of it.
//
//  1. LockQuizForAttempt finds the quiz only while the user is in its
//     workspace: the rule again, in SQL. No row: the quiz was deleted, or the
//     user left, since the service checked, so ErrNotFound. The lock keeps
//     the quiz from being deleted until the end.
//  2. LockQuizQuestions loads the quiz's questions, in their order, and
//     keeps each from being deleted until the end: the answers point to
//     them.
//  3. grade decides what to save. Its error comes back as it is, and then
//     nothing is saved.
//  4. The attempt, then one answer for each question, with the copy of the
//     question that was graded.
func (r queriesRepository) Submit(ctx context.Context, quizID, userID int64, grade func([]Question) (Graded, error)) (db.QuizAttempt, []db.AttemptAnswer, error) {
	var (
		attempt db.QuizAttempt
		answers []db.AttemptAnswer
	)
	err := database.WithTx(ctx, r.conn, func(q *db.Queries) error {
		_, err := q.LockQuizForAttempt(ctx, db.LockQuizForAttemptParams{ID: quizID, UserID: userID})
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return fmt.Errorf("lock the quiz: %w", err)
		}
		rows, err := q.LockQuizQuestions(ctx, quizID)
		if err != nil {
			return fmt.Errorf("load the questions: %w", err)
		}
		questions := make([]Question, 0, len(rows))
		for _, row := range rows {
			// The conversion compiles only while both queries return the same columns.
			questions = append(questions, toQuestion(db.ListQuizQuestionsRow(row)))
		}
		g, err := grade(questions)
		if err != nil {
			return err
		}
		attempt, err = q.CreateAttempt(ctx, db.CreateAttemptParams{
			QuizID: quizID, UserID: userID, Score: g.Score, Total: g.Total, Percentage: g.Percentage,
		})
		if err != nil {
			return fmt.Errorf("insert the attempt: %w", err)
		}
		answers = make([]db.AttemptAnswer, 0, len(g.Answers))
		for _, a := range g.Answers {
			row, err := q.CreateAttemptAnswer(ctx, db.CreateAttemptAnswerParams{
				AttemptID:       attempt.ID,
				QuestionID:      &a.Question.ID,
				Answer:          a.Answer,
				IsCorrect:       a.Correct,
				Position:        a.Question.Position,
				QuestionType:    string(a.Question.Type),
				QuestionText:    a.Question.Text,
				QuestionOptions: optionsJSON(a.Question.Options),
				CorrectAnswer:   a.Question.CorrectAnswer,
				Explanation:     a.Question.Explanation,
				Answered:        a.Answered,
			})
			if err != nil {
				return fmt.Errorf("insert the answer to question %d: %w", a.Question.ID, err)
			}
			answers = append(answers, row)
		}
		return nil
	})
	if err != nil {
		return db.QuizAttempt{}, nil, err
	}
	return attempt, answers, nil
}

// optionsJSON is the copy of a question's options: a JSON list, [] when
// there are none, as the questions table holds them.
func optionsJSON(options []string) json.RawMessage {
	if options == nil {
		options = []string{}
	}
	b, _ := json.Marshal(options) // a list of strings always encodes
	return b
}

func (r queriesRepository) List(ctx context.Context, workspaceID, userID int64) ([]db.ListQuizzesRow, error) {
	return r.q.ListQuizzes(ctx, db.ListQuizzesParams{WorkspaceID: workspaceID, UserID: userID})
}

// GetForUser gives ErrNotFound when there is no such quiz, or the user is not
// in its workspace.
func (r queriesRepository) GetForUser(ctx context.Context, id, userID int64) (db.GetQuizForUserRow, error) {
	row, err := r.q.GetQuizForUser(ctx, db.GetQuizForUserParams{ID: id, UserID: userID})
	return row, noRowsAs(err, ErrNotFound)
}

func (r queriesRepository) Questions(ctx context.Context, quizID int64) ([]db.ListQuizQuestionsRow, error) {
	return r.q.ListQuizQuestions(ctx, quizID)
}

// ListAttempts gives the attempts at the quiz, newest first, a page at a
// time: only the user's own when userID is set, everyone's when it is nil.
// limit and offset are small: the request's binding allows at most 100 and
// 1000000.
func (r queriesRepository) ListAttempts(ctx context.Context, quizID int64, userID *int64, limit, offset int) ([]db.ListAttemptsRow, error) {
	return r.q.ListAttempts(ctx, db.ListAttemptsParams{
		QuizID: quizID,
		UserID: userID,
		Limit:  int32(limit),  //nolint:gosec // G115: at most 100 (AttemptsQuery)
		Offset: int32(offset), //nolint:gosec // G115: at most 1000000 (AttemptsQuery)
	})
}

// GetAttemptForUser finds the attempt at the quiz, with the user's role in
// the quiz's workspace. It gives ErrNotFound when there is no such quiz, or
// the user is not in its workspace, and ErrAttemptNotFound when the quiz is
// there but the attempt is not one of its attempts. Whose attempt it is, the
// service checks.
func (r queriesRepository) GetAttemptForUser(ctx context.Context, quizID, attemptID, userID int64) (db.QuizAttempt, workspace.Role, error) {
	row, err := r.q.GetAttemptForUser(ctx, db.GetAttemptForUserParams{QuizID: quizID, AttemptID: attemptID, UserID: userID})
	if err != nil {
		return db.QuizAttempt{}, "", noRowsAs(err, ErrNotFound)
	}
	if row.AttemptID == nil {
		return db.QuizAttempt{}, "", ErrAttemptNotFound
	}
	// The attempt's columns are all set when its id is: they are NOT NULL.
	return db.QuizAttempt{
		ID:          *row.AttemptID,
		QuizID:      quizID,
		UserID:      *row.UserID,
		Score:       *row.Score,
		Total:       *row.Total,
		Percentage:  *row.Percentage,
		SubmittedAt: *row.SubmittedAt,
	}, workspace.Role(row.Role), nil
}

func (r queriesRepository) AttemptAnswers(ctx context.Context, attemptID int64) ([]db.AttemptAnswer, error) {
	return r.q.ListAttemptAnswers(ctx, attemptID)
}

// Delete gives ErrNotFound when it deleted nothing: there is no such quiz, or
// the user may not delete it.
func (r queriesRepository) Delete(ctx context.Context, id, userID int64) error {
	n, err := r.q.DeleteQuiz(ctx, db.DeleteQuizParams{ID: id, UserID: userID})
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

// noRowsAs turns the missing row pgx reports into sentinel.
func noRowsAs(err, sentinel error) error {
	if errors.Is(err, pgx.ErrNoRows) {
		return sentinel
	}
	return err
}
