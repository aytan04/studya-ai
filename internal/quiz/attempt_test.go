package quiz

import (
	"context"
	"maps"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/aytan04/studya/internal/db"
	"github.com/aytan04/studya/internal/response"
)

// The tests of attempts on the fake repository: what Submit saves and
// answers, its rules, and where it counts the "quiz-attempt" limit.

func submit(answers ...AnswerInput) SubmitRequest { return SubmitRequest{Answers: answers} }

func answer(questionID int64, text string) AnswerInput {
	return AnswerInput{QuestionID: questionID, Answer: text}
}

// All three questions right, in another order than the quiz's: the score is
// the total, the percentage 100, and the answers come in the quiz's order,
// each with the copy of its question.
func TestSubmitAllRight(t *testing.T) {
	repo := newFakeRepository()
	repo.inQuiz[quizID] = []int64{questionA, questionB, questionC}
	got, err := NewService(repo, Limits{}).Submit(context.Background(), member, quizID,
		submit(answer(questionC, " BAKI "), answer(questionA, "Mitosis"), answer(questionB, "doğru")))
	if err != nil {
		t.Fatal(err)
	}
	if got.Score != 3 || got.Total != 3 || got.Percentage != 100 || got.QuizID != quizID ||
		got.SubmittedAt.Location() != time.UTC || len(got.Answers) != 3 {
		t.Fatalf("got %+v; want 3 of 3, 100%%, in UTC, with 3 answers", got)
	}
	for i, want := range []struct {
		id       int64
		typ      string
		yours    string
		correct  string
		nOptions int
	}{
		{questionA, "multiple_choice", "Mitosis", "Mitosis", 4},
		{questionB, "true_false", "doğru", "True", 2},
		{questionC, "short_answer", "BAKI", "Bakı", 0},
	} {
		a := got.Answers[i]
		if a.QuestionID == nil || *a.QuestionID != want.id || a.Position != int32(i+1) || a.Type != want.typ ||
			a.YourAnswer != want.yours || a.CorrectAnswer != want.correct || !a.Answered || !a.IsCorrect ||
			a.Text != "What is question "+want.typ+"?" || a.Explanation != "Page 1." || a.Options == nil || len(a.Options) != want.nOptions {
			t.Errorf("answer %d: %+v; want question %d, %s, %q for %q, right", i+1, a, want.id, want.typ, want.yours, want.correct)
		}
	}
	if len(repo.attempts) != 1 || repo.attempts[0].UserID != member || repo.attempts[0].Score != 3 {
		t.Errorf("saved %+v, want the member's attempt, 3 right", repo.attempts)
	}
}

// A quiz may be handed in half done: a question without an answer, or with
// an empty one, is skipped (answered false) and wrong.
func TestSubmitHalfDone(t *testing.T) {
	repo := newFakeRepository()
	repo.inQuiz[quizID] = []int64{questionA, questionB, questionC}
	svc := NewService(repo, Limits{})
	got, err := svc.Submit(context.Background(), member, quizID, submit(answer(questionA, "Meiosis"), answer(questionB, "   ")))
	if err != nil {
		t.Fatal(err)
	}
	if got.Score != 0 || got.Total != 3 || got.Percentage != 0 {
		t.Errorf("got %d of %d, %d%%; want 0 of 3, 0%%", got.Score, got.Total, got.Percentage)
	}
	for i, want := range []struct {
		yours    string
		answered bool
	}{{"Meiosis", true}, {"", false}, {"", false}} {
		if a := got.Answers[i]; a.YourAnswer != want.yours || a.Answered != want.answered || a.IsCorrect {
			t.Errorf("answer %d: %+v; want %q, answered %v, wrong", i+1, a, want.yours, want.answered)
		}
	}

	got, err = svc.Submit(context.Background(), member, quizID, submit(answer(questionA, "Mitosis")))
	if err != nil || got.Score != 1 || got.Total != 3 || got.Percentage != 33 {
		t.Errorf("one of three: %+v, %v; want 1 of 3, 33%%", got, err)
	}
	got, err = svc.Submit(context.Background(), member, quizID, submit())
	if err != nil || got.Score != 0 || len(got.Answers) != 3 || got.Answers[0].Answered {
		t.Errorf("a blank attempt: %+v, %v; want 0 of 3, nothing answered", got, err)
	}
}

// The rules of an attempt, each a 400, in the order PART 4 names them; then
// no attempt is saved.
func TestSubmitRules(t *testing.T) {
	for _, tt := range []struct {
		label     string
		questions []int64 // the quiz's questions
		req       SubmitRequest
		message   string
	}{
		{"a quiz whose questions were all deleted", nil, submit(answer(questionA, "Mitosis")), "This quiz has no questions"},
		{"an empty quiz, even with a foreign answer", nil, submit(answer(999, "x")), "This quiz has no questions"},
		{"a question of the workspace, not of the quiz", []int64{questionA, questionB}, submit(answer(questionC, "Bakı")),
			"Answer for a question that is not in this quiz"},
		{"another workspace's question", []int64{questionA, questionB}, submit(answer(otherQuestion, "False")),
			"Answer for a question that is not in this quiz"},
		{"two answers to one question", []int64{questionA, questionB}, submit(answer(questionA, "Mitosis"), answer(questionA, "Meiosis")),
			"Each question can be answered only once"},
		{"two answers to one question, and a foreign one", []int64{questionA, questionB},
			submit(answer(questionA, "Mitosis"), answer(questionA, "Meiosis"), answer(999, "x")),
			"Answer for a question that is not in this quiz"},
	} {
		repo := newFakeRepository()
		repo.inQuiz[quizID] = tt.questions
		_, err := NewService(repo, Limits{}).Submit(context.Background(), member, quizID, tt.req)
		wantAppError(t, tt.label, err, http.StatusBadRequest, tt.message)
		if len(repo.attempts) != 0 {
			t.Errorf("%s: %d attempts saved, want none", tt.label, len(repo.attempts))
		}
	}
}

// Every member may take a quiz; an outsider, and a quiz that does not
// exist, get 404. The "quiz-attempt" limit counts only once the quiz is
// found, and over it nothing is saved.
func TestSubmitAccessAndLimit(t *testing.T) {
	ctx := context.Background()
	counted := map[int64]int{}
	limit := func(_ context.Context, userID int64) error {
		counted[userID]++
		if userID == editor {
			return response.TooManyRequests()
		}
		return nil
	}
	repo := newFakeRepository()
	svc := NewService(repo, Limits{Attempt: limit})
	body := submit(answer(questionB, "True"))
	for _, who := range []int64{owner, member} {
		if _, err := svc.Submit(ctx, who, quizID, body); err != nil {
			t.Errorf("user %d: %v", who, err)
		}
	}
	_, err := svc.Submit(ctx, outsider, quizID, body)
	wantAppError(t, "an outsider", err, http.StatusNotFound, "Quiz not found")
	_, err = svc.Submit(ctx, member, noQuizID, body)
	wantAppError(t, "a quiz that does not exist", err, http.StatusNotFound, "Quiz not found")
	_, err = svc.Submit(ctx, editor, quizID, body)
	wantAppError(t, "the editor, over the limit", err, http.StatusTooManyRequests, "Too many requests, try again later")

	if want := map[int64]int{owner: 1, member: 1, editor: 1}; !maps.Equal(counted, want) {
		t.Errorf("counted %v, want %v: not the outsider, not the 404", counted, want)
	}
	if len(repo.attempts) != 2 {
		t.Errorf("%d attempts saved, want the owner's and the member's", len(repo.attempts))
	}
}

// The percentage rounds half up, in integers.
func TestPercentage(t *testing.T) {
	for _, tt := range []struct{ score, total, want int32 }{
		{0, 5, 0}, {3, 5, 60}, {5, 5, 100}, {1, 3, 33}, {2, 3, 67},
		{1, 8, 13}, {3, 8, 38}, {5, 8, 63}, {1, 100, 1}, {99, 100, 99}, {1, 200, 1},
	} {
		if got := percentage(tt.score, tt.total); got != tt.want {
			t.Errorf("percentage(%d, %d) = %d, want %d", tt.score, tt.total, got, tt.want)
		}
	}
}

// gradeAttempt keeps the answers without the spaces around them, and in the
// quiz's order, whatever the order of the body.
func TestGradeAttemptOrder(t *testing.T) {
	questions := []Question{
		{ID: 7, Position: 1, Type: "true_false", CorrectAnswer: "False"},
		{ID: 3, Position: 2, Type: "short_answer", CorrectAnswer: "Gəncə"},
	}
	g, err := gradeAttempt(questions, []AnswerInput{{QuestionID: 3, Answer: "  gəncə "}, {QuestionID: 7, Answer: "YANLIŞ"}})
	if err != nil {
		t.Fatal(err)
	}
	var ids []int64
	for _, a := range g.Answers {
		ids = append(ids, a.Question.ID)
	}
	if !slices.Equal(ids, []int64{7, 3}) || g.Answers[1].Answer != "gəncə" || g.Score != 2 || g.Total != 2 || g.Percentage != 100 {
		t.Errorf("got %+v; want questions 7 then 3, both right, the answer trimmed", g)
	}
}

// attempts puts three attempts at the quiz in the fake: two of the member's
// (the newer one last) and one of the editor's, and returns their ids.
func attempts(repo *fakeRepository) (memberOld, memberNew, editors int64) {
	add := func(id, userID int64, at time.Time, percentage int32) {
		repo.attempts = append(repo.attempts, db.QuizAttempt{ID: id, QuizID: quizID, UserID: userID, Score: 1, Total: 2,
			Percentage: percentage, SubmittedAt: at})
		answerA := questionA
		repo.answers[id] = []db.AttemptAnswer{{ID: id * 10, AttemptID: id, QuestionID: &answerA, Answer: "Mitosis", IsCorrect: true,
			Position: 1, QuestionType: "multiple_choice", QuestionText: "The old text", QuestionOptions: []byte(`["Mitosis","Meiosis","Osmosis","Fission"]`),
			CorrectAnswer: "Mitosis", Explanation: "Page 1.", Answered: true}}
	}
	add(801, member, fakeTime, 40)
	add(802, member, fakeTime.Add(time.Hour), 80)
	add(803, editor, fakeTime.Add(30*time.Minute), 100)
	return 801, 802, 803
}

func ids(list []AttemptSummary) []int64 {
	out := []int64{}
	for _, a := range list {
		out = append(out, a.ID)
	}
	return out
}

// Each member lists their own attempts, newest first; all=true is for the
// owner and editors, who then see everyone's, with the users' names.
func TestListAttemptsVisibility(t *testing.T) {
	ctx := context.Background()
	repo := newFakeRepository()
	memberOld, memberNew, editors := attempts(repo)
	svc := NewService(repo, Limits{})
	for _, tt := range []struct {
		label string
		who   int64
		all   bool
		want  []int64
	}{
		{"the member, their own", member, false, []int64{memberNew, memberOld}},
		{"the editor, their own", editor, false, []int64{editors}},
		{"the owner, their own: none", owner, false, []int64{}},
		{"the editor, everyone's", editor, true, []int64{memberNew, editors, memberOld}},
		{"the owner, everyone's", owner, true, []int64{memberNew, editors, memberOld}},
	} {
		list, err := svc.ListAttempts(ctx, tt.who, quizID, AttemptsQuery{All: tt.all})
		if err != nil || !slices.Equal(ids(list), tt.want) {
			t.Errorf("%s: %v, %v; want %v", tt.label, ids(list), err, tt.want)
		}
	}
	list, _ := svc.ListAttempts(ctx, editor, quizID, AttemptsQuery{All: true})
	if a := list[0]; a.UserID != member || a.UserName != "Murad" || a.Percentage != 80 || a.SubmittedAt.Location() != time.UTC {
		t.Errorf("the newest attempt: %+v; want the member's, Murad, 80%%, in UTC", a)
	}
	_, err := svc.ListAttempts(ctx, member, quizID, AttemptsQuery{All: true})
	wantAppError(t, "the member, everyone's", err, http.StatusForbidden, "You don't have permission to do this")
	_, err = svc.ListAttempts(ctx, outsider, quizID, AttemptsQuery{})
	wantAppError(t, "an outsider", err, http.StatusNotFound, "Quiz not found")
}

// A page is 20 attempts unless the query names a limit; the offset goes
// through as it is.
func TestListAttemptsPages(t *testing.T) {
	ctx := context.Background()
	repo := newFakeRepository()
	attempts(repo)
	svc := NewService(repo, Limits{})
	for _, q := range []AttemptsQuery{{}, {Limit: 1, Offset: 1, All: true}, {Limit: 100, Offset: 7}} {
		if _, err := svc.ListAttempts(ctx, owner, quizID, q); err != nil {
			t.Fatal(err)
		}
	}
	if want := [][2]int{{20, 0}, {1, 1}, {100, 7}}; !slices.Equal(repo.pages, want) {
		t.Errorf("pages %v, want %v", repo.pages, want)
	}
	list, _ := svc.ListAttempts(ctx, owner, quizID, AttemptsQuery{All: true, Limit: 1, Offset: 1})
	if len(list) != 1 || list[0].UserID != editor {
		t.Errorf("the second page of one: %+v; want the editor's attempt", list)
	}
}

// A member sees their own attempt; someone else's is "Attempt not found" for
// them, as is an attempt at another quiz, or none at all. The owner and
// editors see anyone's. An outsider gets "Quiz not found".
func TestGetAttemptVisibility(t *testing.T) {
	ctx := context.Background()
	repo := newFakeRepository()
	memberOld, _, editors := attempts(repo)
	repo.attempts = append(repo.attempts, db.QuizAttempt{ID: 900, QuizID: otherQuizID, UserID: outsider, Total: 1})
	svc := NewService(repo, Limits{})
	for _, tt := range []struct {
		label    string
		who      int64
		quiz, id int64
		status   int
		message  string
	}{
		{"the member, their own", member, quizID, memberOld, http.StatusOK, ""},
		{"the member, the editor's", member, quizID, editors, http.StatusNotFound, "Attempt not found"},
		{"the editor, the member's", editor, quizID, memberOld, http.StatusOK, ""},
		{"the owner, the member's", owner, quizID, memberOld, http.StatusOK, ""},
		{"an attempt at another quiz, under this quiz", owner, quizID, 900, http.StatusNotFound, "Attempt not found"},
		{"an attempt that does not exist", owner, quizID, 999, http.StatusNotFound, "Attempt not found"},
		{"an outsider", outsider, quizID, memberOld, http.StatusNotFound, "Quiz not found"},
		{"the outsider's own attempt, under a quiz they are not in", outsider, quizID, 900, http.StatusNotFound, "Quiz not found"},
	} {
		got, err := svc.GetAttempt(ctx, tt.who, tt.quiz, tt.id)
		if tt.status != http.StatusOK {
			wantAppError(t, tt.label, err, tt.status, tt.message)
			continue
		}
		if err != nil || got.ID != tt.id || got.QuizID != tt.quiz || len(got.Answers) != 1 {
			t.Errorf("%s: %+v, %v", tt.label, got, err)
		}
	}
}

// An attempt shows only its copies: the question as it is now does not
// count, even when it changed.
func TestGetAttemptShowsTheCopies(t *testing.T) {
	repo := newFakeRepository()
	memberOld, _, _ := attempts(repo)
	q := repo.questions[questionA]
	q.row.Text, q.row.CorrectAnswer = "A new text", "Meiosis"
	repo.questions[questionA] = q
	got, err := NewService(repo, Limits{}).GetAttempt(context.Background(), member, quizID, memberOld)
	if err != nil {
		t.Fatal(err)
	}
	if a := got.Answers[0]; a.Text != "The old text" || a.CorrectAnswer != "Mitosis" || !a.IsCorrect || a.YourAnswer != "Mitosis" ||
		len(a.Options) != 4 || got.Percentage != 40 || got.Score != 1 || got.Total != 2 {
		t.Errorf("got %+v; want the copy: the old text, Mitosis, right", got)
	}
}
