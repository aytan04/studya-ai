package resourcegroup

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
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

// testAPI is the resource group routes behind the real RequireAuth, on repo:
// the fake one here, the real one on Postgres in integration_test.go.
type testAPI struct {
	r      *gin.Engine
	tokens *auth.TokenManager
}

func newTestAPI(t *testing.T, repo Repository) testAPI {
	t.Helper()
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
	return testAPI{r: r, tokens: tokens}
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

// wantFailure fails the test unless body is an error body with message, and,
// if field is not "", one field error that names field.
func wantFailure(t *testing.T, label string, body []byte, message, field string) {
	t.Helper()
	var got response.Failure
	decode(t, body, &got)
	if got.Message != message || (field != "" && (len(got.Errors) != 1 || got.Errors[0].Field != field)) {
		t.Errorf("%s: got %s, want %q about %q", label, body, message, field)
	}
}

// groupFields are the fields of a group as the API sends it.
var groupFields = []string{"createdAt", "id", "name", "resourceIds", "updatedAt", "workspaceId"}

// Each route's answer, in exactly the fields the frontend reads. A new group,
// and one without resources, has "resourceIds": [], not null.
func TestSuccessShapes(t *testing.T) {
	api := newTestAPI(t, newFakeRepository())
	week1 := fmt.Sprintf("/resource-groups/%d", groupID)

	created := api.expect(t, "create", editor, http.MethodPost, "/resource-groups", fmt.Sprintf(`{"workspaceId":%d,"name":"Week 2"}`, workspaceID), http.StatusCreated)
	listed := api.expect(t, "list", member, http.MethodGet, fmt.Sprintf("/resource-groups?workspaceId=%d", workspaceID), "", http.StatusOK)
	renamed := api.expect(t, "rename", editor, http.MethodPatch, week1, `{"name":"Week one"}`, http.StatusOK)
	added := api.expect(t, "add", editor, http.MethodPost, fmt.Sprintf("%s/resources/%d", week1, resourceA), "", http.StatusOK)
	removed := api.expect(t, "remove", editor, http.MethodDelete, fmt.Sprintf("%s/resources/%d", week1, resourceA), "", http.StatusOK)

	var list success[[]map[string]any]
	decode(t, listed, &list)
	groups := map[string]map[string]any{}
	for label, body := range map[string][]byte{"create": created, "rename": renamed, "add": added, "remove": removed} {
		var one success[map[string]any]
		decode(t, body, &one)
		groups[label] = one.Data
	}
	for i, g := range list.Data {
		groups[fmt.Sprintf("list item %d", i)] = g
	}
	for label, g := range groups {
		if keys := slices.Sorted(maps.Keys(g)); !slices.Equal(keys, groupFields) {
			t.Errorf("%s: got the fields %v, want %v", label, keys, groupFields)
		}
	}
	for label, body := range map[string][]byte{"create": created, "remove": removed} {
		if !strings.Contains(string(body), `"resourceIds":[]`) {
			t.Errorf("%s: %s, want resourceIds []", label, body)
		}
	}
	if !reflect.DeepEqual(groups["add"]["resourceIds"], []any{float64(resourceA)}) || groups["rename"]["name"] != "Week one" {
		t.Errorf("add: %v, rename: %v; want resourceIds [1001], the name Week one", groups["add"], groups["rename"])
	}

	var deleted success[map[string]string]
	decode(t, api.expect(t, "delete", editor, http.MethodDelete, week1, "", http.StatusOK), &deleted)
	if deleted.Data["message"] != "Resource group deleted" {
		t.Errorf("delete: got %+v, want the message Resource group deleted", deleted.Data)
	}
}

// The binding refuses a missing or bad workspaceId, a missing or too long
// name, and a body that is not JSON, naming the JSON field.
func TestBadBodies(t *testing.T) {
	api := newTestAPI(t, newFakeRepository())
	week1 := fmt.Sprintf("/resource-groups/%d", groupID)
	long := strings.Repeat("a", maxNameLength+1)
	for _, tt := range []struct {
		label, method, path, body string
		message, field            string
	}{
		{"create, no workspaceId", http.MethodPost, "/resource-groups", `{"name":"Week 2"}`, "Validation failed", "workspaceId"},
		{"create, workspaceId 0", http.MethodPost, "/resource-groups", `{"workspaceId":0,"name":"Week 2"}`, "Validation failed", "workspaceId"},
		{"create, no name", http.MethodPost, "/resource-groups", `{"workspaceId":100}`, "Validation failed", "name"},
		{"create, a name too long", http.MethodPost, "/resource-groups", `{"workspaceId":100,"name":"` + long + `"}`, "Validation failed", "name"},
		{"create, not JSON", http.MethodPost, "/resource-groups", `{"workspaceId":`, "Invalid JSON body", ""},
		{"rename, no name", http.MethodPatch, week1, `{}`, "Validation failed", "name"},
		{"rename, a name too long", http.MethodPatch, week1, `{"name":"` + long + `"}`, "Validation failed", "name"},
	} {
		wantFailure(t, tt.label, api.expect(t, tt.label, editor, tt.method, tt.path, tt.body, http.StatusBadRequest), tt.message, tt.field)
	}
}

// An id in the path that is not a positive integer is 400 "Invalid id", on
// every route that takes one: the group's and the resource's.
func TestBadIDsAre400(t *testing.T) {
	api := newTestAPI(t, newFakeRepository())
	for _, bad := range []string{"abc", "0", "-1"} {
		for _, r := range []struct{ method, path, body string }{
			{http.MethodPatch, "/resource-groups/" + bad, `{"name":"Week 2"}`},
			{http.MethodDelete, "/resource-groups/" + bad, ""},
			{http.MethodPost, "/resource-groups/" + bad + "/resources/1001", ""},
			{http.MethodDelete, "/resource-groups/" + bad + "/resources/1001", ""},
			{http.MethodPost, "/resource-groups/10/resources/" + bad, ""},
			{http.MethodDelete, "/resource-groups/10/resources/" + bad, ""},
		} {
			label := r.method + " " + r.path
			wantFailure(t, label, api.expect(t, label, editor, r.method, r.path, r.body, http.StatusBadRequest), "Invalid id", "")
		}
	}
}

// The list needs a workspaceId, a positive integer.
func TestListNeedsAWorkspaceID(t *testing.T) {
	api := newTestAPI(t, newFakeRepository())
	for query, message := range map[string]string{
		"":                 "Validation failed",
		"?workspaceId=0":   "Validation failed",
		"?workspaceId=abc": "Invalid number in the request",
	} {
		label := "list" + query
		wantFailure(t, label, api.expect(t, label, member, http.MethodGet, "/resource-groups"+query, "", http.StatusBadRequest), message, "")
	}
}

// To an outsider, a group of another workspace looks exactly like one that
// does not exist, on every route with /:id.
func TestOtherGroupsLookMissing(t *testing.T) {
	api := newTestAPI(t, newFakeRepository())
	for _, r := range []struct{ method, path, body string }{
		{http.MethodPatch, "/resource-groups/%d", `{"name":"Mine"}`},
		{http.MethodDelete, "/resource-groups/%d", ""},
		{http.MethodPost, "/resource-groups/%d/resources/1001", ""},
		{http.MethodDelete, "/resource-groups/%d/resources/1001", ""},
	} {
		label := r.method + " " + r.path
		other := api.expect(t, label, outsider, r.method, fmt.Sprintf(r.path, groupID), r.body, http.StatusNotFound)
		missing := api.expect(t, label, outsider, r.method, fmt.Sprintf(r.path, noGroupID), r.body, http.StatusNotFound)
		wantFailure(t, label, other, "Resource group not found", "")
		var a, b response.Failure
		decode(t, other, &a)
		decode(t, missing, &b)
		a.Path, a.Timestamp, b.Path, b.Timestamp = "", time.Time{}, "", time.Time{}
		if !reflect.DeepEqual(a, b) {
			t.Errorf("%s: another workspace's group and no group answer differently:\n%s\n%s", label, other, missing)
		}
	}
}

// Every group route needs a signed-in user: no token is 401.
func TestGroupRoutesNeedAToken(t *testing.T) {
	api := newTestAPI(t, newFakeRepository())
	for _, r := range []struct{ method, path string }{
		{http.MethodPost, "/resource-groups"},
		{http.MethodGet, "/resource-groups?workspaceId=100"},
		{http.MethodPatch, "/resource-groups/10"},
		{http.MethodDelete, "/resource-groups/10"},
		{http.MethodPost, "/resource-groups/10/resources/1001"},
		{http.MethodDelete, "/resource-groups/10/resources/1001"},
	} {
		label := r.method + " " + r.path
		wantFailure(t, label, api.expect(t, label, 0, r.method, r.path, `{}`, http.StatusUnauthorized), "Missing or invalid Authorization header", "")
	}
}
