package question

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/aytan04/studya/internal/ai"
	"github.com/aytan04/studya/internal/ai/aitest"
	"github.com/aytan04/studya/internal/auth"
	"github.com/aytan04/studya/internal/config"
	"github.com/aytan04/studya/internal/middleware"
	"github.com/aytan04/studya/internal/response"
)

func TestMain(m *testing.M) {
	gin.SetMode(gin.TestMode)
	response.UseJSONFieldNames()
	os.Exit(m.Run())
}

// notRevoked is a blocklist without a single token on it.
type notRevoked struct{}

func (notRevoked) Revoke(context.Context, string, time.Time) error { return nil }
func (notRevoked) IsRevoked(context.Context, string) (bool, error) { return false, nil }

// testAPI is the question routes behind the real RequireAuth and
// ErrorHandler, on the service of st.
type testAPI struct {
	st     *svcTest
	r      *gin.Engine
	tokens *auth.TokenManager
}

func newTestAPI(t *testing.T) testAPI {
	t.Helper()
	st := newSvcTest(t)
	tokens := auth.NewTokenManager(&config.Config{
		JWTAccessSecret:  "test-access-secret-at-least-32-chars",
		JWTRefreshSecret: "test-refresh-secret-at-least-32-chars",
		JWTAccessTTL:     time.Minute,
		JWTRefreshTTL:    time.Hour,
	})
	r := gin.New()
	r.Use(middleware.ErrorHandler())
	signedIn := gin.HandlersChain{auth.NewAuthenticator(tokens, notRevoked{}, slog.New(slog.DiscardHandler)).RequireAuth()}
	RegisterRoutes(r, NewHandler(st.svc), signedIn)
	return testAPI{st: st, r: r, tokens: tokens}
}

// call sends method path with body as userID, and returns the recorder.
func (a testAPI) call(t *testing.T, userID int64, method, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	pair, err := a.tokens.Issue(userID)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+pair.AccessToken)
	rec := httptest.NewRecorder()
	a.r.ServeHTTP(rec, req)
	return rec
}

// expect is call, and fails the test unless the status is want.
func (a testAPI) expect(t *testing.T, label string, userID int64, method, path, body string, want int) *httptest.ResponseRecorder {
	t.Helper()
	rec := a.call(t, userID, method, path, body)
	if rec.Code != want {
		t.Errorf("%s: got %d %s, want %d", label, rec.Code, rec.Body, want)
	}
	return rec
}

// failure decodes an error body.
func failure(t *testing.T, rec *httptest.ResponseRecorder) response.Failure {
	t.Helper()
	var f response.Failure
	if err := json.Unmarshal(rec.Body.Bytes(), &f); err != nil {
		t.Fatalf("cannot decode %s: %v", rec.Body, err)
	}
	return f
}

// The binding refuses a bad body before the service runs: 400, with the
// field named as the JSON names it.
func TestGenerateRefusesABadBody(t *testing.T) {
	tests := []struct {
		name, body, field string // field: "" when the message says it all
	}{
		{"no workbenchId", `{}`, "workbenchId"},
		{"a workbenchId of 0", `{"workbenchId": 0}`, "workbenchId"},
		{"a count over 20", `{"workbenchId": 10, "count": 21}`, "count"},
		{"a count below 1", `{"workbenchId": 10, "count": -1}`, "count"},
		{"an unknown type", `{"workbenchId": 10, "types": ["essay"]}`, "types[0]"},
		{"four types", `{"workbenchId": 10, "types": ["true_false", "true_false", "short_answer", "multiple_choice"]}`, "types"},
		{"an unknown difficulty", `{"workbenchId": 10, "difficulty": "extreme"}`, "difficulty"},
		{"a language of 31 characters", fmt.Sprintf(`{"workbenchId": 10, "language": %q}`, strings.Repeat("a", 31)), "language"},
		{"instructions of 501 characters", fmt.Sprintf(`{"workbenchId": 10, "instructions": %q}`, strings.Repeat("é", 501)), "instructions"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			a := newTestAPI(t)
			rec := a.expect(t, tt.name, editor, http.MethodPost, "/questions", tt.body, http.StatusBadRequest)
			f := failure(t, rec)
			if f.Message != "Validation failed" || len(f.Errors) != 1 || f.Errors[0].Field != tt.field {
				t.Errorf("got %s, want Validation failed for %q", rec.Body, tt.field)
			}
			a.st.wantStoppedBeforeTheLock()
		})
	}
	t.Run("not JSON", func(t *testing.T) {
		a := newTestAPI(t)
		rec := a.expect(t, "not JSON", editor, http.MethodPost, "/questions", `{"workbenchId":`, http.StatusBadRequest)
		if f := failure(t, rec); f.Message != "Invalid JSON body" {
			t.Errorf("got %s, want Invalid JSON body", rec.Body)
		}
	})
}

// A count of 0 and an empty list of types are the same as none: the
// defaults.
func TestGenerateTakesZeroAsTheDefault(t *testing.T) {
	a := newTestAPI(t)
	a.expect(t, "count 0", editor, http.MethodPost, "/questions", `{"workbenchId": 10, "count": 0, "types": []}`, http.StatusCreated)
	if p := a.st.gen.Calls()[0].Request.Prompt; !strings.HasPrefix(p, "Write 10 questions") ||
		!strings.Contains(p, "Types: multiple_choice, true_false, short_answer.") {
		t.Errorf("prompt:\n%s\nwant the defaults", p)
	}
}

// POST answers 201 with {requested, created, questions}, each question in the
// frontend's fields; GET answers them all.
func TestGenerateAndListOverHTTP(t *testing.T) {
	a := newTestAPI(t)
	rec := a.expect(t, "POST", editor, http.MethodPost, "/questions", `{"workbenchId": 10}`, http.StatusCreated)
	var created struct {
		Success bool                       `json:"success"`
		Data    map[string]json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &created); err != nil || !created.Success {
		t.Fatalf("POST: %s", rec.Body)
	}
	if string(created.Data["requested"]) != "10" || string(created.Data["created"]) != "10" || len(created.Data) != 3 {
		t.Errorf("POST answered %s, want requested 10, created 10, and the questions", rec.Body)
	}
	var questions []map[string]json.RawMessage
	if err := json.Unmarshal(created.Data["questions"], &questions); err != nil || len(questions) != 10 {
		t.Fatalf("the questions: %s", created.Data["questions"])
	}
	for _, key := range []string{"id", "workbenchId", "type", "difficulty", "text", "options", "correctAnswer", "explanation", "createdAt", "updatedAt"} {
		if _, ok := questions[0][key]; !ok {
			t.Errorf("a question lacks %q: %s", key, rec.Body)
		}
	}
	if len(questions[0]) != 10 {
		t.Errorf("a question has %d fields, want 10: %v", len(questions[0]), questions[0])
	}

	rec = a.expect(t, "GET", member, http.MethodGet, "/questions?workbenchId=10", "", http.StatusOK)
	var all struct {
		Data []map[string]json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &all); err != nil || len(all.Data) != 10 {
		t.Fatalf("GET: %s", rec.Body)
	}
	if got := string(all.Data[1]["options"]); got != `["True","False"]` {
		t.Errorf("options of a true_false question: %s, want [True False]", got)
	}
	if got := string(all.Data[2]["options"]); got != "[]" {
		t.Errorf("options of a short_answer question: %s, want [], not null", got)
	}
}

// deadlineRecorder is a ResponseRecorder that takes a write deadline, as the
// server's connection does, and records it.
type deadlineRecorder struct {
	*httptest.ResponseRecorder
	deadline time.Time
}

func (d *deadlineRecorder) SetWriteDeadline(t time.Time) error {
	d.deadline = t
	return nil
}

// POST gets writeDeadline to answer, not the server's 60s; the other routes
// keep the server's.
func TestGenerateGetsItsOwnWriteDeadline(t *testing.T) {
	a := newTestAPI(t)
	pair, err := a.tokens.Issue(editor)
	if err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		method, path, body string
		want               bool
	}{
		{http.MethodPost, "/questions", `{"workbenchId": 10}`, true},
		{http.MethodGet, "/questions?workbenchId=10", "", false},
	} {
		req := httptest.NewRequest(tt.method, tt.path, strings.NewReader(tt.body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+pair.AccessToken)
		rec := &deadlineRecorder{ResponseRecorder: httptest.NewRecorder()}
		start := time.Now()
		a.r.ServeHTTP(rec, req)
		if left := rec.deadline.Sub(start); tt.want && (left < writeDeadline || left > writeDeadline+5*time.Second) {
			t.Errorf("%s: a deadline %v from the start, want %v", tt.method, left, writeDeadline)
		}
		if !tt.want && !rec.deadline.IsZero() {
			t.Errorf("%s: a deadline of its own, want the server's", tt.method)
		}
	}
}

func TestListRefusesABadQuery(t *testing.T) {
	a := newTestAPI(t)
	for _, tt := range []struct{ query, message string }{
		{"", "Validation failed"},
		{"?workbenchId=0", "Validation failed"},
		{"?workbenchId=abc", "Invalid number in the request"},
	} {
		rec := a.expect(t, "GET "+tt.query, member, http.MethodGet, "/questions"+tt.query, "", http.StatusBadRequest)
		if f := failure(t, rec); f.Message != tt.message {
			t.Errorf("GET %s: %s, want %s", tt.query, rec.Body, tt.message)
		}
	}
}

// The waits go out as Retry-After: the user's "ai-generate" limit, and the
// free tier's 429.
func TestGenerateSendsRetryAfter(t *testing.T) {
	t.Run("the user's limit", func(t *testing.T) {
		a := newTestAPI(t)
		a.st.count.err = &response.AppError{Status: http.StatusTooManyRequests, Message: "Too many requests, try again later", RetryAfter: 6 * time.Minute}
		rec := a.expect(t, "over the limit", editor, http.MethodPost, "/questions", `{"workbenchId": 10}`, http.StatusTooManyRequests)
		if got := rec.Header().Get("Retry-After"); got != "360" {
			t.Errorf("Retry-After %q, want 360", got)
		}
	})
	t.Run("the free tier's 429", func(t *testing.T) {
		a := newTestAPI(t)
		a.st.gen.Answers = []aitest.Answer{{Err: ai.RateLimitError(17 * time.Second)}}
		rec := a.expect(t, "a 429", editor, http.MethodPost, "/questions", `{"workbenchId": 10}`, http.StatusTooManyRequests)
		if got := rec.Header().Get("Retry-After"); got != "60" {
			t.Errorf("Retry-After %q, want 60", got)
		}
	})
}

func TestUpdateOverHTTP(t *testing.T) {
	a := newTestAPI(t)
	id := a.st.repo.add(bench, goodQuestions(1, 1)[0])
	path := fmt.Sprintf("/questions/%d", id)

	rec := a.expect(t, "PATCH", editor, http.MethodPatch, path, `{"text": "Which process copies a cell?", "correctAnswer": "meiosis"}`, http.StatusOK)
	var got struct {
		Data QuestionResponse `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil || got.Data.Text != "Which process copies a cell?" || got.Data.CorrectAnswer != "Meiosis" {
		t.Errorf("PATCH: %s", rec.Body)
	}
	for _, tt := range []struct {
		label, path, body, message string
	}{
		{"an id that is no number", "/questions/abc", `{"text": "x"}`, "Invalid id"},
		{"an unknown type", path, `{"type": "essay"}`, "Validation failed"},
		{"five options", path, `{"options": ["a", "b", "c", "d", "e"]}`, "Validation failed"},
		{"an option too long", path, fmt.Sprintf(`{"options": [%q, "b"]}`, strings.Repeat("x", 301)), "Validation failed"},
		{"an answer too long", path, fmt.Sprintf(`{"correctAnswer": %q}`, strings.Repeat("x", 301)), "Validation failed"},
		{"a question that breaks the rules", path, `{"options": ["A1", "B2", "C3", "D4"]}`, "The correct answer must be one of the options"},
		{"three options", path, `{"options": ["a", "b", "c"]}`, "A multiple-choice question needs exactly 4 different options"},
		{"an answer that is no option", path, `{"correctAnswer": "Lyon"}`, "The correct answer must be one of the options"},
		{"nothing", path, `{}`, "Nothing to update"},
		{"only unknown fields", path, `{"question": "Which one?"}`, "Nothing to update"},
	} {
		rec := a.expect(t, tt.label, editor, http.MethodPatch, tt.path, tt.body, http.StatusBadRequest)
		if f := failure(t, rec); f.Message != tt.message {
			t.Errorf("%s: %s, want %s", tt.label, rec.Body, tt.message)
		}
	}
	a.expect(t, "a member", member, http.MethodPatch, path, `{"text": "x"}`, http.StatusForbidden)
	rec = a.expect(t, "an outsider", outsider, http.MethodPatch, path, `{"text": "A better question text?"}`, http.StatusNotFound)
	if f := failure(t, rec); f.Message != "Question not found" {
		t.Errorf("an outsider: %s, want Question not found", rec.Body)
	}
	rec = a.expect(t, "a better text", editor, http.MethodPatch, path, `{"text": "A better question text?"}`, http.StatusOK)
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil || got.Data.Text != "A better question text?" || got.Data.CorrectAnswer != "Meiosis" {
		t.Errorf("PATCH the text: %s", rec.Body)
	}
}

// An AI that takes too long: 504, without Retry-After.
func TestGenerateAnswers504WhenTheAITakesTooLong(t *testing.T) {
	a := newTestAPI(t)
	a.st.gen.Answers = []aitest.Answer{{Err: fmt.Errorf("%w: %w", ai.ErrUnavailable, context.DeadlineExceeded)}}
	rec := a.expect(t, "a timeout", editor, http.MethodPost, "/questions", `{"workbenchId": 10}`, http.StatusGatewayTimeout)
	if f := failure(t, rec); f.Message != msgTooLong || rec.Header().Get("Retry-After") != "" {
		t.Errorf("a timeout: %s, Retry-After %q; want %q and none", rec.Body, rec.Header().Get("Retry-After"), msgTooLong)
	}
}

func TestDeleteOverHTTP(t *testing.T) {
	a := newTestAPI(t)
	id := a.st.repo.add(bench, goodQuestions(1, 1)[0])
	path := fmt.Sprintf("/questions/%d", id)
	a.expect(t, "a member", member, http.MethodDelete, path, "", http.StatusForbidden)
	rec := a.expect(t, "the editor", editor, http.MethodDelete, path, "", http.StatusOK)
	if !strings.Contains(rec.Body.String(), `"data":{"message":"Question deleted"}`) {
		t.Errorf("DELETE: %s", rec.Body)
	}
	a.expect(t, "again", editor, http.MethodDelete, path, "", http.StatusNotFound)
	a.expect(t, "an id that is no number", editor, http.MethodDelete, "/questions/0", "", http.StatusBadRequest)
}

// regenAPI is the test API with the three questions of newRegenTest in the
// workbench, and the AI answering newQuestion. It returns oldQuestion's id.
func regenAPI(t *testing.T) (testAPI, int64) {
	t.Helper()
	a := newTestAPI(t)
	a.st.repo.add(bench, firstOther)
	id := a.st.repo.add(bench, oldQuestion)
	a.st.repo.add(bench, lastOther)
	a.st.gen.Text = answerOf([]Question{newQuestion})
	return a, id
}

// POST /questions/:id/regenerate answers 200 with the question, in the
// fields of GET /questions. The body may be left out, or be {} or null.
func TestRegenerateOverHTTP(t *testing.T) {
	for name, body := range map[string]string{"no body": "", "an empty object": "{}", "null": "null", "only spaces": "  \n"} {
		t.Run(name, func(t *testing.T) {
			a, id := regenAPI(t)
			rec := a.expect(t, name, editor, http.MethodPost, fmt.Sprintf("/questions/%d/regenerate", id), body, http.StatusOK)
			var got struct {
				Success bool                       `json:"success"`
				Data    map[string]json.RawMessage `json:"data"`
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil || !got.Success {
				t.Fatalf("%s", rec.Body)
			}
			if string(got.Data["id"]) != strconv.FormatInt(id, 10) || string(got.Data["text"]) != strconv.Quote(newQuestion.Text) ||
				string(got.Data["type"]) != `"multiple_choice"` || string(got.Data["difficulty"]) != `"medium"` || len(got.Data) != 10 {
				t.Errorf("answered %s, want the new question under the old id, of the old type and difficulty, in 10 fields", rec.Body)
			}
		})
	}
	t.Run("another type", func(t *testing.T) {
		a, id := regenAPI(t)
		a.st.gen.Text = answerOf([]Question{{Type: TrueFalse, Difficulty: "medium", Text: "Mitozdan sonra iki hüceyrə olur.",
			Options: []string{"True", "False"}, CorrectAnswer: "True"}})
		rec := a.expect(t, "true_false", editor, http.MethodPost, fmt.Sprintf("/questions/%d/regenerate", id), `{"type": "true_false"}`, http.StatusOK)
		if !strings.Contains(rec.Body.String(), `"type":"true_false"`) || !strings.Contains(rec.Body.String(), `"options":["True","False"]`) {
			t.Errorf("answered %s, want the true_false question", rec.Body)
		}
	})
}

// The binding refuses a bad body or id before the service runs: 400, with
// the field named as the JSON names it. A member gets 403, an outsider 404.
func TestRegenerateRefusesABadRequest(t *testing.T) {
	tests := []struct {
		name, body, field string
	}{
		{"an unknown type", `{"type": "essay"}`, "type"},
		{"mixed difficulty", `{"difficulty": "mixed"}`, "difficulty"},
		{"instructions of 301 characters", fmt.Sprintf(`{"instructions": %q}`, strings.Repeat("ə", 301)), "instructions"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			a, id := regenAPI(t)
			rec := a.expect(t, tt.name, editor, http.MethodPost, fmt.Sprintf("/questions/%d/regenerate", id), tt.body, http.StatusBadRequest)
			if f := failure(t, rec); f.Message != "Validation failed" || len(f.Errors) != 1 || f.Errors[0].Field != tt.field {
				t.Errorf("got %s, want Validation failed for %q", rec.Body, tt.field)
			}
			if a.st.locks.attempts != 0 || len(a.st.gen.Calls()) != 0 {
				t.Error("the service ran")
			}
		})
	}
	a, id := regenAPI(t)
	path := fmt.Sprintf("/questions/%d/regenerate", id)
	a.expect(t, "instructions of 300 characters", editor, http.MethodPost, path,
		fmt.Sprintf(`{"instructions": %q}`, strings.Repeat("ə", 300)), http.StatusOK)
	for _, tt := range []struct {
		label, path, body string
		userID            int64
		status            int
		message           string
	}{
		{"not JSON", path, `{"type":`, editor, http.StatusBadRequest, "Invalid JSON body"},
		{"a bad id", "/questions/abc/regenerate", "", editor, http.StatusBadRequest, "Invalid id"},
		{"a member", path, "", member, http.StatusForbidden, "You don't have permission to do this"},
		{"an outsider", path, "", outsider, http.StatusNotFound, "Question not found"},
	} {
		rec := a.expect(t, tt.label, tt.userID, http.MethodPost, tt.path, tt.body, tt.status)
		if f := failure(t, rec); f.Message != tt.message {
			t.Errorf("%s: %s, want %q", tt.label, rec.Body, tt.message)
		}
	}
}

// The waits go out as Retry-After: the user's "ai-regenerate" limit, and the
// free tier's 429.
func TestRegenerateSendsRetryAfter(t *testing.T) {
	t.Run("the user's limit", func(t *testing.T) {
		a, id := regenAPI(t)
		a.st.regens.err = &response.AppError{Status: http.StatusTooManyRequests, Message: "Too many requests, try again later", RetryAfter: 2 * time.Minute}
		rec := a.expect(t, "over the limit", editor, http.MethodPost, fmt.Sprintf("/questions/%d/regenerate", id), "", http.StatusTooManyRequests)
		if got := rec.Header().Get("Retry-After"); got != "120" {
			t.Errorf("Retry-After %q, want 120", got)
		}
	})
	t.Run("the free tier's 429", func(t *testing.T) {
		a, id := regenAPI(t)
		a.st.gen.Answers = []aitest.Answer{{Err: ai.RateLimitError(17 * time.Second)}}
		rec := a.expect(t, "a 429", editor, http.MethodPost, fmt.Sprintf("/questions/%d/regenerate", id), "", http.StatusTooManyRequests)
		if got := rec.Header().Get("Retry-After"); got != "60" {
			t.Errorf("Retry-After %q, want 60", got)
		}
		if f := failure(t, rec); f.Message != msgBusy {
			t.Errorf("message %q, want %q", f.Message, msgBusy)
		}
	})
}

// Regenerate gets writeDeadline to answer, as POST /questions does; the PDF
// export keeps the server's.
func TestRegenerateGetsItsOwnWriteDeadline(t *testing.T) {
	a, id := regenAPI(t)
	pair, err := a.tokens.Issue(editor)
	if err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		method, path string
		want         bool
	}{
		{http.MethodPost, fmt.Sprintf("/questions/%d/regenerate", id), true},
		{http.MethodGet, "/questions/export/pdf?workbenchId=10", false},
	} {
		req := httptest.NewRequest(tt.method, tt.path, nil)
		req.Header.Set("Authorization", "Bearer "+pair.AccessToken)
		rec := &deadlineRecorder{ResponseRecorder: httptest.NewRecorder()}
		start := time.Now()
		a.r.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s %s: %d %s", tt.method, tt.path, rec.Code, rec.Body)
		}
		if left := rec.deadline.Sub(start); tt.want && (left < writeDeadline || left > writeDeadline+5*time.Second) {
			t.Errorf("%s: a deadline %v from the start, want %v", tt.path, left, writeDeadline)
		}
		if !tt.want && !rec.deadline.IsZero() {
			t.Errorf("%s: a deadline of its own, want the server's", tt.path)
		}
	}
}

// GET /questions/export/pdf sends the PDF itself, not JSON: its type, its
// size, a file name for saving it, in ASCII and in UTF-8, and no-store.
func TestExportPDFOverHTTP(t *testing.T) {
	a := newTestAPI(t)
	for _, q := range []Question{oldQuestion, firstOther, lastOther} {
		a.st.repo.add(bench, q)
	}
	for _, query := range []string{"", "&answers=end", "&answers=inline", "&answers=none"} {
		rec := a.expect(t, "export"+query, member, http.MethodGet, "/questions/export/pdf?workbenchId=10"+query, "", http.StatusOK)
		want := map[string]string{
			"Content-Type":   "application/pdf",
			"Content-Length": strconv.Itoa(rec.Body.Len()),
			"Cache-Control":  "no-store",
			"Content-Disposition": `attachment; filename="Huceyre_bolunmesi-questions.pdf"; ` +
				`filename*=UTF-8''H%C3%BCceyr%C9%99%20b%C3%B6l%C3%BCnm%C9%99si-questions.pdf`,
		}
		for name, value := range want {
			if got := rec.Header().Get(name); got != value {
				t.Errorf("%q: %s = %q, want %q", query, name, got, value)
			}
		}
		if body := rec.Body.Bytes(); !bytes.HasPrefix(body, []byte("%PDF-")) || !bytes.HasSuffix(bytes.TrimSpace(body), []byte("%%EOF")) {
			t.Errorf("%q: the body is not a whole PDF: %q ... %q", query, body[:min(len(body), 10)], body[max(0, len(body)-10):])
		}
	}
	if n := len(a.st.exports.users); n != 4 {
		t.Errorf("counted %d exports, want 4", n)
	}
}

// A bad query, a workbench without questions, an outsider: the errors are
// the usual JSON, not a PDF.
func TestExportPDFErrorsAreJSON(t *testing.T) {
	a := newTestAPI(t)
	a.st.repo.add(bench, oldQuestion)
	for _, tt := range []struct {
		label, query string
		userID       int64
		status       int
		message      string
	}{
		{"no workbenchId", "", member, http.StatusBadRequest, "Validation failed"},
		{"a workbenchId of 0", "?workbenchId=0", member, http.StatusBadRequest, "Validation failed"},
		{"a workbenchId that is no number", "?workbenchId=abc", member, http.StatusBadRequest, "Invalid number in the request"},
		{"an unknown answers", "?workbenchId=10&answers=all", member, http.StatusBadRequest, "Validation failed"},
		{"no questions yet", "?workbenchId=11", member, http.StatusBadRequest, "This workbench has no questions yet"},
		{"an outsider", "?workbenchId=10", outsider, http.StatusNotFound, "Workbench not found"},
	} {
		rec := a.expect(t, tt.label, tt.userID, http.MethodGet, "/questions/export/pdf"+tt.query, "", tt.status)
		if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "application/json") || rec.Header().Get("Content-Disposition") != "" {
			t.Errorf("%s: Content-Type %q, Content-Disposition %q; want JSON, no file", tt.label, ct, rec.Header().Get("Content-Disposition"))
		}
		if f := failure(t, rec); f.Message != tt.message {
			t.Errorf("%s: %s, want %q", tt.label, rec.Body, tt.message)
		}
	}
	f := failure(t, a.call(t, member, http.MethodGet, "/questions/export/pdf?workbenchId=10&answers=all", ""))
	if len(f.Errors) != 1 || f.Errors[0].Field != "answers" {
		t.Errorf("the field of a bad answers: %+v, want answers", f.Errors)
	}
	if len(a.st.exports.users) != 0 {
		t.Errorf("counted %v, want no export", a.st.exports.users)
	}
}
