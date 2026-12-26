package question

import (
	"encoding/json"
	"time"

	"github.com/aytan04/studya/internal/db"
)

// The request and response bodies of the question endpoints. Times go out in
// UTC. All the names are those of the specs: day 12 (PART 1, 6 and 7) and
// day 13 (PART 1 and 2).

// GenerateRequest is the body of POST /questions. Only workbenchId is
// required; newPlan fills in the rest: 10 questions, of every type, of mixed
// difficulty, in the language of the files. Because of omitempty, a count of
// 0 is the same as none, and so is an empty list of types. Repeated types
// count once.
type GenerateRequest struct {
	WorkbenchID  int64    `json:"workbenchId" binding:"required,gt=0"`
	Count        int      `json:"count" binding:"omitempty,min=1,max=20"`
	Types        []string `json:"types" binding:"omitempty,max=3,dive,oneof=multiple_choice true_false short_answer"`
	Difficulty   string   `json:"difficulty" binding:"omitempty,oneof=easy medium hard mixed"`
	Language     string   `json:"language" binding:"omitempty,max=30"`
	Instructions string   `json:"instructions" binding:"omitempty,max=500"`
}

// GenerateResponse is the answer of POST /questions. Created may be lower
// than Requested when the AI gave too few good questions: that is no error.
type GenerateResponse struct {
	Requested int                `json:"requested"`
	Created   int                `json:"created"`
	Questions []QuestionResponse `json:"questions"`
}

// ListQuery is the query of GET /questions?workbenchId=, which the handler
// binds with c.ShouldBindQuery.
type ListQuery struct {
	WorkbenchID int64 `form:"workbenchId" binding:"required,gt=0"`
}

// UpdateRequest is the body of PATCH /questions/:id. Every field may be left
// out, but not all of them: one that is sent replaces the question's value,
// the others stay. A nil Options is a list that was not sent, and [] one
// that was sent empty, as a pointer would tell them apart. The question that
// results must follow the rules (see Normalize): a true_false question gets
// the options ["True", "False"] and a short_answer one none, whatever is
// sent. The max values are those Normalize checks again, after trimming.
type UpdateRequest struct {
	Type          *string  `json:"type" binding:"omitempty,oneof=multiple_choice true_false short_answer"`
	Difficulty    *string  `json:"difficulty" binding:"omitempty,oneof=easy medium hard"`
	Text          *string  `json:"text" binding:"omitempty,max=1000"`
	Options       []string `json:"options" binding:"omitempty,max=4,dive,max=300"`
	CorrectAnswer *string  `json:"correctAnswer" binding:"omitempty,max=300"`
	Explanation   *string  `json:"explanation" binding:"omitempty,max=1000"`
}

// empty reports whether the request changes nothing.
func (r UpdateRequest) empty() bool {
	return r.Type == nil && r.Difficulty == nil && r.Text == nil && r.Options == nil &&
		r.CorrectAnswer == nil && r.Explanation == nil
}

// RegenerateRequest is the body of POST /questions/:id/regenerate. Every
// field may be left out, and so may the whole body: the new question then
// has the old one's type and difficulty. Instructions are the teacher's
// wishes for the new question, as in GenerateRequest, but shorter.
type RegenerateRequest struct {
	Instructions string `json:"instructions" binding:"omitempty,max=300"`
	Type         string `json:"type" binding:"omitempty,oneof=multiple_choice true_false short_answer"`
	Difficulty   string `json:"difficulty" binding:"omitempty,oneof=easy medium hard"`
}

// ExportQuery is the query of GET /questions/export/pdf. Answers says where
// the PDF shows the correct answers: "end" (the default) in an answer key
// after the questions, "inline" under each question, "none" nowhere.
type ExportQuery struct {
	WorkbenchID int64  `form:"workbenchId" binding:"required,gt=0"`
	Answers     string `form:"answers" binding:"omitempty,oneof=end inline none"`
}

// QuestionResponse is a question as the API sends one. Options are the 4
// choices of a multiple_choice question, ["True", "False"] for a true_false
// one, and [] for a short_answer one. CorrectAnswer is always one of the
// options, or the model answer of a short_answer question.
type QuestionResponse struct {
	ID            int64     `json:"id"`
	WorkbenchID   int64     `json:"workbenchId"`
	Type          string    `json:"type"`
	Difficulty    string    `json:"difficulty"`
	Text          string    `json:"text"`
	Options       []string  `json:"options"`
	CorrectAnswer string    `json:"correctAnswer"`
	Explanation   string    `json:"explanation"`
	CreatedAt     time.Time `json:"createdAt"`
	UpdatedAt     time.Time `json:"updatedAt"`
}

func toResponse(q db.Question) QuestionResponse {
	return QuestionResponse{
		ID:            q.ID,
		WorkbenchID:   q.WorkbenchID,
		Type:          q.Type,
		Difficulty:    q.Difficulty,
		Text:          q.Text,
		Options:       OptionsOf(q.Options),
		CorrectAnswer: q.CorrectAnswer,
		Explanation:   q.Explanation,
		CreatedAt:     q.CreatedAt.UTC(),
		UpdatedAt:     q.UpdatedAt.UTC(),
	}
}

// toResponses never returns nil, so no questions go out as [], not null.
func toResponses(rows []db.Question) []QuestionResponse {
	list := make([]QuestionResponse, 0, len(rows))
	for _, q := range rows {
		list = append(list, toResponse(q))
	}
	return list
}

// OptionsOf reads the options column, which this package always writes as a
// JSON list of strings (optionsJSON). Anything else, which only a row made by
// hand could hold, goes out as an empty list. Package quiz reads the
// questions of a quiz with it too.
func OptionsOf(raw json.RawMessage) []string {
	var list []string
	if err := json.Unmarshal(raw, &list); err != nil || list == nil {
		return []string{}
	}
	return list
}

// optionsJSON is what the options column gets: a JSON list, [] when there
// are none, never JSON null.
func optionsJSON(options []string) json.RawMessage {
	if options == nil {
		options = []string{}
	}
	b, _ := json.Marshal(options) // a list of strings always encodes
	return b
}
