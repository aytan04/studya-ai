package question

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/aytan04/studya/internal/database"
	"github.com/aytan04/studya/internal/db"
	"github.com/aytan04/studya/internal/resource"
	"github.com/aytan04/studya/internal/workbench"
)

// ErrNotFound: there is no such question, or the user is not in its
// workspace, or a write found none it may change (for Replace, also one that
// changed since it was read). All look the same. A workbench that cannot be
// found is workbench.ErrNotFound.
var ErrNotFound = errors.New("question not found")

// queriesRepository is the Repository on the sqlc queries.
type queriesRepository struct {
	conn database.Conn // for transactions
	q    *db.Queries   // on conn, for everything else
}

// NewRepository returns the Repository on conn: the connection pool, or in
// tests a transaction, inside which CreateMany uses a savepoint.
func NewRepository(conn database.Conn) Repository {
	return queriesRepository{conn: conn, q: db.New(conn)}
}

// GetWorkbenchForUser gives workbench.ErrNotFound when there is no such
// workbench, or the user is not in its workspace.
func (r queriesRepository) GetWorkbenchForUser(ctx context.Context, workbenchID, userID int64) (db.GetWorkbenchForUserRow, error) {
	w, err := r.q.GetWorkbenchForUser(ctx, db.GetWorkbenchForUserParams{ID: workbenchID, UserID: userID})
	return w, noRowsAs(err, workbench.ErrNotFound)
}

// ListTexts gives the texts of the workbench's questions, newest first.
func (r queriesRepository) ListTexts(ctx context.Context, workbenchID int64) ([]string, error) {
	return r.q.ListQuestionTexts(ctx, workbenchID)
}

func (r queriesRepository) ListFilesForAI(ctx context.Context, workbenchID int64) ([]resource.Resource, error) {
	rows, err := r.q.ListWorkbenchFilesForAI(ctx, workbenchID)
	if err != nil {
		return nil, err
	}
	files := make([]resource.Resource, 0, len(rows))
	for _, row := range rows {
		// The conversion compiles only while the query returns the columns of
		// GetResourceForProcessing.
		files = append(files, resource.Resource(row))
	}
	return files, nil
}

// CreateMany inserts the questions in one transaction: all of them, or none.
//
//  1. LockWorkbench locks the workbench's row, and finds it only while the
//     user may edit its workspace: the rule again, in SQL. No row: the
//     workbench was deleted while the AI wrote, or the user's role was taken
//     away, so workbench.ErrNotFound. The lock makes a delete of the
//     workbench wait until the insert is done.
//  2. The questions are inserted one by one, in order, so their ids keep the
//     AI's order.
func (r queriesRepository) CreateMany(ctx context.Context, workbenchID, workspaceID, userID int64, qs []Question) ([]db.Question, error) {
	created := make([]db.Question, 0, len(qs))
	err := database.WithTx(ctx, r.conn, func(q *db.Queries) error {
		_, err := q.LockWorkbench(ctx, db.LockWorkbenchParams{ID: workbenchID, WorkspaceID: workspaceID, UserID: userID})
		if errors.Is(err, pgx.ErrNoRows) {
			return workbench.ErrNotFound
		}
		if err != nil {
			return fmt.Errorf("lock the workbench: %w", err)
		}
		for i, item := range qs {
			row, err := q.CreateQuestion(ctx, db.CreateQuestionParams{
				WorkbenchID:   workbenchID,
				Type:          string(item.Type),
				Difficulty:    item.Difficulty,
				Text:          item.Text,
				Options:       optionsJSON(item.Options),
				CorrectAnswer: item.CorrectAnswer,
				Explanation:   item.Explanation,
			})
			if err != nil {
				return fmt.Errorf("insert question %d of %d: %w", i+1, len(qs), err)
			}
			created = append(created, row)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return created, nil
}

func (r queriesRepository) List(ctx context.Context, workbenchID int64) ([]db.Question, error) {
	return r.q.ListQuestions(ctx, workbenchID)
}

// GetForUser gives ErrNotFound when there is no such question, or the user is
// not in its workspace.
func (r queriesRepository) GetForUser(ctx context.Context, id, userID int64) (db.GetQuestionForUserRow, error) {
	row, err := r.q.GetQuestionForUser(ctx, db.GetQuestionForUserParams{ID: id, UserID: userID})
	return row, noRowsAs(err, ErrNotFound)
}

// Update gives ErrNotFound when there is no such question, or the user may
// not change it.
func (r queriesRepository) Update(ctx context.Context, id, userID int64, q Question) (db.Question, error) {
	row, err := r.q.UpdateQuestion(ctx, db.UpdateQuestionParams{
		ID:            id,
		UserID:        userID,
		Type:          string(q.Type),
		Difficulty:    q.Difficulty,
		Text:          q.Text,
		Options:       optionsJSON(q.Options),
		CorrectAnswer: q.CorrectAnswer,
		Explanation:   q.Explanation,
	})
	return row, noRowsAs(err, ErrNotFound)
}

// Replace writes q over the question, in place: the same id. It gives
// ErrNotFound when it changed nothing: the question is no longer the one
// read at updatedAt (an edit or another regeneration came first), it was
// deleted, or the user may not change it.
func (r queriesRepository) Replace(ctx context.Context, id, userID int64, updatedAt time.Time, q Question) (db.Question, error) {
	row, err := r.q.ReplaceQuestion(ctx, db.ReplaceQuestionParams{
		ID:            id,
		UpdatedAt:     updatedAt,
		UserID:        userID,
		Type:          string(q.Type),
		Difficulty:    q.Difficulty,
		Text:          q.Text,
		Options:       optionsJSON(q.Options),
		CorrectAnswer: q.CorrectAnswer,
		Explanation:   q.Explanation,
	})
	return row, noRowsAs(err, ErrNotFound)
}

// GetWorkbenchForExport gives workbench.ErrNotFound when there is no such
// workbench, or the user is not in its workspace.
func (r queriesRepository) GetWorkbenchForExport(ctx context.Context, workbenchID, userID int64) (db.GetWorkbenchForExportRow, error) {
	w, err := r.q.GetWorkbenchForExport(ctx, db.GetWorkbenchForExportParams{ID: workbenchID, UserID: userID})
	return w, noRowsAs(err, workbench.ErrNotFound)
}

func (r queriesRepository) ListForExport(ctx context.Context, workbenchID int64, limit int) ([]db.ListQuestionsForExportRow, error) {
	return r.q.ListQuestionsForExport(ctx, db.ListQuestionsForExportParams{WorkbenchID: workbenchID, Limit: int32(limit)}) //nolint:gosec // G115: limit is maxExportQuestions, 500, far below the int32 limit
}

// Delete gives ErrNotFound when it deleted nothing: there is no such
// question, or the user may not delete it.
func (r queriesRepository) Delete(ctx context.Context, id, userID int64) error {
	n, err := r.q.DeleteQuestion(ctx, db.DeleteQuestionParams{ID: id, UserID: userID})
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
