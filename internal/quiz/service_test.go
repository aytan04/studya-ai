package quiz

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/aytan04/studya/internal/db"
	"github.com/aytan04/studya/internal/response"
	"github.com/aytan04/studya/internal/workspace"
)

// wantAppError fails the test unless err is an AppError with status and
// message.
func wantAppError(t *testing.T, label string, err error, status int, message string) {
	t.Helper()
	var appErr *response.AppError
	if !errors.As(err, &appErr) || appErr.Status != status || appErr.Message != message {
		t.Errorf("%s: got %v, want %d %q", label, err, status, message)
	}
}

// questionIDs are the ids of the quiz's questions, in their order, and
// positions their positions.
func questionIDs(q QuizResponse) (ids []int64, positions []int32) {
	for _, question := range q.Questions {
		ids = append(ids, question.ID)
		positions = append(positions, question.Position)
	}
	return ids, positions
}

// Create trims the title, keeps the order of the ids, stores the user as the
// creator, and answers as Get does: in UTC, without the answers.
func TestCreate(t *testing.T) {
	repo := newFakeRepository()
	got, err := NewService(repo, Limits{}).Create(context.Background(), editor, CreateRequest{
		WorkspaceID: workspaceID, Title: "  Həftə 2 \t", QuestionIDs: []int64{questionC, questionA},
	})
	if err != nil {
		t.Fatal(err)
	}
	ids, positions := questionIDs(got)
	if got.Title != "Həftə 2" || got.WorkspaceID != workspaceID || got.CreatedAt.Location() != time.UTC || !got.CreatedAt.Equal(fakeTime) ||
		!slices.Equal(ids, []int64{questionC, questionA}) || !slices.Equal(positions, []int32{1, 2}) {
		t.Errorf("got %+v, want Həftə 2 in workspace %d, in UTC, with questions C then A at positions 1 and 2", got, workspaceID)
	}
	for _, q := range got.Questions {
		if q.CorrectAnswer != nil || q.Explanation != nil {
			t.Errorf("question %d has its answer: %+v", q.ID, q)
		}
	}
	if len(repo.created) != 1 || repo.created[0].title != "Həftə 2" || repo.created[0].userID != editor {
		t.Errorf("the repository got %+v, want the trimmed title, from the editor", repo.created)
	}
	if stored := repo.quizzes[got.ID]; stored.CreatedByID == nil || *stored.CreatedByID != editor {
		t.Errorf("stored %+v, want the editor as its creator", stored)
	}
}

// Create refuses an empty title, an id twice, and an id that is not one of
// the workspace's questions, and then makes nothing.
func TestCreateRules(t *testing.T) {
	for _, tt := range []struct {
		label    string
		title    string
		ids      []int64
		message  string
		repoCall bool // whether the repository's Create is called at all
	}{
		{"an empty title", " \t ", []int64{questionA}, "Title cannot be empty", false},
		{"an id twice", "Week 2", []int64{questionA, questionB, questionA}, "Each question can be in a quiz only once", false},
		{"a question of another workspace", "Week 2", []int64{questionA, otherQuestion}, "Some questions do not exist in this workspace", true},
		{"a question that does not exist", "Week 2", []int64{questionA, 999}, "Some questions do not exist in this workspace", true},
	} {
		repo := newFakeRepository()
		_, err := NewService(repo, Limits{}).Create(context.Background(), owner, CreateRequest{WorkspaceID: workspaceID, Title: tt.title, QuestionIDs: tt.ids})
		wantAppError(t, tt.label, err, http.StatusBadRequest, tt.message)
		if (len(repo.created) == 1) != tt.repoCall || len(repo.quizzes) != 2 {
			t.Errorf("%s: the repository was called %d times, and holds %d quizzes; want 2 quizzes", tt.label, len(repo.created), len(repo.quizzes))
		}
	}
}

// Access comes first: who may not do it learns nothing from a bad title or
// bad ids. An outsider gets 404, a member 403, whatever else is wrong.
func TestAccessIsCheckedFirst(t *testing.T) {
	ctx := context.Background()
	bad := CreateRequest{WorkspaceID: workspaceID, Title: " ", QuestionIDs: []int64{questionA, questionA}}
	for _, tt := range []struct {
		label   string
		call    func(svc *Service) error
		status  int
		message string
	}{
		{"an outsider creates with a bad title and bad ids", func(svc *Service) error {
			_, err := svc.Create(ctx, outsider, bad)
			return err
		}, http.StatusNotFound, "Workspace not found"},
		{"a member creates with a bad title and bad ids", func(svc *Service) error {
			_, err := svc.Create(ctx, member, bad)
			return err
		}, http.StatusForbidden, "You don't have permission to do this"},
		{"an outsider lists", func(svc *Service) error {
			_, err := svc.List(ctx, outsider, workspaceID)
			return err
		}, http.StatusNotFound, "Workspace not found"},
		{"an outsider gets the quiz", func(svc *Service) error {
			_, err := svc.Get(ctx, outsider, quizID, false)
			return err
		}, http.StatusNotFound, "Quiz not found"},
		{"an outsider gets the quiz with its answers", func(svc *Service) error {
			_, err := svc.Get(ctx, outsider, quizID, true)
			return err
		}, http.StatusNotFound, "Quiz not found"},
		{"a member gets the quiz with its answers", func(svc *Service) error {
			_, err := svc.Get(ctx, member, quizID, true)
			return err
		}, http.StatusForbidden, "You don't have permission to do this"},
		{"someone gets a quiz that does not exist", func(svc *Service) error {
			_, err := svc.Get(ctx, owner, noQuizID, false)
			return err
		}, http.StatusNotFound, "Quiz not found"},
		{"an outsider deletes", func(svc *Service) error {
			return svc.Delete(ctx, outsider, quizID)
		}, http.StatusNotFound, "Quiz not found"},
		{"a member deletes", func(svc *Service) error {
			return svc.Delete(ctx, member, quizID)
		}, http.StatusForbidden, "You don't have permission to do this"},
	} {
		repo := newFakeRepository()
		wantAppError(t, tt.label, tt.call(NewService(repo, Limits{})), tt.status, tt.message)
		if len(repo.created) != 0 || len(repo.deleted) != 0 || len(repo.quizzes) != 2 {
			t.Errorf("%s: something changed anyway", tt.label)
		}
	}
}

// Get hides the correct answers and the explanations from everyone, unless
// the owner or an editor asks for them.
func TestGetHidesTheAnswers(t *testing.T) {
	svc := NewService(newFakeRepository(), Limits{})
	for _, who := range []int64{owner, editor, member} {
		got, err := svc.Get(context.Background(), who, quizID, false)
		if err != nil {
			t.Fatal(err)
		}
		if ids, positions := questionIDs(got); !slices.Equal(ids, []int64{questionA, questionB}) || !slices.Equal(positions, []int32{1, 2}) {
			t.Errorf("user %d: questions %v at %v, want A and B at 1 and 2", who, ids, positions)
		}
		for _, q := range got.Questions {
			if q.CorrectAnswer != nil || q.Explanation != nil {
				t.Errorf("user %d sees the answer to question %d: %+v", who, q.ID, q)
			}
		}
	}
	for _, who := range []int64{owner, editor} {
		got, err := svc.Get(context.Background(), who, quizID, true)
		if err != nil {
			t.Fatal(err)
		}
		if a, b := got.Questions[0], got.Questions[1]; a.CorrectAnswer == nil || *a.CorrectAnswer != "Mitosis" ||
			b.CorrectAnswer == nil || *b.CorrectAnswer != "True" || a.Explanation == nil || *a.Explanation != "Page 1." {
			t.Errorf("user %d with the answers: %+v", who, got.Questions)
		}
		if got.Questions[0].Options[0] != "Mitosis" || len(got.Questions[1].Options) != 2 {
			t.Errorf("user %d: the options %v and %v", who, got.Questions[0].Options, got.Questions[1].Options)
		}
	}
}

// A quiz that lost all its questions (they were deleted), and a workspace
// without quizzes, give empty lists, not nil ones: the client gets [].
func TestEmptyListsAreNotNil(t *testing.T) {
	repo := newFakeRepository()
	repo.inQuiz[quizID] = nil
	svc := NewService(repo, Limits{})
	got, err := svc.Get(context.Background(), member, quizID, false)
	if err != nil || got.Questions == nil || len(got.Questions) != 0 {
		t.Errorf("Get of a quiz without questions: %#v, %v; want an empty list", got.Questions, err)
	}
	list, err := svc.List(context.Background(), owner, emptyWorkspaceID)
	if err != nil || list == nil || len(list) != 0 {
		t.Errorf("List of an empty workspace: %#v, %v; want an empty list", list, err)
	}
}

// The list holds the quizzes of the workspace, newest first, each with the
// user's own attempts: how many, and the best percentage, which is null
// without any.
func TestListMyAttempts(t *testing.T) {
	repo := newFakeRepository()
	newer := quizID + 1
	repo.quizzes[newer] = db.Quiz{ID: newer, WorkspaceID: workspaceID, Title: "Week 2", CreatedAt: fakeTime.Add(time.Hour)}
	repo.attempts = []db.QuizAttempt{
		{QuizID: quizID, UserID: member, Percentage: 40},
		{QuizID: quizID, UserID: member, Percentage: 80},
		{QuizID: quizID, UserID: editor, Percentage: 100},
		{QuizID: newer, UserID: member, Percentage: 0},
	}
	svc := NewService(repo, Limits{})
	for _, tt := range []struct {
		who    int64
		counts []int64
		bests  []*int32
	}{
		{member, []int64{1, 2}, []*int32{ptr[int32](0), ptr[int32](80)}},
		{editor, []int64{0, 1}, []*int32{nil, ptr[int32](100)}},
		{owner, []int64{0, 0}, []*int32{nil, nil}},
	} {
		list, err := svc.List(context.Background(), tt.who, workspaceID)
		if err != nil {
			t.Fatal(err)
		}
		if len(list) != 2 || list[0].ID != newer || list[1].ID != quizID {
			t.Fatalf("user %d: %+v; want Week 2, then Week 1", tt.who, list)
		}
		for i, s := range list {
			if s.MyAttemptCount != tt.counts[i] || !samePtr(s.MyBestPercentage, tt.bests[i]) {
				t.Errorf("user %d, quiz %d: %d attempts, best %v; want %d, %v",
					tt.who, s.ID, s.MyAttemptCount, show(s.MyBestPercentage), tt.counts[i], show(tt.bests[i]))
			}
			if s.CreatedAt.Location() != time.UTC || s.WorkspaceID != workspaceID {
				t.Errorf("user %d, quiz %d: %+v; want it in UTC, in workspace %d", tt.who, s.ID, s, workspaceID)
			}
		}
		if list[1].QuestionCount != 2 {
			t.Errorf("user %d: Week 1 has %d questions, want 2", tt.who, list[1].QuestionCount)
		}
	}
}

func ptr[T any](v T) *T { return &v }

func samePtr(a, b *int32) bool { return (a == nil) == (b == nil) && (a == nil || *a == *b) }

func show(p *int32) any {
	if p == nil {
		return "null"
	}
	return *p
}

// Delete removes the quiz with its attempts; the owner and editors may.
func TestDelete(t *testing.T) {
	for _, who := range []int64{owner, editor} {
		repo := newFakeRepository()
		repo.attempts = []db.QuizAttempt{{QuizID: quizID, UserID: member}, {QuizID: otherQuizID, UserID: outsider}}
		if err := NewService(repo, Limits{}).Delete(context.Background(), who, quizID); err != nil {
			t.Fatalf("user %d: %v", who, err)
		}
		if _, ok := repo.quizzes[quizID]; ok || len(repo.attempts) != 1 || repo.attempts[0].QuizID != otherQuizID {
			t.Errorf("user %d: the quiz or its attempts are still there: %+v", who, repo.attempts)
		}
	}
}

// Every error of the repository gets its answer: each sentinel the one that
// the API promises, anything else a 500 that keeps the cause, for the log.
func TestServiceMapsRepositoryErrors(t *testing.T) {
	ctx := context.Background()
	dbDown := errors.New("connection refused")
	calls := map[string]func(svc *Service) error{
		"Create": func(svc *Service) error {
			_, err := svc.Create(ctx, owner, CreateRequest{WorkspaceID: workspaceID, Title: "Week 2", QuestionIDs: []int64{questionA}})
			return err
		},
		"List": func(svc *Service) error {
			_, err := svc.List(ctx, owner, workspaceID)
			return err
		},
		"Get": func(svc *Service) error {
			_, err := svc.Get(ctx, owner, quizID, true)
			return err
		},
		"Delete": func(svc *Service) error {
			return svc.Delete(ctx, owner, quizID)
		},
		"Submit": func(svc *Service) error {
			_, err := svc.Submit(ctx, member, quizID, SubmitRequest{Answers: []AnswerInput{{QuestionID: questionB, Answer: "True"}}})
			return err
		},
		"ListAttempts": func(svc *Service) error {
			_, err := svc.ListAttempts(ctx, owner, quizID, AttemptsQuery{All: true})
			return err
		},
		"GetAttempt": func(svc *Service) error {
			_, err := svc.GetAttempt(ctx, owner, quizID, 1)
			return err
		},
	}
	for _, tt := range []struct {
		call, fails string // the service method called, the repository method that fails
		err         error
		status      int
		message     string
	}{
		{"Create", "GetMembership", workspace.ErrNotMember, http.StatusNotFound, "Workspace not found"},
		{"List", "GetMembership", workspace.ErrNotMember, http.StatusNotFound, "Workspace not found"},
		{"Get", "GetForUser", ErrNotFound, http.StatusNotFound, "Quiz not found"},
		{"Delete", "GetForUser", ErrNotFound, http.StatusNotFound, "Quiz not found"},
		{"Create", "Create", ErrInvalidQuestions, http.StatusBadRequest, "Some questions do not exist in this workspace"},
		// The SQL found nothing it may change: the workspace or the quiz was
		// deleted, or the user lost the right, after the check in Go.
		{"Create", "Create", workspace.ErrNotFound, http.StatusNotFound, "Workspace not found"},
		{"Delete", "Delete", ErrNotFound, http.StatusNotFound, "Quiz not found"},
		{"Submit", "GetForUser", ErrNotFound, http.StatusNotFound, "Quiz not found"},
		{"Submit", "Submit", ErrNotFound, http.StatusNotFound, "Quiz not found"},
		{"ListAttempts", "GetForUser", ErrNotFound, http.StatusNotFound, "Quiz not found"},
		{"GetAttempt", "GetAttemptForUser", ErrNotFound, http.StatusNotFound, "Quiz not found"},
		{"GetAttempt", "GetAttemptForUser", ErrAttemptNotFound, http.StatusNotFound, "Attempt not found"},
		{"Create", "GetMembership", dbDown, http.StatusInternalServerError, ""},
		{"Create", "Create", dbDown, http.StatusInternalServerError, ""},
		{"List", "List", dbDown, http.StatusInternalServerError, ""},
		{"Get", "GetForUser", dbDown, http.StatusInternalServerError, ""},
		{"Get", "Questions", dbDown, http.StatusInternalServerError, ""},
		{"Delete", "GetForUser", dbDown, http.StatusInternalServerError, ""},
		{"Delete", "Delete", dbDown, http.StatusInternalServerError, ""},
		{"Submit", "GetForUser", dbDown, http.StatusInternalServerError, ""},
		{"Submit", "Submit", dbDown, http.StatusInternalServerError, ""},
		{"ListAttempts", "GetForUser", dbDown, http.StatusInternalServerError, ""},
		{"ListAttempts", "ListAttempts", dbDown, http.StatusInternalServerError, ""},
		{"GetAttempt", "GetAttemptForUser", dbDown, http.StatusInternalServerError, ""},
		{"GetAttempt", "AttemptAnswers", dbDown, http.StatusInternalServerError, ""},
	} {
		label := tt.call + ", when " + tt.fails + " fails with " + tt.err.Error()
		repo := newFakeRepository()
		repo.attempts = []db.QuizAttempt{{ID: 1, QuizID: quizID, UserID: owner, Total: 1}} // for GetAttempt
		repo.fail[tt.fails] = tt.err
		err := calls[tt.call](NewService(repo, Limits{}))
		if tt.status != http.StatusInternalServerError {
			wantAppError(t, label, err, tt.status, tt.message)
			continue
		}
		if got := response.FromError(err); got.Status != http.StatusInternalServerError || !errors.Is(err, dbDown) {
			t.Errorf("%s: got %v (%d), want a 500 that keeps the cause", label, err, got.Status)
		}
	}
}

func TestHasRepeats(t *testing.T) {
	for _, tt := range []struct {
		ids  []int64
		want bool
	}{
		{nil, false},
		{[]int64{1}, false},
		{[]int64{3, 1, 2}, false},
		{[]int64{3, 1, 3}, true},
		{[]int64{5, 5}, true},
	} {
		if got := hasRepeats(tt.ids); got != tt.want {
			t.Errorf("hasRepeats(%v) = %v, want %v", tt.ids, got, tt.want)
		}
	}
}
