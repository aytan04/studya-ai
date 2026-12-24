package workspace

import (
	"context"
	"encoding/json"
	"log/slog"
	"maps"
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
	"github.com/aytan04/studya/internal/db"
	"github.com/aytan04/studya/internal/middleware"
	"github.com/aytan04/studya/internal/response"
	"github.com/aytan04/studya/internal/storage"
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

// testAPI is the workspace routes behind the real RequireAuth, on repo: the
// fake one here, the real one on Postgres in integration_test.go. The
// uploaded files are in files, a LocalStorage in a temp folder.
type testAPI struct {
	r      *gin.Engine
	tokens *auth.TokenManager
	files  *storage.LocalStorage
}

func newTestAPI(t *testing.T, repo Repository) testAPI {
	t.Helper()
	tokens := auth.NewTokenManager(&config.Config{
		JWTAccessSecret:  "test-access-secret-at-least-32-chars",
		JWTRefreshSecret: "test-refresh-secret-at-least-32-chars",
		JWTAccessTTL:     time.Minute,
		JWTRefreshTTL:    time.Hour,
	})
	files, err := storage.NewLocalStorage(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	r := gin.New()
	r.Use(middleware.ErrorHandler())
	logger := slog.New(slog.DiscardHandler)
	authn := auth.NewAuthenticator(tokens, notRevoked{}, logger)
	RegisterRoutes(r, NewHandler(NewService(repo, files, nil, logger)), gin.HandlersChain{authn.RequireAuth()})
	return testAPI{r: r, tokens: tokens, files: files}
}

// call sends method path with body, signed in as userID (0 sends no token),
// and returns the status and the body.
func (a testAPI) call(t *testing.T, userID int64, method, path, body string) (int, []byte) {
	t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	if userID != 0 {
		pair, err := a.tokens.Issue(userID)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+pair.AccessToken)
	}
	rec := httptest.NewRecorder()
	a.r.ServeHTTP(rec, req)
	return rec.Code, rec.Body.Bytes()
}

// expect is call, and fails the test unless the status is want.
func (a testAPI) expect(t *testing.T, label string, userID int64, method, path, body string, want int) []byte {
	t.Helper()
	status, got := a.call(t, userID, method, path, body)
	if status != want {
		t.Errorf("%s: got %d %s, want %d", label, status, got, want)
	}
	return got
}

// success is the body of a 2xx answer, with its data as D.
type success[D any] struct {
	Success bool `json:"success"`
	Data    D    `json:"data"`
}

func decode(t *testing.T, body []byte, v any) {
	t.Helper()
	if err := json.Unmarshal(body, v); err != nil {
		t.Fatalf("cannot decode the body (%v): %s", err, body)
	}
}

func keys(m map[string]any) []string {
	return slices.Sorted(maps.Keys(m))
}

// workspaceFields are the fields of a WorkspaceResponse, in order.
var workspaceFields = []string{"createdAt", "id", "memberCount", "name", "ownerId", "role", "updatedAt"}

// Every route needs a signed-in user.
func TestRoutesNeedAToken(t *testing.T) {
	api := newTestAPI(t, newFakeRepository())
	for _, r := range []struct{ method, path string }{
		{http.MethodPost, "/workspaces"},
		{http.MethodGet, "/workspaces"},
		{http.MethodGet, "/workspaces/100/overview"},
		{http.MethodPatch, "/workspaces/100"},
		{http.MethodDelete, "/workspaces/100"},
	} {
		api.expect(t, r.method+" "+r.path, 0, r.method, r.path, `{"name":"Cells"}`, http.StatusUnauthorized)
	}
}

// The binding refuses a name that is missing, empty or too long, naming the
// JSON field; the service, one of only spaces. Nothing is stored.
func TestCreateRefusesABadBody(t *testing.T) {
	for _, tt := range []struct {
		label, body, message string
		field                string // the field the errors name, if any
	}{
		{"empty name", `{"name":""}`, "Validation failed", "name"},
		{"no name", `{}`, "Validation failed", "name"},
		{"101 characters", `{"name":"` + strings.Repeat("a", 101) + `"}`, "Validation failed", "name"},
		{"only spaces", `{"name":"   "}`, "Name cannot be empty", ""},
		{"not JSON", `{"name":`, "Invalid JSON body", ""},
	} {
		repo := newFakeRepository()
		body := newTestAPI(t, repo).expect(t, tt.label, editor, http.MethodPost, "/workspaces", tt.body, http.StatusBadRequest)
		var got response.Failure
		decode(t, body, &got)
		if got.Message != tt.message || (tt.field != "" && (len(got.Errors) != 1 || got.Errors[0].Field != tt.field)) {
			t.Errorf("%s: got %s, want %q about %q", tt.label, body, tt.message, tt.field)
		}
		if len(repo.workspaces) != 2 {
			t.Errorf("%s: a workspace was stored anyway", tt.label)
		}
	}
}

// An id that is not a positive integer is 400 Invalid id, on every route that
// takes one.
func TestBadIDIs400(t *testing.T) {
	api := newTestAPI(t, newFakeRepository())
	for _, id := range []string{"abc", "0", "-1", "1.5"} {
		for _, r := range []struct{ method, path string }{
			{http.MethodGet, "/workspaces/" + id + "/overview"},
			{http.MethodPatch, "/workspaces/" + id},
			{http.MethodDelete, "/workspaces/" + id},
		} {
			body := api.expect(t, r.method+" "+r.path, owner, r.method, r.path, `{"name":"Cells"}`, http.StatusBadRequest)
			var got response.Failure
			decode(t, body, &got)
			if got.Message != "Invalid id" {
				t.Errorf("%s %s: got message %q, want Invalid id", r.method, r.path, got.Message)
			}
		}
	}
}

// Each route answers {"success": true, "data": ...} with its status, and the
// data has the agreed camelCase fields, and no others.
func TestSuccessShapes(t *testing.T) {
	repo := newFakeRepository()
	repo.activity[workspaceID] = []db.ListRecentActivityRow{{Type: "workbench", ID: 7, Title: "Cells", CreatedAt: fakeTime}}
	api := newTestAPI(t, repo)

	var created success[map[string]any]
	decode(t, api.expect(t, "create", editor, http.MethodPost, "/workspaces", `{"name":"Genetics"}`, http.StatusCreated), &created)
	if !created.Success || !slices.Equal(keys(created.Data), workspaceFields) {
		t.Errorf("create: got %+v, want success and the fields %v", created, workspaceFields)
	}

	var list success[[]map[string]any]
	decode(t, api.expect(t, "list", editor, http.MethodGet, "/workspaces", "", http.StatusOK), &list)
	if !list.Success || len(list.Data) != 2 {
		t.Errorf("list: got %+v, want success and 2 workspaces", list)
	}
	for _, ws := range list.Data {
		if !slices.Equal(keys(ws), workspaceFields) {
			t.Errorf("list: got fields %v, want %v", keys(ws), workspaceFields)
		}
	}
	if _, body := api.call(t, 99, http.MethodGet, "/workspaces", ""); !strings.Contains(string(body), `"data":[]`) {
		t.Errorf("list without workspaces: got %s, want data []", body)
	}

	var ov success[map[string]any]
	decode(t, api.expect(t, "overview", member, http.MethodGet, "/workspaces/100/overview", "", http.StatusOK), &ov)
	ws, _ := ov.Data["workspace"].(map[string]any)
	counts, _ := ov.Data["counts"].(map[string]any)
	var item map[string]any
	if activity, _ := ov.Data["recentActivity"].([]any); len(activity) == 1 {
		item, _ = activity[0].(map[string]any)
	}
	for _, c := range []struct {
		label     string
		got, want []string
	}{
		{"overview", keys(ov.Data), []string{"counts", "recentActivity", "workspace"}},
		{"overview workspace", keys(ws), workspaceFields},
		{"overview counts", keys(counts), []string{"chats", "flashcardSets", "members", "questions", "quizzes", "resources", "workbenches"}},
		{"overview activity item", keys(item), []string{"createdAt", "id", "title", "type"}},
	} {
		if !slices.Equal(c.got, c.want) {
			t.Errorf("%s: got fields %v, want %v", c.label, c.got, c.want)
		}
	}
	if !ov.Success {
		t.Error("overview: success is not true")
	}

	var renamed success[map[string]any]
	decode(t, api.expect(t, "rename", editor, http.MethodPatch, "/workspaces/100", `{"name":"Cells"}`, http.StatusOK), &renamed)
	if !renamed.Success || !slices.Equal(keys(renamed.Data), workspaceFields) || renamed.Data["name"] != "Cells" {
		t.Errorf("rename: got %+v, want success and the renamed workspace", renamed)
	}

	var deleted success[map[string]any]
	decode(t, api.expect(t, "delete", owner, http.MethodDelete, "/workspaces/100", "", http.StatusOK), &deleted)
	if !deleted.Success || len(deleted.Data) != 1 || deleted.Data["message"] != "Workspace deleted" {
		t.Errorf("delete: got %+v, want success and the message Workspace deleted", deleted)
	}
}
