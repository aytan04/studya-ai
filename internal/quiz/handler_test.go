package quiz

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/aytan04/studya/internal/auth"
	"github.com/aytan04/studya/internal/config"
	"github.com/aytan04/studya/internal/middleware"
	"github.com/aytan04/studya/internal/response"
	"github.com/aytan04/studya/internal/testutil"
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

// testAPI is the quiz routes behind the real RequireAuth and ErrorHandler,
// on the fake repository, and a token for each user of the fake.
type testAPI struct {
	r      *gin.Engine
	tokens *auth.TokenManager
	repo   *fakeRepository
}

func newTestAPI(t *testing.T) testAPI {
	t.Helper()
	tokens := auth.NewTokenManager(&config.Config{
		JWTAccessSecret:  "test-access-secret-at-least-32-chars",
		JWTRefreshSecret: "test-refresh-secret-at-least-32-chars",
		JWTAccessTTL:     time.Minute,
		JWTRefreshTTL:    time.Hour,
	})
	repo := newFakeRepository()
	r := gin.New()
	r.Use(middleware.ErrorHandler())
	signedIn := gin.HandlersChain{auth.NewAuthenticator(tokens, notRevoked{}, slog.New(slog.DiscardHandler)).RequireAuth()}
	RegisterRoutes(r, NewHandler(NewService(repo, Limits{})), signedIn)
	return testAPI{r: r, tokens: tokens, repo: repo}
}

// do sends the request as the user and returns the answer.
func (a testAPI) do(t *testing.T, userID int64, method, path string, body any) testutil.Result {
	t.Helper()
	pair, err := a.tokens.Issue(userID)
	if err != nil {
		t.Fatal(err)
	}
	return testutil.Do(t, a.r, method, path, pair.AccessToken, body)
}

// keysOf returns the keys of the JSON object raw, sorted.
func keysOf(t *testing.T, raw json.RawMessage) []string {
	t.Helper()
	var m map[string]json.RawMessage
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatalf("not a JSON object (%v): %s", err, raw)
	}
	return slices.Sorted(maps.Keys(m))
}

// The body of POST /quizzes is checked before anything else: each bad field
// is a 400 that names it.
func TestCreateValidation(t *testing.T) {
	api := newTestAPI(t)
	many := make([]int64, 101)
	for i := range many {
		many[i] = int64(i + 1)
	}
	for _, tt := range []struct {
		label   string
		body    any
		message string
		field   string // "" when the message is about the whole body
	}{
		{"no workspaceId", map[string]any{"title": "Week 2", "questionIds": []int64{questionA}}, "Validation failed", "workspaceId"},
		{"workspaceId 0", map[string]any{"workspaceId": 0, "title": "Week 2", "questionIds": []int64{questionA}}, "Validation failed", "workspaceId"},
		{"no title", map[string]any{"workspaceId": workspaceID, "questionIds": []int64{questionA}}, "Validation failed", "title"},
		{"a title of 201 characters", map[string]any{"workspaceId": workspaceID, "title": strings.Repeat("ə", 201), "questionIds": []int64{questionA}},
			"Validation failed", "title"},
		{"no questionIds", map[string]any{"workspaceId": workspaceID, "title": "Week 2"}, "Validation failed", "questionIds"},
		{"no question", map[string]any{"workspaceId": workspaceID, "title": "Week 2", "questionIds": []int64{}}, "Validation failed", "questionIds"},
		{"101 questions", map[string]any{"workspaceId": workspaceID, "title": "Week 2", "questionIds": many}, "Validation failed", "questionIds"},
		{"a question id of 0", map[string]any{"workspaceId": workspaceID, "title": "Week 2", "questionIds": []int64{questionA, 0}},
			"Validation failed", "questionIds[1]"},
		{"questionIds that are not numbers", `{"workspaceId":100,"title":"Week 2","questionIds":["a"]}`, "Invalid JSON body", ""},
		{"broken JSON", `{"workspaceId":`, "Invalid JSON body", ""},
		{"no body", nil, "Request body is empty", ""},
	} {
		res := api.do(t, owner, http.MethodPost, "/quizzes", tt.body)
		if res.Status != http.StatusBadRequest || res.Message != tt.message ||
			(tt.field != "" && (len(res.Errors) != 1 || res.Errors[0].Field != tt.field)) {
			t.Errorf("%s: %v; want 400 %q about %q", tt.label, res, tt.message, tt.field)
		}
	}
	if len(api.repo.created) != 0 {
		t.Errorf("the repository was called %d times, want never", len(api.repo.created))
	}
}

// A title of 200 characters fits, however many bytes they take.
func TestCreateTakesATitleOf200Characters(t *testing.T) {
	api := newTestAPI(t)
	title := strings.Repeat("ə", 200)
	res := testutil.MustStatus(t, api.do(t, owner, http.MethodPost, "/quizzes",
		CreateRequest{WorkspaceID: workspaceID, Title: title, QuestionIDs: []int64{questionA}}), http.StatusCreated)
	if got := testutil.Data[QuizResponse](t, res); got.Title != title {
		t.Errorf("title %q, want the 200 characters", got.Title)
	}
}

// POST /quizzes answers 201 with the quiz as GET /quizzes/:id gives it: the
// spec's fields, and the questions without their answers, not even as null.
func TestCreateAnswersWithTheQuiz(t *testing.T) {
	api := newTestAPI(t)
	res := testutil.MustStatus(t, api.do(t, editor, http.MethodPost, "/quizzes",
		CreateRequest{WorkspaceID: workspaceID, Title: "Week 2", QuestionIDs: []int64{questionB, questionC}}), http.StatusCreated)
	if got := keysOf(t, res.Data); !slices.Equal(got, []string{"createdAt", "id", "questions", "title", "workspaceId"}) {
		t.Errorf("the quiz's keys: %v", got)
	}
	var data struct {
		Questions []json.RawMessage `json:"questions"`
	}
	if err := json.Unmarshal(res.Data, &data); err != nil || len(data.Questions) != 2 {
		t.Fatalf("the questions: %s (%v)", res.Data, err)
	}
	for _, q := range data.Questions {
		if got := keysOf(t, q); !slices.Equal(got, []string{"difficulty", "id", "options", "position", "text", "type"}) {
			t.Errorf("a question's keys: %v", got)
		}
	}
	got := testutil.Data[QuizResponse](t, res)
	if ids, positions := questionIDs(got); !slices.Equal(ids, []int64{questionB, questionC}) || !slices.Equal(positions, []int32{1, 2}) {
		t.Errorf("questions %v at %v, want B and C at 1 and 2", ids, positions)
	}
	// Bakı is question C's correct answer, and is in no other field.
	if strings.Contains(string(res.Body), "Bakı") {
		t.Errorf("the answer holds the short answer's correct answer: %s", res.Body)
	}
}

// GET /quizzes/:id: the answers only with withAnswers=true, and only for the
// owner and editors.
func TestGetWithAnswers(t *testing.T) {
	api := newTestAPI(t)
	path := fmt.Sprintf("/quizzes/%d", quizID)
	for _, who := range []int64{owner, editor, member} {
		for _, p := range []string{path, path + "?withAnswers=false"} {
			res := testutil.MustOK(t, api.do(t, who, http.MethodGet, p, nil))
			if strings.Contains(string(res.Body), "correctAnswer") || strings.Contains(string(res.Body), "explanation") {
				t.Errorf("user %d, %s: %s; want no answers", who, p, res.Body)
			}
		}
	}
	for _, who := range []int64{owner, editor} {
		res := testutil.MustOK(t, api.do(t, who, http.MethodGet, path+"?withAnswers=true", nil))
		var data struct {
			Questions []json.RawMessage `json:"questions"`
		}
		if err := json.Unmarshal(res.Data, &data); err != nil || len(data.Questions) != 2 {
			t.Fatalf("user %d: %s (%v)", who, res.Data, err)
		}
		if got := keysOf(t, data.Questions[0]); !slices.Equal(got,
			[]string{"correctAnswer", "difficulty", "explanation", "id", "options", "position", "text", "type"}) {
			t.Errorf("user %d: a question's keys: %v", who, got)
		}
	}
	testutil.MustFail(t, api.do(t, member, http.MethodGet, path+"?withAnswers=true", nil),
		http.StatusForbidden, "You don't have permission to do this")
	testutil.MustFail(t, api.do(t, outsider, http.MethodGet, path+"?withAnswers=true", nil), http.StatusNotFound, "Quiz not found")
	testutil.MustFail(t, api.do(t, owner, http.MethodGet, path+"?withAnswers=yes", nil), http.StatusBadRequest, "Invalid number in the request")
	testutil.MustFail(t, api.do(t, owner, http.MethodGet, "/quizzes/abc", nil), http.StatusBadRequest, "Invalid id")
}

// GET /quizzes?workspaceId= gives the spec's fields, with
// myBestPercentage null for a user without attempts.
func TestListAnswers(t *testing.T) {
	api := newTestAPI(t)
	res := testutil.MustOK(t, api.do(t, member, http.MethodGet, fmt.Sprintf("/quizzes?workspaceId=%d", workspaceID), nil))
	var list []json.RawMessage
	if err := json.Unmarshal(res.Data, &list); err != nil || len(list) != 1 {
		t.Fatalf("the list: %s (%v)", res.Data, err)
	}
	if got := keysOf(t, list[0]); !slices.Equal(got, []string{"createdAt", "createdById", "id", "myAttemptCount", "myBestPercentage",
		"questionCount", "title", "workspaceId"}) {
		t.Errorf("a quiz's keys: %v", got)
	}
	if !strings.Contains(string(list[0]), `"myBestPercentage":null`) || !strings.Contains(string(list[0]), `"myAttemptCount":0`) {
		t.Errorf("the quiz: %s; want no attempts, and myBestPercentage null", list[0])
	}
	for _, tt := range []struct{ path, message string }{
		{"/quizzes", "Validation failed"},
		{"/quizzes?workspaceId=0", "Validation failed"},
		{"/quizzes?workspaceId=abc", "Invalid number in the request"},
	} {
		testutil.MustFail(t, api.do(t, member, http.MethodGet, tt.path, nil), http.StatusBadRequest, tt.message)
	}
	empty := testutil.MustOK(t, api.do(t, owner, http.MethodGet, fmt.Sprintf("/quizzes?workspaceId=%d", emptyWorkspaceID), nil))
	if string(empty.Data) != "[]" {
		t.Errorf("an empty workspace: %s, want []", empty.Data)
	}
}

// DELETE /quizzes/:id answers the spec's message.
func TestDeleteAnswers(t *testing.T) {
	api := newTestAPI(t)
	res := testutil.MustOK(t, api.do(t, editor, http.MethodDelete, fmt.Sprintf("/quizzes/%d", quizID), nil))
	if string(res.Data) != `{"message":"Quiz deleted"}` {
		t.Errorf("data %s, want the message", res.Data)
	}
	testutil.MustFail(t, api.do(t, editor, http.MethodDelete, fmt.Sprintf("/quizzes/%d", quizID), nil), http.StatusNotFound, "Quiz not found")
	testutil.MustFail(t, api.do(t, editor, http.MethodDelete, "/quizzes/0", nil), http.StatusBadRequest, "Invalid id")
}

// The body of POST /quizzes/:id/attempts is checked before anything else:
// each bad field is a 400 that names it. A field of an answer is named by
// its own name (questionId, not answers[0].questionId), as response.FromError
// names the fields of every route.
func TestSubmitValidation(t *testing.T) {
	api := newTestAPI(t)
	path := fmt.Sprintf("/quizzes/%d/attempts", quizID)
	many := make([]map[string]any, 101)
	for i := range many {
		many[i] = map[string]any{"questionId": i + 1, "answer": "x"}
	}
	for _, tt := range []struct {
		label   string
		body    any
		message string
		field   string // "" when the message is about the whole body
	}{
		{"no answers", map[string]any{}, "Validation failed", "answers"},
		{"101 answers", map[string]any{"answers": many}, "Validation failed", "answers"},
		{"no questionId", map[string]any{"answers": []map[string]any{{"answer": "True"}}}, "Validation failed", "questionId"},
		{"a questionId of 0", map[string]any{"answers": []map[string]any{{"questionId": 0, "answer": "True"}}},
			"Validation failed", "questionId"},
		{"an answer of 501 characters", map[string]any{"answers": []map[string]any{{"questionId": questionA, "answer": strings.Repeat("ş", 501)}}},
			"Validation failed", "answer"},
		{"broken JSON", `{"answers":[`, "Invalid JSON body", ""},
		{"no body", nil, "Request body is empty", ""},
	} {
		res := api.do(t, member, http.MethodPost, path, tt.body)
		if res.Status != http.StatusBadRequest || res.Message != tt.message ||
			(tt.field != "" && (len(res.Errors) != 1 || res.Errors[0].Field != tt.field)) {
			t.Errorf("%s: %v; want 400 %q about %q", tt.label, res, tt.message, tt.field)
		}
	}
	testutil.MustFail(t, api.do(t, member, http.MethodPost, "/quizzes/abc/attempts", map[string]any{"answers": []any{}}),
		http.StatusBadRequest, "Invalid id")
	if len(api.repo.attempts) != 0 {
		t.Errorf("%d attempts saved, want none", len(api.repo.attempts))
	}
}

// An answer of 500 characters fits; POST /quizzes/:id/attempts answers 201
// with the spec's fields, the correct answers included.
func TestSubmitAnswers(t *testing.T) {
	api := newTestAPI(t)
	res := testutil.MustStatus(t, api.do(t, member, http.MethodPost, fmt.Sprintf("/quizzes/%d/attempts", quizID), map[string]any{
		"answers": []map[string]any{{"questionId": questionA, "answer": strings.Repeat("ş", 500)}, {"questionId": questionB, "answer": "True"}},
	}), http.StatusCreated)
	if got := keysOf(t, res.Data); !slices.Equal(got, []string{"answers", "id", "percentage", "quizId", "score", "submittedAt", "total"}) {
		t.Errorf("the attempt's keys: %v", got)
	}
	var data struct {
		Answers []json.RawMessage `json:"answers"`
	}
	if err := json.Unmarshal(res.Data, &data); err != nil || len(data.Answers) != 2 {
		t.Fatalf("the answers: %s (%v)", res.Data, err)
	}
	if got := keysOf(t, data.Answers[0]); !slices.Equal(got, []string{"answered", "correctAnswer", "explanation", "isCorrect",
		"options", "position", "questionId", "text", "type", "yourAnswer"}) {
		t.Errorf("an answer's keys: %v", got)
	}
	got := testutil.Data[AttemptResult](t, res)
	if got.Score != 1 || got.Total != 2 || got.Percentage != 50 || got.Answers[0].IsCorrect || !got.Answers[1].IsCorrect {
		t.Errorf("got %+v; want the true_false one right, the long answer wrong: 1 of 2, 50%%", got)
	}
}

// The query of GET /quizzes/:id/attempts: a limit of 1 to 100, an offset of
// 0 or more, all as true or false. The list items have the spec's fields.
func TestListAttemptsQuery(t *testing.T) {
	api := newTestAPI(t)
	attempts(api.repo)
	path := fmt.Sprintf("/quizzes/%d/attempts", quizID)
	for _, tt := range []struct{ query, message, field string }{
		{"?limit=500", "Validation failed", "limit"},
		{"?limit=-1", "Validation failed", "limit"},
		{"?offset=-1", "Validation failed", "offset"},
		{"?offset=1000001", "Validation failed", "offset"},
		{"?limit=abc", "Invalid number in the request", ""},
		{"?all=yes", "Invalid number in the request", ""},
	} {
		res := api.do(t, owner, http.MethodGet, path+tt.query, nil)
		if res.Status != http.StatusBadRequest || res.Message != tt.message ||
			(tt.field != "" && (len(res.Errors) != 1 || res.Errors[0].Field != tt.field)) {
			t.Errorf("%s: %v; want 400 %q about %q", tt.query, res, tt.message, tt.field)
		}
	}
	res := testutil.MustOK(t, api.do(t, editor, http.MethodGet, path+"?all=true&limit=100&offset=0", nil))
	var list []json.RawMessage
	if err := json.Unmarshal(res.Data, &list); err != nil || len(list) != 3 {
		t.Fatalf("the list: %s (%v)", res.Data, err)
	}
	if got := keysOf(t, list[0]); !slices.Equal(got, []string{"id", "percentage", "score", "submittedAt", "total", "userId", "userName"}) {
		t.Errorf("an attempt's keys: %v", got)
	}
	if empty := testutil.MustOK(t, api.do(t, owner, http.MethodGet, path, nil)); string(empty.Data) != "[]" {
		t.Errorf("the owner's own attempts: %s, want []", empty.Data)
	}
}

// GET /quizzes/:id/attempts/:attemptId answers as POST does, and checks both
// ids.
func TestGetAttemptAnswers(t *testing.T) {
	api := newTestAPI(t)
	memberOld, _, _ := attempts(api.repo)
	res := testutil.MustOK(t, api.do(t, member, http.MethodGet, fmt.Sprintf("/quizzes/%d/attempts/%d", quizID, memberOld), nil))
	if got := keysOf(t, res.Data); !slices.Equal(got, []string{"answers", "id", "percentage", "quizId", "score", "submittedAt", "total"}) {
		t.Errorf("the attempt's keys: %v", got)
	}
	testutil.MustFail(t, api.do(t, member, http.MethodGet, fmt.Sprintf("/quizzes/%d/attempts/abc", quizID), nil), http.StatusBadRequest, "Invalid id")
	testutil.MustFail(t, api.do(t, member, http.MethodGet, fmt.Sprintf("/quizzes/0/attempts/%d", memberOld), nil), http.StatusBadRequest, "Invalid id")
}
