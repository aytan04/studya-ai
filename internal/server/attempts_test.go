package server_test

import (
	"context"
	"crypto/rand"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/aytan04/studya/internal/db"
	"github.com/aytan04/studya/internal/quiz"
	"github.com/aytan04/studya/internal/server/servertest"
	"github.com/aytan04/studya/internal/testutil"
)

// Quiz attempts through the real router, on the real database: the grading
// of the spec's check list, the copies that keep an old attempt as it was
// graded, who sees which attempts, and the pages of the list.

// attemptWorld is a workspace for these tests: an owner, an editor and two
// members, each with a name; a workbench whose file is ready for the AI (done,
// with a Gemini copy), so that its questions can be regenerated; and five
// questions with known answers.
type attemptWorld struct {
	srv                          *servertest.Server
	owner, editor, member, other db.User // other is a second member
	ws, workbench                int64
	mc, tf, sa, mc2, tf2         db.Question
}

func newAttemptWorld(t *testing.T, opts servertest.Options) attemptWorld {
	t.Helper()
	srv := servertest.New(t, opts)
	pool := srv.Pool
	named := func(name string) db.User { return testutil.NewUser(t, pool, func(u *db.User) { u.Name = name }) }
	w := attemptWorld{srv: srv, owner: named("Aysel"), editor: named("Elçin"), member: named("Murad"), other: named("Leyla")}
	w.ws = testutil.NewWorkspace(t, pool, w.owner.ID).ID
	testutil.AddMember(t, pool, w.ws, w.editor.ID, "editor")
	testutil.AddMember(t, pool, w.ws, w.member.ID, "member")
	testutil.AddMember(t, pool, w.ws, w.other.ID, "member")
	w.workbench = testutil.NewWorkbench(t, pool, w.ws).ID
	html, key := "<p>Cells divide.</p>", strings.ToLower(rand.Text())
	gemini, uri, expires := "files/"+key, "https://gemini.test/files/"+key, time.Now().Add(47*time.Hour)
	file := testutil.NewResource(t, pool, w.ws, "done", func(r *db.Resource) {
		r.ContentHtml, r.GeminiFileName, r.GeminiFileUri, r.GeminiExpiresAt = &html, &gemini, &uri, &expires
	})
	if _, err := db.New(pool).LinkWorkbenchResources(context.Background(), db.LinkWorkbenchResourcesParams{
		WorkbenchID: w.workbench, ResourceIds: []int64{file.ID}, WorkspaceID: w.ws,
	}); err != nil {
		t.Fatal(err)
	}
	w.mc = testutil.NewQuestion(t, pool, w.workbench, "multiple_choice") // Mitosis
	w.tf = testutil.NewQuestion(t, pool, w.workbench, "true_false")      // True
	w.sa = testutil.NewQuestion(t, pool, w.workbench, "short_answer", func(q *db.Question) {
		q.Text, q.CorrectAnswer = "Azərbaycanın paytaxtı hansı şəhərdir?", "Bakı"
	})
	w.mc2 = testutil.NewQuestion(t, pool, w.workbench, "multiple_choice") // Mitosis
	w.tf2 = testutil.NewQuestion(t, pool, w.workbench, "true_false", func(q *db.Question) { q.CorrectAnswer = "False" })
	return w
}

func (w attemptWorld) token(t *testing.T, u db.User) string {
	t.Helper()
	return w.srv.Token(t, u.ID)
}

// do sends a request as the user.
func (w attemptWorld) do(t *testing.T, u db.User, method, path string, body any) testutil.Result {
	t.Helper()
	return testutil.Do(t, w.srv, method, path, w.token(t, u), body)
}

// makeQuiz makes a quiz of the questions, in their order, as the editor.
func (w attemptWorld) makeQuiz(t *testing.T, questions ...db.Question) quiz.QuizResponse {
	t.Helper()
	ids := make([]int64, 0, len(questions))
	for _, q := range questions {
		ids = append(ids, q.ID)
	}
	res := testutil.MustStatus(t, w.do(t, w.editor, http.MethodPost, "/api/v1/quizzes",
		map[string]any{"workspaceId": w.ws, "title": "Test 1", "questionIds": ids}), http.StatusCreated)
	return testutil.Data[quiz.QuizResponse](t, res)
}

// submit sends an attempt at the quiz as the user.
func (w attemptWorld) submit(t *testing.T, u db.User, quizID int64, answers ...quiz.AnswerInput) testutil.Result {
	t.Helper()
	return w.do(t, u, http.MethodPost, fmt.Sprintf("/api/v1/quizzes/%d/attempts", quizID), quiz.SubmitRequest{Answers: answers})
}

// submitted is submit, and the attempt it saved.
func (w attemptWorld) submitted(t *testing.T, u db.User, quizID int64, answers ...quiz.AnswerInput) quiz.AttemptResult {
	t.Helper()
	return testutil.Data[quiz.AttemptResult](t, testutil.MustStatus(t, w.submit(t, u, quizID, answers...), http.StatusCreated))
}

func answerTo(q db.Question, text string) quiz.AnswerInput {
	return quiz.AnswerInput{QuestionID: q.ID, Answer: text}
}

// count runs a count(*) query on the test database.
func (w attemptWorld) count(t *testing.T, sql string, args ...any) int {
	t.Helper()
	var n int
	if err := w.srv.Pool.QueryRow(context.Background(), sql, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// mine is the user's own line in the workspace's list of quizzes.
func (w attemptWorld) mine(t *testing.T, u db.User, quizID int64) quiz.QuizSummary {
	t.Helper()
	list := testutil.Data[[]quiz.QuizSummary](t, testutil.MustOK(t, w.do(t, u, http.MethodGet, fmt.Sprintf("/api/v1/quizzes?workspaceId=%d", w.ws), nil)))
	for _, s := range list {
		if s.ID == quizID {
			return s
		}
	}
	t.Fatalf("quiz %d is not in the list %+v", quizID, list)
	return quiz.QuizSummary{}
}

// The spec's check list, steps 2 to 5 and 9, and PART 7.4: 4 answers (3
// right, BAKI for Bakı among them, and 1 wrong) and 1 skipped give 3 of 5,
// 60%; every answer is marked; the rules refuse a foreign question, a repeat
// and a quiz without questions, and save nothing then.
func TestAttemptsThroughTheRouter(t *testing.T) {
	w := newAttemptWorld(t, servertest.Options{})
	qz := w.makeQuiz(t, w.mc, w.tf, w.sa, w.mc2, w.tf2)

	res := testutil.MustStatus(t, w.submit(t, w.member, qz.ID,
		answerTo(w.sa, "BAKI"), answerTo(w.mc, "Mitosis"), answerTo(w.tf, "doğru"), answerTo(w.mc2, "Meiosis")), http.StatusCreated)
	got := testutil.Data[quiz.AttemptResult](t, res)
	if got.Score != 3 || got.Total != 5 || got.Percentage != 60 || got.QuizID != qz.ID || len(got.Answers) != 5 {
		t.Fatalf("got %+v; want 3 of 5, 60%%", got)
	}
	if n := strings.Count(string(res.Body), `"isCorrect":`); n != 5 {
		t.Errorf("%d answers say isCorrect, want all 5: %s", n, res.Body)
	}
	for i, want := range []struct {
		q              db.Question
		yours, correct string
		answered, ok   bool
	}{
		{w.mc, "Mitosis", "Mitosis", true, true},
		{w.tf, "doğru", "True", true, true},
		{w.sa, "BAKI", "Bakı", true, true},
		{w.mc2, "Meiosis", "Mitosis", true, false},
		{w.tf2, "", "False", false, false},
	} {
		a := got.Answers[i]
		if a.QuestionID == nil || *a.QuestionID != want.q.ID || a.Position != int32(i+1) || a.Text != want.q.Text ||
			a.YourAnswer != want.yours || a.CorrectAnswer != want.correct || a.Answered != want.answered || a.IsCorrect != want.ok {
			t.Errorf("answer %d: %+v; want %q for %q, answered %v, right %v", i+1, a, want.yours, want.correct, want.answered, want.ok)
		}
	}

	all := w.submitted(t, w.owner, qz.ID, answerTo(w.mc, "Mitosis"), answerTo(w.tf, "True"), answerTo(w.sa, "baki."),
		answerTo(w.mc2, "Mitosis"), answerTo(w.tf2, "Yanlış"))
	if all.Score != 5 || all.Total != 5 || all.Percentage != 100 {
		t.Errorf("all right: %d of %d, %d%%; want 5 of 5, 100%%", all.Score, all.Total, all.Percentage)
	}

	before := w.count(t, "SELECT count(*) FROM quiz_attempts WHERE quiz_id = $1", qz.ID)
	elsewhere := testutil.NewQuestion(t, w.srv.Pool,
		testutil.NewWorkbench(t, w.srv.Pool, testutil.NewWorkspace(t, w.srv.Pool, testutil.NewUser(t, w.srv.Pool).ID).ID).ID, "true_false")
	notInQuiz := testutil.NewQuestion(t, w.srv.Pool, w.workbench, "true_false")
	for _, tt := range []struct {
		label   string
		answers []quiz.AnswerInput
		message string
	}{
		{"a question of the workspace, not of the quiz", []quiz.AnswerInput{answerTo(w.mc, "Mitosis"), answerTo(notInQuiz, "True")},
			"Answer for a question that is not in this quiz"},
		{"another workspace's question", []quiz.AnswerInput{answerTo(elsewhere, "True")}, "Answer for a question that is not in this quiz"},
		{"two answers to one question", []quiz.AnswerInput{answerTo(w.mc, "Mitosis"), answerTo(w.mc, "Meiosis")},
			"Each question can be answered only once"},
	} {
		testutil.MustFail(t, w.submit(t, w.member, qz.ID, tt.answers...), http.StatusBadRequest, tt.message)
	}
	if after := w.count(t, "SELECT count(*) FROM quiz_attempts WHERE quiz_id = $1", qz.ID); after != before {
		t.Errorf("%d attempts after the refused ones, want %d", after, before)
	}

	// A quiz whose questions were all deleted.
	lonely := testutil.NewQuestion(t, w.srv.Pool, w.workbench, "short_answer")
	empty := w.makeQuiz(t, lonely)
	testutil.MustOK(t, w.do(t, w.editor, http.MethodDelete, fmt.Sprintf("/api/v1/questions/%d", lonely.ID), nil))
	testutil.MustFail(t, w.submit(t, w.member, empty.ID, answerTo(lonely, "By mitosis")), http.StatusBadRequest, "This quiz has no questions")
	if n := w.count(t, "SELECT count(*) FROM quiz_attempts WHERE quiz_id = $1", empty.ID); n != 0 {
		t.Errorf("%d attempts at the empty quiz, want none", n)
	}

	// Step 9: each user's own count and best.
	for _, tt := range []struct {
		who   db.User
		count int64
		best  *int32
	}{
		{w.member, 1, ptr[int32](60)},
		{w.owner, 1, ptr[int32](100)},
		{w.editor, 0, nil},
	} {
		s := w.mine(t, tt.who, qz.ID)
		if s.MyAttemptCount != tt.count || (s.MyBestPercentage == nil) != (tt.best == nil) || (tt.best != nil && *s.MyBestPercentage != *tt.best) {
			t.Errorf("%s: %d attempts, best %v; want %d, %v", tt.who.Name, s.MyAttemptCount, s.MyBestPercentage, tt.count, tt.best)
		}
	}
}

func ptr[T any](v T) *T { return &v }

// The spec's check list, step 6, and PART 7.5: a regeneration changes the
// question in place, but the old attempt still shows the question it graded;
// a deleted question stays in the attempt, with questionId null; deleting
// the quiz deletes its attempts.
func TestAttemptSnapshotsThroughTheRouter(t *testing.T) {
	w := newAttemptWorld(t, servertest.Options{})
	qz := w.makeQuiz(t, w.mc, w.tf)
	attempt := w.submitted(t, w.member, qz.ID, answerTo(w.mc, "Mitosis"), answerTo(w.tf, "True"))
	path := fmt.Sprintf("/api/v1/quizzes/%d/attempts/%d", qz.ID, attempt.ID)

	// The editor regenerates the true/false question: the same id, a new text
	// and a new correct answer.
	w.srv.AI.Text = `{"questions":[{"type":"true_false","difficulty":"medium","text":"Is the nucleus outside the cell?",` +
		`"options":["True","False"],"correctAnswer":"False","explanation":"It is inside."}]}`
	testutil.MustOK(t, w.do(t, w.editor, http.MethodPost, fmt.Sprintf("/api/v1/questions/%d/regenerate", w.tf.ID), nil))
	now := testutil.Data[quiz.QuizResponse](t, testutil.MustOK(t, w.do(t, w.member, http.MethodGet, fmt.Sprintf("/api/v1/quizzes/%d", qz.ID), nil)))
	if now.Questions[1].ID != w.tf.ID || now.Questions[1].Text != "Is the nucleus outside the cell?" {
		t.Fatalf("the quiz now: %+v; want the regenerated question in place", now.Questions[1])
	}
	old := testutil.Data[quiz.AttemptResult](t, testutil.MustOK(t, w.do(t, w.member, http.MethodGet, path, nil)))
	if a := old.Answers[1]; a.QuestionID == nil || *a.QuestionID != w.tf.ID || a.Text != w.tf.Text || a.CorrectAnswer != "True" ||
		!a.IsCorrect || a.Explanation != w.tf.Explanation || old.Score != 2 {
		t.Errorf("the old attempt after the regeneration: %+v; want the old question %q, True, right", a, w.tf.Text)
	}

	// The editor deletes the multiple-choice question: the attempt keeps it.
	testutil.MustOK(t, w.do(t, w.editor, http.MethodDelete, fmt.Sprintf("/api/v1/questions/%d", w.mc.ID), nil))
	res := testutil.MustOK(t, w.do(t, w.member, http.MethodGet, path, nil))
	old = testutil.Data[quiz.AttemptResult](t, res)
	if a := old.Answers[0]; len(old.Answers) != 2 || a.QuestionID != nil || a.Text != w.mc.Text || a.YourAnswer != "Mitosis" ||
		!a.IsCorrect || len(a.Options) != 4 || old.Score != 2 || old.Total != 2 {
		t.Errorf("the old attempt after the delete: %+v; want the question, with questionId null", old)
	}
	if !strings.Contains(string(res.Body), `"questionId":null`) {
		t.Errorf("the deleted question's id is not null in JSON: %s", res.Body)
	}
	now = testutil.Data[quiz.QuizResponse](t, testutil.MustOK(t, w.do(t, w.member, http.MethodGet, fmt.Sprintf("/api/v1/quizzes/%d", qz.ID), nil)))
	if len(now.Questions) != 1 {
		t.Errorf("the quiz still has %d questions, want 1", len(now.Questions))
	}

	// The editor deletes the quiz: its attempts and their answers go.
	testutil.MustOK(t, w.do(t, w.editor, http.MethodDelete, fmt.Sprintf("/api/v1/quizzes/%d", qz.ID), nil))
	testutil.MustFail(t, w.do(t, w.member, http.MethodGet, path, nil), http.StatusNotFound, "Quiz not found")
	if n := w.count(t, "SELECT (SELECT count(*) FROM quiz_attempts WHERE id = $1) + (SELECT count(*) FROM attempt_answers WHERE attempt_id = $1)",
		attempt.ID); n != 0 {
		t.Errorf("%d rows of the attempt are left, want none", n)
	}
}

// The spec's check list, steps 7 and 8, and PART 7.6: a member sees only
// their own attempts, the owner and editors everyone's with all=true; a
// member asking for someone else's attempt, or for an attempt under another
// quiz, gets "Attempt not found"; an outsider gets "Quiz not found".
func TestAttemptVisibilityThroughTheRouter(t *testing.T) {
	w := newAttemptWorld(t, servertest.Options{})
	qz := w.makeQuiz(t, w.mc, w.tf)
	mine := w.submitted(t, w.member, qz.ID, answerTo(w.mc, "Mitosis"))
	theirs := w.submitted(t, w.other, qz.ID, answerTo(w.tf, "False"))
	list := fmt.Sprintf("/api/v1/quizzes/%d/attempts", qz.ID)
	one := func(attemptID int64) string { return fmt.Sprintf("/api/v1/quizzes/%d/attempts/%d", qz.ID, attemptID) }

	ids := func(res testutil.Result) []int64 {
		t.Helper()
		var out []int64
		for _, a := range testutil.Data[[]quiz.AttemptSummary](t, testutil.MustOK(t, res)) {
			out = append(out, a.ID)
		}
		return out
	}
	if got := ids(w.do(t, w.member, http.MethodGet, list, nil)); !slices.Equal(got, []int64{mine.ID}) {
		t.Errorf("the member lists %v, want only their own %d", got, mine.ID)
	}
	testutil.MustFail(t, w.do(t, w.member, http.MethodGet, list+"?all=true", nil), http.StatusForbidden, "You don't have permission to do this")
	everyone := testutil.Data[[]quiz.AttemptSummary](t, testutil.MustOK(t, w.do(t, w.editor, http.MethodGet, list+"?all=true", nil)))
	if len(everyone) != 2 || everyone[0].ID != theirs.ID || everyone[0].UserName != "Leyla" || everyone[0].UserID != w.other.ID ||
		everyone[1].ID != mine.ID || everyone[1].UserName != "Murad" || everyone[1].Percentage != 50 {
		t.Errorf("the editor's all=true: %+v; want Leyla's, then Murad's", everyone)
	}
	if got := ids(w.do(t, w.owner, http.MethodGet, list, nil)); len(got) != 0 {
		t.Errorf("the owner without all=true lists %v, want only their own: none", got)
	}

	for _, tt := range []struct {
		label   string
		who     db.User
		path    string
		status  int
		message string
	}{
		{"the member, their own", w.member, one(mine.ID), http.StatusOK, ""},
		{"the member, the other member's", w.member, one(theirs.ID), http.StatusNotFound, "Attempt not found"},
		{"the editor, a member's", w.editor, one(theirs.ID), http.StatusOK, ""},
		{"the owner, a member's", w.owner, one(mine.ID), http.StatusOK, ""},
	} {
		res := w.do(t, tt.who, http.MethodGet, tt.path, nil)
		if tt.status != http.StatusOK {
			testutil.MustFail(t, res, tt.status, tt.message)
			continue
		}
		testutil.MustOK(t, res)
	}

	// An attempt at quiz A under quiz B's path.
	other := w.makeQuiz(t, w.sa)
	testutil.MustFail(t, w.do(t, w.member, http.MethodGet, fmt.Sprintf("/api/v1/quizzes/%d/attempts/%d", other.ID, mine.ID), nil),
		http.StatusNotFound, "Attempt not found")
	testutil.MustFail(t, w.do(t, w.owner, http.MethodGet, fmt.Sprintf("/api/v1/quizzes/%d/attempts/%d", other.ID, mine.ID), nil),
		http.StatusNotFound, "Attempt not found")

	// An outsider learns nothing.
	outsider := testutil.NewUser(t, w.srv.Pool)
	for _, tt := range []struct{ method, path string }{
		{http.MethodGet, fmt.Sprintf("/api/v1/quizzes/%d", qz.ID)},
		{http.MethodGet, list},
		{http.MethodGet, one(mine.ID)},
		{http.MethodPost, list},
	} {
		testutil.MustFail(t, w.do(t, outsider, tt.method, tt.path, quiz.SubmitRequest{Answers: []quiz.AnswerInput{answerTo(w.mc, "Mitosis")}}),
			http.StatusNotFound, "Quiz not found")
	}
}

// PART 7.7: the list of attempts comes in pages, newest first; a limit over
// 100 is a 400. The quiz list counts each user's own attempts.
func TestAttemptPagesThroughTheRouter(t *testing.T) {
	w := newAttemptWorld(t, servertest.Options{})
	qz := w.makeQuiz(t, w.mc, w.tf)
	var made []int64 // oldest first
	for _, answers := range [][]quiz.AnswerInput{
		{answerTo(w.mc, "Meiosis")},
		{answerTo(w.mc, "Mitosis")},
		{answerTo(w.mc, "Mitosis"), answerTo(w.tf, "True")},
	} {
		made = append(made, w.submitted(t, w.member, qz.ID, answers...).ID)
	}
	list := fmt.Sprintf("/api/v1/quizzes/%d/attempts", qz.ID)
	for _, tt := range []struct {
		query string
		want  []int64
	}{
		{"", []int64{made[2], made[1], made[0]}},
		{"?limit=2", []int64{made[2], made[1]}},
		{"?limit=2&offset=2", []int64{made[0]}},
		{"?offset=3", nil},
	} {
		var got []int64
		for _, a := range testutil.Data[[]quiz.AttemptSummary](t, testutil.MustOK(t, w.do(t, w.member, http.MethodGet, list+tt.query, nil))) {
			got = append(got, a.ID)
		}
		if !slices.Equal(got, tt.want) {
			t.Errorf("%q: %v, want %v", tt.query, got, tt.want)
		}
	}
	res := testutil.MustFail(t, w.do(t, w.member, http.MethodGet, list+"?limit=500", nil), http.StatusBadRequest, "Validation failed")
	if len(res.Errors) != 1 || res.Errors[0].Field != "limit" {
		t.Errorf("limit=500: %v; want the field limit", res)
	}
	if s := w.mine(t, w.member, qz.ID); s.MyAttemptCount != 3 || s.MyBestPercentage == nil || *s.MyBestPercentage != 100 {
		t.Errorf("the member: %d attempts, best %v; want 3, 100", s.MyAttemptCount, s.MyBestPercentage)
	}
	if s := w.mine(t, w.other, qz.ID); s.MyAttemptCount != 0 || s.MyBestPercentage != nil {
		t.Errorf("the other member: %d attempts, best %v; want 0, null", s.MyAttemptCount, s.MyBestPercentage)
	}
}

// The "quiz-attempt" limit is counted by the quiz service once it has found
// the quiz: an outsider's 404 uses none of it. A user may submit 60 attempts
// an hour; the 61st is a 429 with Retry-After.
func TestQuizAttemptLimitThroughTheRouter(t *testing.T) {
	w := newAttemptWorld(t, servertest.Options{RateLimit: true})
	qz := w.makeQuiz(t, w.mc)
	key := func(u db.User) string { return "rate:rl:quiz-attempt:" + strconv.FormatInt(u.ID, 10) }
	outsider := testutil.NewUser(t, w.srv.Pool)
	testutil.MustFail(t, w.submit(t, outsider, qz.ID, answerTo(w.mc, "Mitosis")), http.StatusNotFound, "Quiz not found")
	if w.srv.Redis.Exists(key(outsider)) {
		t.Error("the outsider's 404 was counted against quiz-attempt")
	}
	for i := 1; i <= 60; i++ {
		testutil.MustStatus(t, w.submit(t, w.member, qz.ID, answerTo(w.mc, "Mitosis")), http.StatusCreated)
	}
	res := testutil.MustStatus(t, w.submit(t, w.member, qz.ID, answerTo(w.mc, "Mitosis")), http.StatusTooManyRequests)
	if res.Header.Get("Retry-After") == "" || !w.srv.Redis.Exists(key(w.member)) {
		t.Errorf("the 61st attempt: Retry-After %q, key there %v; want both", res.Header.Get("Retry-After"), w.srv.Redis.Exists(key(w.member)))
	}
	if n := w.count(t, "SELECT count(*) FROM quiz_attempts WHERE quiz_id = $1", qz.ID); n != 60 {
		t.Errorf("%d attempts saved, want 60", n)
	}
}
