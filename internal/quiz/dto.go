package quiz

import (
	"time"

	"github.com/aytan04/studya/internal/db"
	"github.com/aytan04/studya/internal/question"
)

// The request and response bodies of the quiz endpoints. Times go out in
// UTC. All the names are those of the spec: day 15 (PART 2, 4 and 5).

// CreateRequest is the body of POST /quizzes. QuestionIDs are the quiz's
// questions in their order: the first is question 1. They may come from
// any workbench of the workspace.
type CreateRequest struct {
	WorkspaceID int64   `json:"workspaceId" binding:"required,gt=0"`
	Title       string  `json:"title" binding:"required,max=200"`
	QuestionIDs []int64 `json:"questionIds" binding:"required,min=1,max=100,dive,gt=0"`
}

// ListQuery is the query of GET /quizzes?workspaceId=, which the handler
// binds with c.ShouldBindQuery.
type ListQuery struct {
	WorkspaceID int64 `form:"workspaceId" binding:"required,gt=0"`
}

// GetQuery is the query of GET /quizzes/:id. WithAnswers adds the correct
// answers and the explanations: only the owner and editors may ask for them.
type GetQuery struct {
	WithAnswers bool `form:"withAnswers"`
}

// QuizResponse is a quiz with its questions, in their order: the answer of
// GET /quizzes/:id, and of POST /quizzes.
type QuizResponse struct {
	ID          int64          `json:"id"`
	WorkspaceID int64          `json:"workspaceId"`
	Title       string         `json:"title"`
	CreatedAt   time.Time      `json:"createdAt"`
	Questions   []QuizQuestion `json:"questions"`
}

// QuizQuestion is a question of a quiz. Position is its place in the quiz,
// from 1. Options are as in question.QuestionResponse. CorrectAnswer and
// Explanation are left out (the keys too) unless the request asked for them
// with withAnswers=true: this is what a student sees while answering.
type QuizQuestion struct {
	ID            int64    `json:"id"`
	Position      int32    `json:"position"`
	Type          string   `json:"type"`
	Difficulty    string   `json:"difficulty"`
	Text          string   `json:"text"`
	Options       []string `json:"options"`
	CorrectAnswer *string  `json:"correctAnswer,omitempty"`
	Explanation   *string  `json:"explanation,omitempty"`
}

// QuizSummary is a quiz in the list of GET /quizzes?workspaceId=.
// MyAttemptCount and MyBestPercentage are about the signed-in user's own
// attempts at it: MyBestPercentage is null while they have made none.
type QuizSummary struct {
	ID               int64     `json:"id"`
	WorkspaceID      int64     `json:"workspaceId"`
	Title            string    `json:"title"`
	QuestionCount    int64     `json:"questionCount"`
	CreatedByID      *int64    `json:"createdById"`
	CreatedAt        time.Time `json:"createdAt"`
	MyAttemptCount   int64     `json:"myAttemptCount"`
	MyBestPercentage *int32    `json:"myBestPercentage"`
}

// SubmitRequest is the body of POST /quizzes/:id/attempts: answers to some
// or all of the quiz's questions, each at most once. A question without an
// answer here, or with an empty one, is skipped.
type SubmitRequest struct {
	Answers []AnswerInput `json:"answers" binding:"required,max=100,dive"`
}

// AnswerInput is one answer: the option's text for a multiple_choice
// question, "True" or "False" (or doğru, yanlış) for a true_false one, and
// the typed text for a short_answer one.
type AnswerInput struct {
	QuestionID int64  `json:"questionId" binding:"required,gt=0"`
	Answer     string `json:"answer" binding:"max=500"`
}

// AttemptResult is an attempt with its graded answers: the answer of POST
// /quizzes/:id/attempts and of GET /quizzes/:id/attempts/:attemptId. All of
// it comes from the attempt's copies of its questions, as they were graded,
// never from the questions as they are now. After an attempt, the student
// may see the correct answers.
type AttemptResult struct {
	ID          int64           `json:"id"`
	QuizID      int64           `json:"quizId"`
	Score       int32           `json:"score"`
	Total       int32           `json:"total"`
	Percentage  int32           `json:"percentage"`
	SubmittedAt time.Time       `json:"submittedAt"`
	Answers     []AttemptAnswer `json:"answers"`
}

// AttemptAnswer is one graded answer, with the copy of its question.
// QuestionID is null once the question has been deleted. YourAnswer is ""
// for a question that was skipped (Answered false).
type AttemptAnswer struct {
	QuestionID    *int64   `json:"questionId"`
	Position      int32    `json:"position"`
	Type          string   `json:"type"`
	Text          string   `json:"text"`
	Options       []string `json:"options"`
	YourAnswer    string   `json:"yourAnswer"`
	Answered      bool     `json:"answered"`
	IsCorrect     bool     `json:"isCorrect"`
	CorrectAnswer string   `json:"correctAnswer"`
	Explanation   string   `json:"explanation"`
}

// AttemptsQuery is the query of GET /quizzes/:id/attempts. All asks for
// everyone's attempts, not only the user's own: the owner and editors only.
// Limit is the size of a page, 20 when it is left out; Offset is how many
// attempts come before the page.
type AttemptsQuery struct {
	All    bool `form:"all"`
	Limit  int  `form:"limit" binding:"omitempty,min=1,max=100"`
	Offset int  `form:"offset" binding:"omitempty,min=0,max=1000000"`
}

// AttemptSummary is an attempt in the list of GET /quizzes/:id/attempts,
// without its answers, with the name of the user who made it.
type AttemptSummary struct {
	ID          int64     `json:"id"`
	UserID      int64     `json:"userId"`
	UserName    string    `json:"userName"`
	Score       int32     `json:"score"`
	Total       int32     `json:"total"`
	Percentage  int32     `json:"percentage"`
	SubmittedAt time.Time `json:"submittedAt"`
}

// toAttemptSummaries never returns nil, so no attempts go out as [], not
// null.
func toAttemptSummaries(rows []db.ListAttemptsRow) []AttemptSummary {
	list := make([]AttemptSummary, 0, len(rows))
	for _, r := range rows {
		list = append(list, AttemptSummary{
			ID:          r.ID,
			UserID:      r.UserID,
			UserName:    r.UserName,
			Score:       r.Score,
			Total:       r.Total,
			Percentage:  r.Percentage,
			SubmittedAt: r.SubmittedAt.UTC(),
		})
	}
	return list
}

// toAttemptResult is the attempt with its answers, which come in the quiz's
// order. Answers is never nil, so an attempt without answers goes out with
// [], not null.
func toAttemptResult(a db.QuizAttempt, rows []db.AttemptAnswer) AttemptResult {
	answers := make([]AttemptAnswer, 0, len(rows))
	for _, r := range rows {
		answers = append(answers, AttemptAnswer{
			QuestionID:    r.QuestionID,
			Position:      r.Position,
			Type:          r.QuestionType,
			Text:          r.QuestionText,
			Options:       question.OptionsOf(r.QuestionOptions),
			YourAnswer:    r.Answer,
			Answered:      r.Answered,
			IsCorrect:     r.IsCorrect,
			CorrectAnswer: r.CorrectAnswer,
			Explanation:   r.Explanation,
		})
	}
	return AttemptResult{
		ID:          a.ID,
		QuizID:      a.QuizID,
		Score:       a.Score,
		Total:       a.Total,
		Percentage:  a.Percentage,
		SubmittedAt: a.SubmittedAt.UTC(),
		Answers:     answers,
	}
}

// toQuestion reads a row of ListQuizQuestions.
func toQuestion(row db.ListQuizQuestionsRow) Question {
	return Question{
		ID:            row.ID,
		Position:      row.Position,
		Type:          question.Type(row.Type),
		Difficulty:    row.Difficulty,
		Text:          row.Text,
		Options:       question.OptionsOf(row.Options),
		CorrectAnswer: row.CorrectAnswer,
		Explanation:   row.Explanation,
	}
}

// toResponse is the quiz with its questions, with their answers only when
// withAnswers is true. Questions is never nil, so a quiz that lost all its
// questions goes out with [], not null.
func toResponse(qz db.Quiz, rows []db.ListQuizQuestionsRow, withAnswers bool) QuizResponse {
	questions := make([]QuizQuestion, 0, len(rows))
	for _, row := range rows {
		questions = append(questions, toQuizQuestion(toQuestion(row), withAnswers))
	}
	return QuizResponse{
		ID:          qz.ID,
		WorkspaceID: qz.WorkspaceID,
		Title:       qz.Title,
		CreatedAt:   qz.CreatedAt.UTC(),
		Questions:   questions,
	}
}

func toQuizQuestion(q Question, withAnswers bool) QuizQuestion {
	out := QuizQuestion{
		ID:         q.ID,
		Position:   q.Position,
		Type:       string(q.Type),
		Difficulty: q.Difficulty,
		Text:       q.Text,
		Options:    q.Options,
	}
	if withAnswers {
		out.CorrectAnswer, out.Explanation = &q.CorrectAnswer, &q.Explanation
	}
	return out
}

// toSummaries never returns nil, so no quizzes go out as [], not null.
func toSummaries(rows []db.ListQuizzesRow) []QuizSummary {
	list := make([]QuizSummary, 0, len(rows))
	for _, r := range rows {
		s := QuizSummary{
			ID:             r.ID,
			WorkspaceID:    r.WorkspaceID,
			Title:          r.Title,
			QuestionCount:  r.QuestionCount,
			CreatedByID:    r.CreatedByID,
			CreatedAt:      r.CreatedAt.UTC(),
			MyAttemptCount: r.MyAttemptCount,
		}
		// The query gives 0 for "no attempts" (see ListQuizzes).
		if r.MyAttemptCount > 0 {
			best := r.MyBestPercentage
			s.MyBestPercentage = &best
		}
		list = append(list, s)
	}
	return list
}
