package chat

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"math"
	"net/http"
	"net/http/httptest"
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

// testAPI is the chat routes behind the real RequireAuth and ErrorHandler,
// on the fake repository.
type testAPI struct {
	repo   *fakeRepo
	r      *gin.Engine
	tokens *auth.TokenManager
}

func newTestAPI(t *testing.T) testAPI {
	t.Helper()
	repo := newFakeRepo()
	tokens := auth.NewTokenManager(&config.Config{
		JWTAccessSecret:  "test-access-secret-at-least-32-chars",
		JWTRefreshSecret: "test-refresh-secret-at-least-32-chars",
		JWTAccessTTL:     time.Minute,
		JWTRefreshTTL:    time.Hour,
	})
	r := gin.New()
	r.Use(middleware.ErrorHandler())
	signedIn := gin.HandlersChain{auth.NewAuthenticator(tokens, notRevoked{}, slog.New(slog.DiscardHandler)).RequireAuth()}
	RegisterRoutes(r, NewHandler(NewService(repo)), signedIn)
	return testAPI{repo: repo, r: r, tokens: tokens}
}

// expect sends method path with body (JSON) as userID, and fails the test
// unless the status is want.
func (a testAPI) expect(t *testing.T, userID int64, method, path, body string, want int) *httptest.ResponseRecorder {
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
	if rec.Code != want {
		t.Errorf("%s %s: got %d %s, want %d", method, path, rec.Code, rec.Body, want)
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

// wantField fails the test unless rec is a 400 "Validation failed" for the
// one field.
func wantField(t *testing.T, rec *httptest.ResponseRecorder, field string) {
	t.Helper()
	if f := failure(t, rec); f.Message != "Validation failed" || len(f.Errors) != 1 || f.Errors[0].Field != field {
		t.Errorf("got %s, want Validation failed for %q", rec.Body, field)
	}
}

// data decodes the data of a success body.
func data(t *testing.T, rec *httptest.ResponseRecorder, v any) {
	t.Helper()
	var body struct {
		Success bool            `json:"success"`
		Data    json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil || !body.Success || json.Unmarshal(body.Data, v) != nil {
		t.Fatalf("not a success with that data: %s", rec.Body)
	}
}

// keys are the keys of m, sorted.
func keys(m map[string]json.RawMessage) []string {
	list := make([]string, 0, len(m))
	for k := range m {
		list = append(list, k)
	}
	slices.Sort(list)
	return list
}

var (
	chatKeys    = []string{"createdAt", "id", "lastMessageAt", "messageCount", "title", "updatedAt", "workbenchId"}
	detailKeys  = []string{"createdAt", "hasMore", "id", "lastMessageAt", "messageCount", "messages", "title", "updatedAt", "workbenchId"}
	messageKeys = []string{"content", "createdAt", "id", "role", "status"}
)

// The binding refuses a bad body before the service runs: 400, with the
// field named as the JSON names it.
func TestCreateRefusesABadBody(t *testing.T) {
	for _, tt := range []struct{ name, body, field string }{
		{"no workbenchId", `{"title": "Cells"}`, "workbenchId"},
		{"a workbenchId of 0", `{"workbenchId": 0}`, "workbenchId"},
		{"a workbenchId below 0", `{"workbenchId": -1}`, "workbenchId"},
		{"a title of 201 characters", fmt.Sprintf(`{"workbenchId": 10, "title": %q}`, strings.Repeat("ə", 201)), "title"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			a := newTestAPI(t)
			wantField(t, a.expect(t, member, http.MethodPost, "/chat", tt.body, http.StatusBadRequest), tt.field)
			if len(a.repo.calls) != 0 {
				t.Errorf("calls %v, want none", a.repo.calls)
			}
		})
	}
	a := newTestAPI(t)
	for body, message := range map[string]string{
		`{"workbenchId":`:       "Invalid JSON body",
		`{"workbenchId": "10"}`: "Invalid JSON body",
		``:                      "Request body is empty",
	} {
		if f := failure(t, a.expect(t, member, http.MethodPost, "/chat", body, http.StatusBadRequest)); f.Message != message {
			t.Errorf("POST %q: %+v, want %s", body, f, message)
		}
	}
	// A title of 200 characters is fine.
	rec := a.expect(t, member, http.MethodPost, "/chat", fmt.Sprintf(`{"workbenchId": 10, "title": %q}`, strings.Repeat("ə", 200)), http.StatusCreated)
	var got ChatResponse
	data(t, rec, &got)
	if got.Title != strings.Repeat("ə", 200) {
		t.Errorf("title %q, want the 200 characters", got.Title)
	}
}

// The routes answer the shapes of the spec: a chat with messageCount and
// lastMessageAt (null when there are none), the detail with messages and
// hasMore beside the chat's fields, and DELETE's message.
func TestRoutesOverHTTP(t *testing.T) {
	a := newTestAPI(t)
	rec := a.expect(t, member, http.MethodPost, "/chat", `{"workbenchId": 10}`, http.StatusCreated)
	var created map[string]json.RawMessage
	data(t, rec, &created)
	if !slices.Equal(keys(created), chatKeys) || string(created["title"]) != `"New chat"` ||
		string(created["messageCount"]) != "0" || string(created["lastMessageAt"]) != "null" {
		t.Errorf("POST answered %s", rec.Body)
	}

	chat, msgs := a.repo.add(member, bench, 3)
	var list []map[string]json.RawMessage
	data(t, a.expect(t, member, http.MethodGet, "/chat?workbenchId=10", "", http.StatusOK), &list)
	if len(list) != 2 || !slices.Equal(keys(list[0]), chatKeys) || !slices.Equal(keys(list[1]), chatKeys) {
		t.Errorf("the list: %v; want 2 chats in the fields of ChatResponse", list)
	}
	if rec := a.expect(t, editor, http.MethodGet, "/chat?workbenchId=10", "", http.StatusOK); !strings.Contains(rec.Body.String(), `"data":[]`) {
		t.Errorf("an empty list: %s, want []", rec.Body)
	}

	path := fmt.Sprintf("/chat/%d", chat)
	var detail map[string]json.RawMessage
	data(t, a.expect(t, member, http.MethodGet, path, "", http.StatusOK), &detail)
	var messages []map[string]json.RawMessage
	if err := json.Unmarshal(detail["messages"], &messages); err != nil || !slices.Equal(keys(detail), detailKeys) ||
		len(messages) != 3 || !slices.Equal(keys(messages[0]), messageKeys) || string(detail["hasMore"]) != "false" ||
		string(messages[0]["id"]) != fmt.Sprint(msgs[0]) || string(messages[1]["role"]) != `"assistant"` {
		t.Errorf("GET %s: %v", path, detail)
	}
	a.expect(t, owner, http.MethodGet, path, "", http.StatusNotFound)

	rec = a.expect(t, member, http.MethodDelete, path, "", http.StatusOK)
	var deleted map[string]string
	data(t, rec, &deleted)
	if len(deleted) != 1 || deleted["message"] != "Chat deleted" {
		t.Errorf("DELETE answered %s", rec.Body)
	}
	a.expect(t, member, http.MethodGet, path, "", http.StatusNotFound)
}

// GET /chat needs a positive workbenchId.
func TestListRefusesABadQuery(t *testing.T) {
	a := newTestAPI(t)
	wantField(t, a.expect(t, member, http.MethodGet, "/chat", "", http.StatusBadRequest), "workbenchId")
	wantField(t, a.expect(t, member, http.MethodGet, "/chat?workbenchId=0", "", http.StatusBadRequest), "workbenchId")
	wantField(t, a.expect(t, member, http.MethodGet, "/chat?workbenchId=-3", "", http.StatusBadRequest), "workbenchId")
	if f := failure(t, a.expect(t, member, http.MethodGet, "/chat?workbenchId=abc", "", http.StatusBadRequest)); f.Message != "Invalid number in the request" {
		t.Errorf("workbenchId=abc: %+v", f)
	}
	if len(a.repo.calls) != 0 {
		t.Errorf("calls %v, want none", a.repo.calls)
	}
}

// GET /chat/:id takes limit 1 to 100 and a positive before; 0 or nothing
// means the default for both.
func TestGetTakesAPage(t *testing.T) {
	a := newTestAPI(t)
	chat, _ := a.repo.add(member, bench, 1)
	path := fmt.Sprintf("/chat/%d", chat)
	for _, tt := range []struct {
		query          string
		before         int64
		limit          int
		status         int
		field, invalid string
	}{
		{"", math.MaxInt64, 51, http.StatusOK, "", ""},
		{"?limit=0&before=0", math.MaxInt64, 51, http.StatusOK, "", ""},
		{"?limit=1&before=7", 7, 2, http.StatusOK, "", ""},
		{"?limit=100", math.MaxInt64, 101, http.StatusOK, "", ""},
		{"?limit=101", 0, 0, http.StatusBadRequest, "limit", ""},
		{"?limit=500", 0, 0, http.StatusBadRequest, "limit", ""},
		{"?limit=-1", 0, 0, http.StatusBadRequest, "limit", ""},
		{"?before=-1", 0, 0, http.StatusBadRequest, "before", ""},
		{"?limit=ten", 0, 0, http.StatusBadRequest, "", "Invalid number in the request"},
		{"?before=99999999999999999999", 0, 0, http.StatusBadRequest, "", "Invalid number in the request"},
	} {
		a.repo.before, a.repo.limit = 0, 0
		rec := a.expect(t, member, http.MethodGet, path+tt.query, "", tt.status)
		switch {
		case tt.field != "":
			wantField(t, rec, tt.field)
		case tt.invalid != "":
			if f := failure(t, rec); f.Message != tt.invalid {
				t.Errorf("%s: %+v, want %s", tt.query, f, tt.invalid)
			}
		}
		if a.repo.before != tt.before || a.repo.limit != tt.limit {
			t.Errorf("%q: asked for before %d, limit %d; want %d, %d", tt.query, a.repo.before, a.repo.limit, tt.before, tt.limit)
		}
	}
	for _, p := range []string{"/chat/0", "/chat/abc", "/chat/-1"} {
		if f := failure(t, a.expect(t, member, http.MethodGet, p, "", http.StatusBadRequest)); f.Message != "Invalid id" {
			t.Errorf("GET %s: %+v", p, f)
		}
		if f := failure(t, a.expect(t, member, http.MethodDelete, p, "", http.StatusBadRequest)); f.Message != "Invalid id" {
			t.Errorf("DELETE %s: %+v", p, f)
		}
	}
}

// Each message carries its status; a failed answer its errorCode too, which
// the others leave out.
func TestMessagesCarryTheirStatus(t *testing.T) {
	a := newTestAPI(t)
	chat, _ := a.repo.add(member, bench, 4)
	rateLimited := "rate_limited"
	a.repo.mu.Lock()
	a.repo.messages[chat][1].Status, a.repo.messages[chat][1].ErrorCode = "failed", &rateLimited
	a.repo.messages[chat][3].Status = "streaming"
	a.repo.mu.Unlock()
	rec := a.expect(t, member, http.MethodGet, fmt.Sprintf("/chat/%d", chat), "", http.StatusOK)
	var detail ChatDetail
	data(t, rec, &detail)
	got := make([]string, 0, len(detail.Messages))
	for _, m := range detail.Messages {
		got = append(got, m.Status+"/"+m.ErrorCode)
	}
	if want := []string{"complete/", "failed/rate_limited", "complete/", "streaming/"}; !slices.Equal(got, want) {
		t.Errorf("statuses %v, want %v", got, want)
	}
	if body := rec.Body.String(); strings.Count(body, `"errorCode"`) != 1 ||
		!strings.Contains(body, `"status":"failed","errorCode":"rate_limited"`) {
		t.Errorf("the JSON: %s; want errorCode on the failed answer only", body)
	}
}
