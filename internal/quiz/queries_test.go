package quiz

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/aytan04/studya/internal/db"
	"github.com/aytan04/studya/internal/question"
	"github.com/aytan04/studya/internal/response"
	"github.com/aytan04/studya/internal/testutil"
	"github.com/aytan04/studya/internal/workspace"
)

// These tests check queries/quizzes.sql, the repository on it, and the
// copies of migration 00010, on a real, migrated database. They run only
// when TEST_DATABASE_URL is set (make test-db sets it to DATABASE_URL).
// Their rows come from package testutil: in testutil.Tx, which is rolled
// back when the test ends, or on the pool, where the users that testutil
// made are deleted when the test ends, and with them the rest.

// dbWorld is a workspace with an owner, an editor and a member, two
// workbenches and three questions; and an outsider, who owns a workspace of
// their own with one question.
type dbWorld struct {
	ws, otherWS                     int64
	owner, editor, member, outsider int64
	cells, genes                    int64 // the workbenches
	mc, tf, sa                      int64 // questions: mc and sa of cells, tf of genes
	otherQuestion                   int64
}

func newDBWorld(t *testing.T, conn db.DBTX) dbWorld {
	t.Helper()
	w := dbWorld{
		owner:    testutil.NewUser(t, conn).ID,
		editor:   testutil.NewUser(t, conn).ID,
		member:   testutil.NewUser(t, conn).ID,
		outsider: testutil.NewUser(t, conn).ID,
	}
	w.ws = testutil.NewWorkspace(t, conn, w.owner).ID
	testutil.AddMember(t, conn, w.ws, w.editor, string(workspace.RoleEditor))
	testutil.AddMember(t, conn, w.ws, w.member, string(workspace.RoleMember))
	w.cells = testutil.NewWorkbench(t, conn, w.ws).ID
	w.genes = testutil.NewWorkbench(t, conn, w.ws, func(wb *db.Workbench) { wb.Name = "Genes" }).ID
	w.mc = testutil.NewQuestion(t, conn, w.cells, "multiple_choice").ID
	w.tf = testutil.NewQuestion(t, conn, w.genes, "true_false").ID
	w.sa = testutil.NewQuestion(t, conn, w.cells, "short_answer").ID
	w.otherWS = testutil.NewWorkspace(t, conn, w.outsider).ID
	w.otherQuestion = testutil.NewQuestion(t, conn, testutil.NewWorkbench(t, conn, w.otherWS).ID, "true_false").ID
	return w
}

// count runs a count(*) query.
func count(t *testing.T, conn db.DBTX, sql string, args ...any) int {
	t.Helper()
	var n int
	if err := conn.QueryRow(context.Background(), sql, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// Create keeps the order of the ids, takes questions from any workbench of
// the workspace, and makes the user the creator.
func TestCreateWithPostgres(t *testing.T) {
	tx := testutil.Tx(t)
	w := newDBWorld(t, tx)
	quiz, rows, err := NewRepository(tx).Create(context.Background(), w.ws, w.editor, "Həftə 1", []int64{w.sa, w.tf, w.mc})
	if err != nil {
		t.Fatal(err)
	}
	if quiz.Title != "Həftə 1" || quiz.WorkspaceID != w.ws || quiz.CreatedByID == nil || *quiz.CreatedByID != w.editor {
		t.Errorf("the quiz: %+v", quiz)
	}
	var ids []int64
	var positions []int32
	for _, r := range rows {
		ids, positions = append(ids, r.ID), append(positions, r.Position)
	}
	if !slices.Equal(ids, []int64{w.sa, w.tf, w.mc}) || !slices.Equal(positions, []int32{1, 2, 3}) {
		t.Errorf("questions %v at %v, want %v at 1, 2, 3", ids, positions, []int64{w.sa, w.tf, w.mc})
	}
	if rows[0].Type != "short_answer" || rows[0].CorrectAnswer != "By mitosis" || rows[2].Type != "multiple_choice" {
		t.Errorf("the rows: %+v", rows)
	}
}

// Create refuses a question of another workspace, and one that does not
// exist; the SQL refuses a member and an outsider even without the
// service's check. Each time, nothing is made.
func TestCreateRefusesWithPostgres(t *testing.T) {
	tx := testutil.Tx(t)
	w := newDBWorld(t, tx)
	repo := NewRepository(tx)
	for _, tt := range []struct {
		label string
		user  int64
		ids   []int64
		want  error
	}{
		{"a question of another workspace", w.owner, []int64{w.mc, w.otherQuestion}, ErrInvalidQuestions},
		{"a question that does not exist", w.owner, []int64{w.mc, 1 << 60}, ErrInvalidQuestions},
		{"a member", w.member, []int64{w.mc}, workspace.ErrNotFound},
		{"an outsider", w.outsider, []int64{w.mc}, workspace.ErrNotFound},
	} {
		if _, _, err := repo.Create(context.Background(), w.ws, tt.user, "Week 2", tt.ids); !errors.Is(err, tt.want) {
			t.Errorf("%s: %v, want %v", tt.label, err, tt.want)
		}
	}
	if n := count(t, tx, "SELECT count(*) FROM quizzes WHERE workspace_id = $1", w.ws); n != 0 {
		t.Errorf("%d quizzes were made, want none", n)
	}
}

// On the real pool, a refused Create leaves no quiz behind: the quiz and its
// questions are one transaction. (In a Tx, a savepoint would undo even a
// quiz inserted outside the transaction, and hide that bug.)
func TestCreateIsUndoneWithPostgres(t *testing.T) {
	pool := testutil.DB(t)
	w := newDBWorld(t, pool)
	_, _, err := NewRepository(pool).Create(context.Background(), w.ws, w.owner, "Week 2", []int64{w.mc, w.tf, w.otherQuestion})
	if !errors.Is(err, ErrInvalidQuestions) {
		t.Fatalf("got %v, want ErrInvalidQuestions", err)
	}
	if n := count(t, pool, "SELECT count(*) FROM quizzes WHERE workspace_id = $1", w.ws); n != 0 {
		t.Errorf("%d quizzes are left, want none", n)
	}
}

// The list holds the workspace's quizzes, newest first, with their question
// counts and the user's own attempts.
func TestListWithPostgres(t *testing.T) {
	tx := testutil.Tx(t)
	w := newDBWorld(t, tx)
	ago := func(h int) func(*db.Quiz) {
		return func(qz *db.Quiz) { qz.CreatedAt = time.Now().Add(-time.Duration(h) * time.Hour) }
	}
	older := testutil.NewQuiz(t, tx, w.ws, []int64{w.mc, w.tf, w.sa}, ago(2))
	newer := testutil.NewQuiz(t, tx, w.ws, []int64{w.tf}, ago(1))
	testutil.NewQuiz(t, tx, w.otherWS, []int64{w.otherQuestion})
	attempt := func(quizID, userID int64, percentage int32) {
		testutil.NewAttempt(t, tx, quizID, userID, func(a *db.QuizAttempt) { a.Percentage = percentage })
	}
	attempt(older.ID, w.member, 40)
	attempt(older.ID, w.member, 80)
	attempt(newer.ID, w.member, 0)
	attempt(older.ID, w.editor, 100)

	repo := NewRepository(tx)
	for _, tt := range []struct {
		who            int64
		counts, bests  []int64 // newer, then older
		questionCounts []int64
	}{
		{w.member, []int64{1, 2}, []int64{0, 80}, []int64{1, 3}},
		{w.editor, []int64{0, 1}, []int64{0, 100}, []int64{1, 3}},
		{w.owner, []int64{0, 0}, []int64{0, 0}, []int64{1, 3}},
	} {
		rows, err := repo.List(context.Background(), w.ws, tt.who)
		if err != nil {
			t.Fatal(err)
		}
		if len(rows) != 2 || rows[0].ID != newer.ID || rows[1].ID != older.ID {
			t.Fatalf("user %d: %+v; want the newer quiz, then the older one", tt.who, rows)
		}
		for i, r := range rows {
			if r.MyAttemptCount != tt.counts[i] || int64(r.MyBestPercentage) != tt.bests[i] || r.QuestionCount != tt.questionCounts[i] {
				t.Errorf("user %d, quiz %d: %d attempts, best %d, %d questions; want %d, %d, %d", tt.who, r.ID,
					r.MyAttemptCount, r.MyBestPercentage, r.QuestionCount, tt.counts[i], tt.bests[i], tt.questionCounts[i])
			}
		}
	}
}

// GetForUser finds the quiz with the user's role, and finds nothing for an
// outsider or an id that does not exist.
func TestGetForUserWithPostgres(t *testing.T) {
	tx := testutil.Tx(t)
	w := newDBWorld(t, tx)
	quiz := testutil.NewQuiz(t, tx, w.ws, []int64{w.mc})
	repo := NewRepository(tx)
	row, err := repo.GetForUser(context.Background(), quiz.ID, w.member)
	if err != nil || row.Role != "member" || row.Title != "Week 1 quiz" || row.WorkspaceID != w.ws {
		t.Errorf("the member: %+v, %v", row, err)
	}
	for _, tt := range []struct {
		label    string
		id, user int64
	}{
		{"an outsider", quiz.ID, w.outsider},
		{"an id that does not exist", 1 << 60, w.owner},
	} {
		if _, err := repo.GetForUser(context.Background(), tt.id, tt.user); !errors.Is(err, ErrNotFound) {
			t.Errorf("%s: %v, want ErrNotFound", tt.label, err)
		}
	}
}

// Delete takes the quiz's list of questions and every attempt with it; the
// questions stay. The SQL refuses a member and an outsider.
func TestDeleteWithPostgres(t *testing.T) {
	tx := testutil.Tx(t)
	w := newDBWorld(t, tx)
	quiz := testutil.NewQuiz(t, tx, w.ws, []int64{w.mc, w.tf})
	attempt := testutil.NewAttempt(t, tx, quiz.ID, w.member)
	testutil.NewAttemptAnswer(t, tx, attempt.ID, w.mc, at(1))
	repo := NewRepository(tx)
	for _, user := range []int64{w.member, w.outsider} {
		if err := repo.Delete(context.Background(), quiz.ID, user); !errors.Is(err, ErrNotFound) {
			t.Errorf("user %d: %v, want ErrNotFound", user, err)
		}
	}
	if n := count(t, tx, "SELECT count(*) FROM quizzes WHERE id = $1", quiz.ID); n != 1 {
		t.Fatalf("the quiz was deleted by someone who may not")
	}
	if err := repo.Delete(context.Background(), quiz.ID, w.editor); err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		label string
		sql   string
		arg   int64
		want  int
	}{
		{"the quiz", "SELECT count(*) FROM quizzes WHERE id = $1", quiz.ID, 0},
		{"its questions' places", "SELECT count(*) FROM quiz_questions WHERE quiz_id = $1", quiz.ID, 0},
		{"its attempts", "SELECT count(*) FROM quiz_attempts WHERE quiz_id = $1", quiz.ID, 0},
		{"their answers", "SELECT count(*) FROM attempt_answers WHERE attempt_id = $1", attempt.ID, 0},
		{"the questions", "SELECT count(*) FROM questions WHERE workbench_id = $1", w.cells, 2},
	} {
		if n := count(t, tx, tt.sql, tt.arg); n != tt.want {
			t.Errorf("%s: %d rows, want %d", tt.label, n, tt.want)
		}
	}
}

// at puts an answer at position p of the quiz.
func at(p int32) func(*db.AttemptAnswer) {
	return func(a *db.AttemptAnswer) { a.Position = p }
}

// answerRow is an answer as attempt_answers holds it.
type answerRow struct {
	questionID                 *int64
	questionType, text, answer string
	correctAnswer, explanation string
	position                   int32
	answered, correct          bool
}

func answers(t *testing.T, conn db.DBTX, attemptID int64) []answerRow {
	t.Helper()
	rows, err := conn.Query(context.Background(), `
		SELECT question_id, question_type, question_text, answer, correct_answer, explanation, position, answered, is_correct
		FROM attempt_answers WHERE attempt_id = $1 ORDER BY position`, attemptID)
	if err != nil {
		t.Fatal(err)
	}
	list, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (answerRow, error) {
		var a answerRow
		err := r.Scan(&a.questionID, &a.questionType, &a.text, &a.answer, &a.correctAnswer, &a.explanation, &a.position, &a.answered, &a.correct)
		return a, err
	})
	if err != nil {
		t.Fatal(err)
	}
	return list
}

// Migration 00010: deleting a question, or its whole workbench, keeps the
// answers to it in past attempts, with their copy of the question, and only
// sets their question_id to NULL. Two such answers in one attempt do not
// clash with each other.
func TestAnswersKeepTheirCopyWithPostgres(t *testing.T) {
	tx := testutil.Tx(t)
	w := newDBWorld(t, tx)
	ctx := context.Background()
	q := db.New(tx)
	quiz := testutil.NewQuiz(t, tx, w.ws, []int64{w.mc, w.tf, w.sa})
	attempt := testutil.NewAttempt(t, tx, quiz.ID, w.member, func(a *db.QuizAttempt) { a.Score, a.Total, a.Percentage = 3, 3, 100 })
	testutil.NewAttemptAnswer(t, tx, attempt.ID, w.mc, at(1))
	testutil.NewAttemptAnswer(t, tx, attempt.ID, w.tf, at(2))
	testutil.NewAttemptAnswer(t, tx, attempt.ID, w.sa, at(3))
	before := answers(t, tx, attempt.ID)

	if n, err := q.DeleteQuestion(ctx, db.DeleteQuestionParams{ID: w.tf, UserID: w.owner}); err != nil || n != 1 {
		t.Fatalf("delete the question: %d, %v", n, err)
	}
	if n, err := q.DeleteWorkbench(ctx, db.DeleteWorkbenchParams{ID: w.cells, WorkspaceID: w.ws, UserID: w.owner}); err != nil || n != 1 {
		t.Fatalf("delete the workbench: %d, %v", n, err)
	}

	after := answers(t, tx, attempt.ID)
	if len(after) != 3 {
		t.Fatalf("%d answers are left, want all 3: %+v", len(after), after)
	}
	for i, a := range after {
		b := before[i]
		if a.questionID != nil {
			t.Errorf("answer %d still points to question %d", i+1, *a.questionID)
		}
		if a.questionType != b.questionType || a.text != b.text || a.answer != b.answer || a.correctAnswer != b.correctAnswer ||
			a.explanation != b.explanation || a.position != b.position || !a.answered || !a.correct {
			t.Errorf("answer %d changed: %+v, was %+v", i+1, a, b)
		}
	}
	if before[0].questionType != "multiple_choice" || before[0].text == "" || before[0].correctAnswer != "Mitosis" || before[1].position != 2 {
		t.Errorf("the copies were not made as the test expects: %+v", before)
	}
	if n := count(t, tx, "SELECT count(*) FROM quiz_questions WHERE quiz_id = $1", quiz.ID); n != 0 {
		t.Errorf("the quiz still lists %d questions, want 0: they are deleted", n)
	}
	if n := count(t, tx, "SELECT count(*) FROM quiz_attempts WHERE id = $1 AND score = 3 AND total = 3 AND percentage = 100", attempt.ID); n != 1 {
		t.Errorf("the attempt changed or went")
	}
}

// Migration 00010's checks refuse a type that no question has, and a
// percentage over 100.
func TestCopyChecksWithPostgres(t *testing.T) {
	tx := testutil.Tx(t)
	w := newDBWorld(t, tx)
	quiz := testutil.NewQuiz(t, tx, w.ws, []int64{w.mc})
	attempt := testutil.NewAttempt(t, tx, quiz.ID, w.member)
	for _, tt := range []struct{ label, sql string }{
		{"a type that no question has", "INSERT INTO attempt_answers (attempt_id, question_id, answer, is_correct, question_type) VALUES ($1, NULL, 'x', false, 'essay')"},
		{"a percentage of 101", "UPDATE quiz_attempts SET percentage = 101 WHERE id = $1"},
		{"a percentage of -1", "UPDATE quiz_attempts SET percentage = -1 WHERE id = $1"},
	} {
		// A savepoint for each, since Postgres refuses every statement of a
		// transaction after an error.
		sp, err := tx.Begin(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		if _, err := sp.Exec(context.Background(), tt.sql, attempt.ID); err == nil {
			t.Errorf("%s: the database took it", tt.label)
		}
		if err := sp.Rollback(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
}

// Submit saves the attempt and one answer for each question, in the quiz's
// order, each with the copy of its question, as gradeAttempt graded it. It
// finds no quiz for an outsider, nor for an id that does not exist.
func TestSubmitWithPostgres(t *testing.T) {
	tx := testutil.Tx(t)
	w := newDBWorld(t, tx)
	ctx := context.Background()
	quiz := testutil.NewQuiz(t, tx, w.ws, []int64{w.sa, w.mc, w.tf})
	repo := NewRepository(tx)
	grade := func(questions []Question) (Graded, error) {
		return gradeAttempt(questions, []AnswerInput{{QuestionID: w.mc, Answer: "Mitosis"}, {QuestionID: w.sa, Answer: " by MITOSIS "}})
	}
	attempt, saved, err := repo.Submit(ctx, quiz.ID, w.member, grade)
	if err != nil {
		t.Fatal(err)
	}
	if attempt.QuizID != quiz.ID || attempt.UserID != w.member || attempt.Score != 2 || attempt.Total != 3 || attempt.Percentage != 67 {
		t.Errorf("the attempt: %+v; want the member's, 2 of 3, 67%%", attempt)
	}
	rows := answers(t, tx, attempt.ID)
	if len(rows) != 3 || len(saved) != 3 {
		t.Fatalf("%d answers stored, %d returned; want 3", len(rows), len(saved))
	}
	for i, want := range []struct {
		id                   int64
		typ, answer, correct string
		answered, right      bool
	}{
		{w.sa, "short_answer", "by MITOSIS", "By mitosis", true, true},
		{w.mc, "multiple_choice", "Mitosis", "Mitosis", true, true},
		{w.tf, "true_false", "", "True", false, false},
	} {
		r := rows[i]
		if r.questionID == nil || *r.questionID != want.id || r.position != int32(i+1) || r.questionType != want.typ ||
			r.answer != want.answer || r.correctAnswer != want.correct || r.answered != want.answered || r.correct != want.right ||
			r.text == "" || r.explanation != "Page 1." {
			t.Errorf("answer %d: %+v; want %+v", i+1, r, want)
		}
		if s := saved[i]; s.QuestionID == nil || *s.QuestionID != want.id || s.Answer != want.answer {
			t.Errorf("answer %d returned: %+v", i+1, s)
		}
	}
	var options []string
	if err := tx.QueryRow(ctx, "SELECT question_options FROM attempt_answers WHERE attempt_id = $1 AND position = 2", attempt.ID).Scan(&options); err != nil ||
		!slices.Equal(options, []string{"Mitosis", "Meiosis", "Osmosis", "Fission"}) {
		t.Errorf("the copy of the options: %v (%v)", options, err)
	}
	for _, tt := range []struct {
		label        string
		quiz, userID int64
	}{
		{"an outsider", quiz.ID, w.outsider},
		{"a quiz that does not exist", 1 << 60, w.member},
	} {
		if _, _, err := repo.Submit(ctx, tt.quiz, tt.userID, grade); !errors.Is(err, ErrNotFound) {
			t.Errorf("%s: %v, want ErrNotFound", tt.label, err)
		}
	}
	if n := count(t, tx, "SELECT count(*) FROM quiz_attempts WHERE quiz_id = $1", quiz.ID); n != 1 {
		t.Errorf("%d attempts, want only the member's", n)
	}
}

// On the real pool, an attempt whose answers cannot all be saved leaves no
// attempt behind: the attempt and its answers are one transaction. (In a
// Tx, a savepoint would undo even an attempt saved outside the
// transaction, and hide that bug.) A grade that refuses saves nothing.
func TestSubmitIsUndoneWithPostgres(t *testing.T) {
	pool := testutil.DB(t)
	w := newDBWorld(t, pool)
	ctx := context.Background()
	quiz := testutil.NewQuiz(t, pool, w.ws, []int64{w.mc, w.tf})
	repo := NewRepository(pool)
	// An answer to a question that does not exist: its insert breaks the
	// foreign key, after the attempt's insert.
	broken := func(questions []Question) (Graded, error) {
		g, err := gradeAttempt(questions, nil)
		g.Answers = append(g.Answers, GradedAnswer{Question: Question{ID: 1 << 60, Type: question.TrueFalse, Position: 3}})
		return g, err
	}
	if _, _, err := repo.Submit(ctx, quiz.ID, w.member, broken); err == nil {
		t.Fatal("an answer to a question that does not exist was saved")
	}
	refused := func([]Question) (Graded, error) {
		return Graded{}, response.BadRequest("Each question can be answered only once")
	}
	_, _, err := repo.Submit(ctx, quiz.ID, w.member, refused)
	if e := response.FromError(err); e.Status != http.StatusBadRequest || e.Message != "Each question can be answered only once" {
		t.Errorf("a refusing grade: %v; want its 400 as it is", err)
	}
	if n := count(t, pool, "SELECT count(*) FROM quiz_attempts WHERE quiz_id = $1", quiz.ID); n != 0 {
		t.Errorf("%d attempts are left, want none", n)
	}
}

// While an attempt is saved, its quiz's questions cannot be deleted: the
// delete waits for the transaction, and then the answer keeps its copy,
// with question_id NULL. The quiz cannot be deleted meanwhile either.
func TestSubmitLocksWithPostgres(t *testing.T) {
	pool := testutil.DB(t)
	w := newDBWorld(t, pool)
	ctx := context.Background()
	repo := NewRepository(pool)
	for _, tt := range []struct {
		label       string
		sql         string
		quizRow     bool // the delete names the quiz, not the question
		answersLeft int  // once the delete has run
	}{
		{"the question", "DELETE FROM questions WHERE id = $1", false, 1},
		{"the quiz", "DELETE FROM quizzes WHERE id = $1", true, 0},
	} {
		questionID := testutil.NewQuestion(t, pool, w.cells, "multiple_choice").ID
		quiz := testutil.NewQuiz(t, pool, w.ws, []int64{questionID})
		target := questionID
		if tt.quizRow {
			target = quiz.ID
		}
		deleted := make(chan error, 1)
		grade := func(questions []Question) (Graded, error) {
			go func() {
				_, err := pool.Exec(ctx, tt.sql, target)
				deleted <- err
			}()
			select {
			case err := <-deleted:
				return Graded{}, fmt.Errorf("%s was deleted during the attempt (%v): it is not locked", tt.label, err)
			case <-time.After(300 * time.Millisecond):
			}
			return gradeAttempt(questions, []AnswerInput{{QuestionID: questionID, Answer: "Mitosis"}})
		}
		attempt, _, err := repo.Submit(ctx, quiz.ID, w.member, grade)
		if err != nil {
			t.Fatalf("%s: %v", tt.label, err)
		}
		if err := <-deleted; err != nil {
			t.Fatalf("%s: the delete after the attempt: %v", tt.label, err)
		}
		rows := answers(t, pool, attempt.ID)
		if len(rows) != tt.answersLeft || (len(rows) == 1 && (rows[0].questionID != nil || rows[0].correctAnswer != "Mitosis" || !rows[0].correct)) {
			t.Errorf("%s: answers after the delete: %+v; want %d, with the copy", tt.label, rows, tt.answersLeft)
		}
	}
}

// ListAttempts gives the attempts newest first, with their users' names:
// one user's, or everyone's, a page at a time.
func TestListAttemptsWithPostgres(t *testing.T) {
	tx := testutil.Tx(t)
	w := newDBWorld(t, tx)
	ctx := context.Background()
	if _, err := tx.Exec(ctx, "UPDATE users SET name = 'Murad' WHERE id = $1", w.member); err != nil {
		t.Fatal(err)
	}
	quiz := testutil.NewQuiz(t, tx, w.ws, []int64{w.mc})
	other := testutil.NewQuiz(t, tx, w.ws, []int64{w.mc})
	at := func(quizID, userID int64, minutesAgo int) int64 {
		return testutil.NewAttempt(t, tx, quizID, userID, func(a *db.QuizAttempt) {
			a.SubmittedAt = time.Now().Add(-time.Duration(minutesAgo) * time.Minute)
		}).ID
	}
	memberOld, memberNew, editors := at(quiz.ID, w.member, 30), at(quiz.ID, w.member, 10), at(quiz.ID, w.editor, 20)
	at(other.ID, w.member, 5) // another quiz's
	repo := NewRepository(tx)
	page := func(userID *int64, limit, offset int) []int64 {
		t.Helper()
		rows, err := repo.ListAttempts(ctx, quiz.ID, userID, limit, offset)
		if err != nil {
			t.Fatal(err)
		}
		ids := []int64{}
		for _, r := range rows {
			ids = append(ids, r.ID)
		}
		return ids
	}
	memberID := w.member
	for _, tt := range []struct {
		label         string
		userID        *int64
		limit, offset int
		want          []int64
	}{
		{"the member's", &memberID, 20, 0, []int64{memberNew, memberOld}},
		{"everyone's", nil, 20, 0, []int64{memberNew, editors, memberOld}},
		{"everyone's, a page of 1 after 1", nil, 1, 1, []int64{editors}},
		{"everyone's, after the last", nil, 20, 3, []int64{}},
	} {
		if got := page(tt.userID, tt.limit, tt.offset); !slices.Equal(got, tt.want) {
			t.Errorf("%s: %v, want %v", tt.label, got, tt.want)
		}
	}
	rows, err := repo.ListAttempts(ctx, quiz.ID, nil, 1, 0)
	if err != nil || len(rows) != 1 || rows[0].UserName != "Murad" || rows[0].UserID != w.member {
		t.Errorf("the newest attempt: %+v, %v; want Murad's", rows, err)
	}
}

// GetAttemptForUser finds the attempt with the user's role, and tells "no
// quiz for this user" from "no such attempt at this quiz"; the answers come
// in the quiz's order.
func TestGetAttemptForUserWithPostgres(t *testing.T) {
	tx := testutil.Tx(t)
	w := newDBWorld(t, tx)
	ctx := context.Background()
	quiz := testutil.NewQuiz(t, tx, w.ws, []int64{w.mc, w.tf, w.sa})
	other := testutil.NewQuiz(t, tx, w.ws, []int64{w.mc})
	attempt := testutil.NewAttempt(t, tx, quiz.ID, w.member, func(a *db.QuizAttempt) { a.Score, a.Total, a.Percentage = 1, 2, 50 })
	// Saved in the order of positions 2, 1, 3: no order of the ids is the
	// order of the positions.
	testutil.NewAttemptAnswer(t, tx, attempt.ID, w.tf, at(2))
	testutil.NewAttemptAnswer(t, tx, attempt.ID, w.mc, at(1))
	testutil.NewAttemptAnswer(t, tx, attempt.ID, w.sa, at(3))
	elsewhere := testutil.NewAttempt(t, tx, other.ID, w.member)
	repo := NewRepository(tx)

	got, role, err := repo.GetAttemptForUser(ctx, quiz.ID, attempt.ID, w.editor)
	if err != nil || role != workspace.RoleEditor || got.ID != attempt.ID || got.UserID != w.member || got.QuizID != quiz.ID ||
		got.Score != 1 || got.Total != 2 || got.Percentage != 50 || !got.SubmittedAt.Equal(attempt.SubmittedAt) {
		t.Errorf("the editor: %+v, %q, %v; want the member's attempt", got, role, err)
	}
	for _, tt := range []struct {
		label                 string
		quiz, attempt, userID int64
		want                  error
	}{
		{"an attempt at another quiz", quiz.ID, elsewhere.ID, w.owner, ErrAttemptNotFound},
		{"an attempt that does not exist", quiz.ID, 1 << 60, w.owner, ErrAttemptNotFound},
		{"an outsider", quiz.ID, attempt.ID, w.outsider, ErrNotFound},
		{"a quiz that does not exist", 1 << 60, attempt.ID, w.owner, ErrNotFound},
	} {
		if _, _, err := repo.GetAttemptForUser(ctx, tt.quiz, tt.attempt, tt.userID); !errors.Is(err, tt.want) {
			t.Errorf("%s: %v, want %v", tt.label, err, tt.want)
		}
	}
	answers, err := repo.AttemptAnswers(ctx, attempt.ID)
	var order []int64
	for _, a := range answers {
		order = append(order, *a.QuestionID)
	}
	if err != nil || !slices.Equal(order, []int64{w.mc, w.tf, w.sa}) {
		t.Errorf("the answers come for the questions %v (%v); want %v: the order of their positions", order, err, []int64{w.mc, w.tf, w.sa})
	}
}
