package quiz

import (
	"cmp"
	"context"
	"encoding/json"
	"slices"
	"time"

	"github.com/aytan04/studya/internal/db"
	"github.com/aytan04/studya/internal/workspace"
)

// The fake's people and rows. Workspace 100 has an owner, an editor and a
// member, three questions (A, B and C) and quiz 50, which holds A and B.
// The outsider is not in it: they own workspace 200, with a question and
// quiz 60 of its own. Workspace 300 belongs to the owner and is empty.
const (
	owner    int64 = 1
	editor   int64 = 2
	member   int64 = 3
	outsider int64 = 4

	workspaceID      int64 = 100
	otherWorkspaceID int64 = 200
	emptyWorkspaceID int64 = 300

	questionA     int64 = 11 // multiple_choice, in workspace 100
	questionB     int64 = 12 // true_false, in workspace 100
	questionC     int64 = 13 // short_answer, in workspace 100
	otherQuestion int64 = 21 // in workspace 200

	quizID      int64 = 50 // "Week 1", in workspace 100
	otherQuizID int64 = 60 // in workspace 200
	noQuizID    int64 = 99 // no quiz has this id
)

// fakeTime is the fake's clock. It is not in UTC, so the tests see that the
// answers give times in UTC.
var fakeTime = time.Date(2026, 12, 1, 9, 0, 0, 0, time.FixedZone("UTC+4", 4*60*60))

// fakeQuestion is a question of the fake, with the workspace it is in.
type fakeQuestion struct {
	workspaceID int64
	row         db.ListQuizQuestionsRow // Position is set per quiz
}

// createCall is what one Create got.
type createCall struct {
	workspaceID, userID int64
	title               string
	questionIDs         []int64
}

// fakeRepository is the Repository in memory. Like the SQL, Create and Delete
// find the workspace or the quiz only when the user may edit it, and Create
// takes only questions of the quiz's workspace.
type fakeRepository struct {
	roles     map[int64]map[int64]workspace.Role // workspace id → user id → role
	questions map[int64]fakeQuestion
	quizzes   map[int64]db.Quiz
	inQuiz    map[int64][]int64 // quiz id → the ids of its questions, in order
	attempts  []db.QuizAttempt
	answers   map[int64][]db.AttemptAnswer // attempt id → its answers, in order
	users     map[int64]string             // user id → name
	nextID    int64
	// fail makes a method return an error instead of doing its work: the key
	// is the method's name.
	fail    map[string]error
	created []createCall
	deleted []int64
	pages   [][2]int // the limit and offset of each ListAttempts
}

var _ Repository = (*fakeRepository)(nil)

func newFakeRepository() *fakeRepository {
	f := &fakeRepository{
		roles: map[int64]map[int64]workspace.Role{
			workspaceID:      {owner: workspace.RoleOwner, editor: workspace.RoleEditor, member: workspace.RoleMember},
			otherWorkspaceID: {outsider: workspace.RoleOwner},
			emptyWorkspaceID: {owner: workspace.RoleOwner},
		},
		questions: map[int64]fakeQuestion{},
		quizzes:   map[int64]db.Quiz{},
		inQuiz:    map[int64][]int64{},
		answers:   map[int64][]db.AttemptAnswer{},
		users:     map[int64]string{owner: "Ana", editor: "Elçin", member: "Murad", outsider: "Orxan"},
		nextID:    70,
		fail:      map[string]error{},
	}
	f.addQuestion(questionA, workspaceID, "multiple_choice", `["Mitosis","Meiosis","Osmosis","Fission"]`, "Mitosis")
	f.addQuestion(questionB, workspaceID, "true_false", `["True","False"]`, "True")
	f.addQuestion(questionC, workspaceID, "short_answer", `[]`, "Bakı")
	f.addQuestion(otherQuestion, otherWorkspaceID, "true_false", `["True","False"]`, "False")
	by := owner
	f.quizzes[quizID] = db.Quiz{ID: quizID, WorkspaceID: workspaceID, Title: "Week 1", CreatedByID: &by, CreatedAt: fakeTime}
	f.inQuiz[quizID] = []int64{questionA, questionB}
	byOutsider := outsider
	f.quizzes[otherQuizID] = db.Quiz{ID: otherQuizID, WorkspaceID: otherWorkspaceID, Title: "Atoms", CreatedByID: &byOutsider, CreatedAt: fakeTime}
	f.inQuiz[otherQuizID] = []int64{otherQuestion}
	return f
}

func (f *fakeRepository) addQuestion(id, workspaceID int64, typ, options, answer string) {
	f.questions[id] = fakeQuestion{workspaceID, db.ListQuizQuestionsRow{
		ID: id, Type: typ, Difficulty: "medium", Text: "What is question " + typ + "?",
		Options: json.RawMessage(options), CorrectAnswer: answer, Explanation: "Page 1.",
	}}
}

// mayEdit is the check of the SQL that changes a quiz: owner or editor.
func (f *fakeRepository) mayEdit(workspaceID, userID int64) bool {
	role := f.roles[workspaceID][userID]
	return role == workspace.RoleOwner || role == workspace.RoleEditor
}

func (f *fakeRepository) GetMembership(_ context.Context, workspaceID, userID int64) (workspace.Role, error) {
	if err := f.fail["GetMembership"]; err != nil {
		return "", err
	}
	role, ok := f.roles[workspaceID][userID]
	if !ok {
		return "", workspace.ErrNotMember
	}
	return role, nil
}

func (f *fakeRepository) Create(_ context.Context, workspaceID, userID int64, title string, questionIDs []int64) (db.Quiz, []db.ListQuizQuestionsRow, error) {
	f.created = append(f.created, createCall{workspaceID, userID, title, slices.Clone(questionIDs)})
	if err := f.fail["Create"]; err != nil {
		return db.Quiz{}, nil, err
	}
	if !f.mayEdit(workspaceID, userID) {
		return db.Quiz{}, nil, workspace.ErrNotFound
	}
	for _, id := range questionIDs {
		if q, ok := f.questions[id]; !ok || q.workspaceID != workspaceID {
			return db.Quiz{}, nil, ErrInvalidQuestions
		}
	}
	f.nextID++
	by := userID
	qz := db.Quiz{ID: f.nextID, WorkspaceID: workspaceID, Title: title, CreatedByID: &by, CreatedAt: fakeTime}
	f.quizzes[qz.ID] = qz
	f.inQuiz[qz.ID] = slices.Clone(questionIDs)
	rows, _ := f.Questions(context.Background(), qz.ID)
	return qz, rows, nil
}

// List gives the quizzes newest first, as ListQuizzes does, with 0 as the
// best percentage of a user without attempts.
func (f *fakeRepository) List(_ context.Context, workspaceID, userID int64) ([]db.ListQuizzesRow, error) {
	if err := f.fail["List"]; err != nil {
		return nil, err
	}
	rows := []db.ListQuizzesRow{}
	for _, qz := range f.quizzes {
		if qz.WorkspaceID != workspaceID {
			continue
		}
		row := db.ListQuizzesRow{ID: qz.ID, WorkspaceID: qz.WorkspaceID, Title: qz.Title, CreatedByID: qz.CreatedByID,
			CreatedAt: qz.CreatedAt, QuestionCount: int64(len(f.inQuiz[qz.ID]))}
		for _, a := range f.attempts {
			if a.QuizID == qz.ID && a.UserID == userID {
				row.MyAttemptCount++
				row.MyBestPercentage = max(row.MyBestPercentage, a.Percentage)
			}
		}
		rows = append(rows, row)
	}
	slices.SortFunc(rows, func(a, b db.ListQuizzesRow) int {
		return cmp.Or(b.CreatedAt.Compare(a.CreatedAt), cmp.Compare(b.ID, a.ID))
	})
	return rows, nil
}

func (f *fakeRepository) GetForUser(_ context.Context, id, userID int64) (db.GetQuizForUserRow, error) {
	if err := f.fail["GetForUser"]; err != nil {
		return db.GetQuizForUserRow{}, err
	}
	qz, ok := f.quizzes[id]
	role, inWorkspace := f.roles[qz.WorkspaceID][userID]
	if !ok || !inWorkspace {
		return db.GetQuizForUserRow{}, ErrNotFound
	}
	return db.GetQuizForUserRow{ID: qz.ID, WorkspaceID: qz.WorkspaceID, Title: qz.Title, CreatedByID: qz.CreatedByID,
		CreatedAt: qz.CreatedAt, Role: string(role)}, nil
}

func (f *fakeRepository) Questions(_ context.Context, quizID int64) ([]db.ListQuizQuestionsRow, error) {
	if err := f.fail["Questions"]; err != nil {
		return nil, err
	}
	rows := []db.ListQuizQuestionsRow{}
	for i, id := range f.inQuiz[quizID] {
		row := f.questions[id].row
		row.Position = int32(i + 1) //nolint:gosec // G115: a quiz has at most 100 questions
		rows = append(rows, row)
	}
	return rows, nil
}

// Submit does what Repository.Submit does: the membership again, the quiz's
// questions to grade, and the attempt that grade returns, with the copies.
func (f *fakeRepository) Submit(_ context.Context, quizID, userID int64, grade func([]Question) (Graded, error)) (db.QuizAttempt, []db.AttemptAnswer, error) {
	if err := f.fail["Submit"]; err != nil {
		return db.QuizAttempt{}, nil, err
	}
	qz, ok := f.quizzes[quizID]
	if _, in := f.roles[qz.WorkspaceID][userID]; !ok || !in {
		return db.QuizAttempt{}, nil, ErrNotFound
	}
	rows, _ := f.Questions(context.Background(), quizID)
	questions := make([]Question, 0, len(rows))
	for _, r := range rows {
		questions = append(questions, toQuestion(r))
	}
	g, err := grade(questions)
	if err != nil {
		return db.QuizAttempt{}, nil, err
	}
	f.nextID++
	a := db.QuizAttempt{ID: f.nextID, QuizID: quizID, UserID: userID, Score: g.Score, Total: g.Total,
		Percentage: g.Percentage, SubmittedAt: fakeTime}
	f.attempts = append(f.attempts, a)
	answers := []db.AttemptAnswer{}
	for i, ga := range g.Answers {
		id := ga.Question.ID
		answers = append(answers, db.AttemptAnswer{ID: int64(i + 1), AttemptID: a.ID, QuestionID: &id, Answer: ga.Answer,
			IsCorrect: ga.Correct, Position: ga.Question.Position, QuestionType: string(ga.Question.Type),
			QuestionText: ga.Question.Text, QuestionOptions: optionsJSON(ga.Question.Options),
			CorrectAnswer: ga.Question.CorrectAnswer, Explanation: ga.Question.Explanation, Answered: ga.Answered})
	}
	f.answers[a.ID] = answers
	return a, answers, nil
}

// ListAttempts gives the attempts newest first, a page at a time, as the
// query does: only the user's own when userID is set.
func (f *fakeRepository) ListAttempts(_ context.Context, quizID int64, userID *int64, limit, offset int) ([]db.ListAttemptsRow, error) {
	f.pages = append(f.pages, [2]int{limit, offset})
	if err := f.fail["ListAttempts"]; err != nil {
		return nil, err
	}
	rows := []db.ListAttemptsRow{}
	for _, a := range f.attempts {
		if a.QuizID != quizID || (userID != nil && a.UserID != *userID) {
			continue
		}
		rows = append(rows, db.ListAttemptsRow{ID: a.ID, UserID: a.UserID, UserName: f.users[a.UserID], Score: a.Score,
			Total: a.Total, Percentage: a.Percentage, SubmittedAt: a.SubmittedAt})
	}
	slices.SortFunc(rows, func(a, b db.ListAttemptsRow) int {
		return cmp.Or(b.SubmittedAt.Compare(a.SubmittedAt), cmp.Compare(b.ID, a.ID))
	})
	rows = rows[min(offset, len(rows)):]
	return rows[:min(limit, len(rows))], nil
}

// GetAttemptForUser finds the attempt only at its own quiz, and only for a
// member of the quiz's workspace, as the query does.
func (f *fakeRepository) GetAttemptForUser(_ context.Context, quizID, attemptID, userID int64) (db.QuizAttempt, workspace.Role, error) {
	if err := f.fail["GetAttemptForUser"]; err != nil {
		return db.QuizAttempt{}, "", err
	}
	qz, ok := f.quizzes[quizID]
	role, in := f.roles[qz.WorkspaceID][userID]
	if !ok || !in {
		return db.QuizAttempt{}, "", ErrNotFound
	}
	for _, a := range f.attempts {
		if a.ID == attemptID && a.QuizID == quizID {
			return a, role, nil
		}
	}
	return db.QuizAttempt{}, "", ErrAttemptNotFound
}

func (f *fakeRepository) AttemptAnswers(_ context.Context, attemptID int64) ([]db.AttemptAnswer, error) {
	if err := f.fail["AttemptAnswers"]; err != nil {
		return nil, err
	}
	if list, ok := f.answers[attemptID]; ok {
		return list, nil
	}
	return []db.AttemptAnswer{}, nil
}

func (f *fakeRepository) Delete(_ context.Context, id, userID int64) error {
	if err := f.fail["Delete"]; err != nil {
		return err
	}
	qz, ok := f.quizzes[id]
	if !ok || !f.mayEdit(qz.WorkspaceID, userID) {
		return ErrNotFound
	}
	delete(f.quizzes, id)
	delete(f.inQuiz, id)
	f.attempts = slices.DeleteFunc(f.attempts, func(a db.QuizAttempt) bool { return a.QuizID == id })
	f.deleted = append(f.deleted, id)
	return nil
}
