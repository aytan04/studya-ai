package server_test

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/aytan04/studya/internal/db"
	"github.com/aytan04/studya/internal/quiz"
	"github.com/aytan04/studya/internal/server/servertest"
	"github.com/aytan04/studya/internal/testutil"
)

// The quiz routes through the real router, on the real database: an editor
// makes a quiz from the questions of two workbenches, a member sees it
// without the answers, and the list counts each user's own attempts. The
// isolation matrix checks who may call each route; this checks what they
// get.
func TestQuizzesThroughTheRouter(t *testing.T) {
	srv := servertest.New(t, servertest.Options{})
	pool := srv.Pool
	owner, editor, member := testutil.NewUser(t, pool), testutil.NewUser(t, pool), testutil.NewUser(t, pool)
	ws := testutil.NewWorkspace(t, pool, owner.ID).ID
	testutil.AddMember(t, pool, ws, editor.ID, "editor")
	testutil.AddMember(t, pool, ws, member.ID, "member")
	cells := testutil.NewWorkbench(t, pool, ws).ID
	genes := testutil.NewWorkbench(t, pool, ws, func(wb *db.Workbench) { wb.Name = "Genes" }).ID
	capital := testutil.NewQuestion(t, pool, cells, "short_answer", func(q *db.Question) {
		q.Text, q.CorrectAnswer, q.Explanation = "Azərbaycanın paytaxtı hansı şəhərdir?", "Bakı", "Bakı 1918-ci ildən paytaxtdır."
	}).ID
	choice := testutil.NewQuestion(t, pool, genes, "multiple_choice").ID
	asOwner, asEditor, asMember := srv.Token(t, owner.ID), srv.Token(t, editor.ID), srv.Token(t, member.ID)

	// The editor makes the quiz: the title trimmed, the questions in the
	// order sent, and no answer in the answer.
	res := testutil.MustStatus(t, testutil.Do(t, srv, http.MethodPost, "/api/v1/quizzes", asEditor, map[string]any{
		"workspaceId": ws, "title": "  Həftə 1  ", "questionIds": []int64{choice, capital},
	}), http.StatusCreated)
	created := testutil.Data[quiz.QuizResponse](t, res)
	if created.Title != "Həftə 1" || created.WorkspaceID != ws || len(created.Questions) != 2 ||
		created.Questions[0].ID != choice || created.Questions[0].Position != 1 ||
		created.Questions[1].ID != capital || created.Questions[1].Position != 2 {
		t.Fatalf("created %+v; want Həftə 1 with the choice, then the capital", created)
	}
	noAnswers := func(label string, res testutil.Result) {
		t.Helper()
		for _, secret := range []string{"correctAnswer", "explanation", "Bakı 1918", `"Bakı"`} {
			if strings.Contains(string(res.Body), secret) {
				t.Errorf("%s holds %q: %s", label, secret, res.Body)
			}
		}
	}
	noAnswers("the new quiz", res)
	path := fmt.Sprintf("/api/v1/quizzes/%d", created.ID)

	// The member sees the questions, with their Azerbaijani text, and no
	// answers; they may not ask for them. The editor may.
	res = testutil.MustOK(t, testutil.Do(t, srv, http.MethodGet, path, asMember, nil))
	noAnswers("the member's quiz", res)
	if got := testutil.Data[quiz.QuizResponse](t, res); got.Questions[1].Text != "Azərbaycanın paytaxtı hansı şəhərdir?" {
		t.Errorf("the member sees %+v", got.Questions[1])
	}
	testutil.MustFail(t, testutil.Do(t, srv, http.MethodGet, path+"?withAnswers=true", asMember, nil),
		http.StatusForbidden, "You don't have permission to do this")
	withAnswers := testutil.Data[quiz.QuizResponse](t, testutil.MustOK(t, testutil.Do(t, srv, http.MethodGet, path+"?withAnswers=true", asEditor, nil)))
	if a := withAnswers.Questions[1]; a.CorrectAnswer == nil || *a.CorrectAnswer != "Bakı" || a.Explanation == nil || *a.Explanation != "Bakı 1918-ci ildən paytaxtdır." {
		t.Errorf("the editor with the answers: %+v", a)
	}

	// The list counts each user's own attempts.
	listPath := fmt.Sprintf("/api/v1/quizzes?workspaceId=%d", ws)
	mine := func(token string) quiz.QuizSummary {
		t.Helper()
		list := testutil.Data[[]quiz.QuizSummary](t, testutil.MustOK(t, testutil.Do(t, srv, http.MethodGet, listPath, token, nil)))
		if len(list) != 1 || list[0].ID != created.ID || list[0].QuestionCount != 2 || list[0].CreatedByID == nil || *list[0].CreatedByID != editor.ID {
			t.Fatalf("the list: %+v; want the quiz, with 2 questions, by the editor", list)
		}
		return list[0]
	}
	if s := mine(asMember); s.MyAttemptCount != 0 || s.MyBestPercentage != nil {
		t.Errorf("before any attempt: %d attempts, best %v; want 0 and null", s.MyAttemptCount, s.MyBestPercentage)
	}
	for _, p := range []int32{50, 75} {
		testutil.NewAttempt(t, pool, created.ID, member.ID, func(a *db.QuizAttempt) { a.Score, a.Total, a.Percentage = p/25, 4, p })
	}
	if s := mine(asMember); s.MyAttemptCount != 2 || s.MyBestPercentage == nil || *s.MyBestPercentage != 75 {
		t.Errorf("the member after 2 attempts: %d attempts, best %v; want 2 and 75", s.MyAttemptCount, s.MyBestPercentage)
	}
	if s := mine(asOwner); s.MyAttemptCount != 0 || s.MyBestPercentage != nil {
		t.Errorf("the owner, who made none: %d attempts, best %v; want 0 and null", s.MyAttemptCount, s.MyBestPercentage)
	}

	// The rules of POST /quizzes.
	for _, tt := range []struct {
		label   string
		body    map[string]any
		message string
	}{
		{"an id twice", map[string]any{"workspaceId": ws, "title": "Again", "questionIds": []int64{capital, choice, capital}},
			"Each question can be in a quiz only once"},
		{"a title of spaces", map[string]any{"workspaceId": ws, "title": "   ", "questionIds": []int64{capital}}, "Title cannot be empty"},
		{"a question that does not exist", map[string]any{"workspaceId": ws, "title": "Again", "questionIds": []int64{capital, 1 << 60}},
			"Some questions do not exist in this workspace"},
	} {
		testutil.MustFail(t, testutil.Do(t, srv, http.MethodPost, "/api/v1/quizzes", asOwner, tt.body), http.StatusBadRequest, tt.message)
	}

	// A member may not delete it; the editor deletes it, with its attempts,
	// and its questions stay.
	testutil.MustFail(t, testutil.Do(t, srv, http.MethodDelete, path, asMember, nil), http.StatusForbidden, "You don't have permission to do this")
	res = testutil.MustOK(t, testutil.Do(t, srv, http.MethodDelete, path, asEditor, nil))
	if string(res.Data) != `{"message":"Quiz deleted"}` {
		t.Errorf("the delete answered %s", res.Data)
	}
	testutil.MustFail(t, testutil.Do(t, srv, http.MethodGet, path, asOwner, nil), http.StatusNotFound, "Quiz not found")
	var attempts, questions int
	if err := pool.QueryRow(t.Context(), `SELECT (SELECT count(*) FROM quiz_attempts WHERE quiz_id = $1),
		(SELECT count(*) FROM questions WHERE id = ANY($2))`, created.ID, []int64{capital, choice}).Scan(&attempts, &questions); err != nil {
		t.Fatal(err)
	}
	if attempts != 0 || questions != 2 {
		t.Errorf("after the delete: %d attempts, %d questions; want 0 and 2", attempts, questions)
	}
	if list := testutil.Data[[]quiz.QuizSummary](t, testutil.MustOK(t, testutil.Do(t, srv, http.MethodGet, listPath, asMember, nil))); !slices.Equal(list, []quiz.QuizSummary{}) {
		t.Errorf("the list after the delete: %+v, want none", list)
	}
}
