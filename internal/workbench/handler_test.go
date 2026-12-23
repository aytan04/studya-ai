package workbench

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
	"strconv"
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

// testAPI is the workbench routes behind the real RequireAuth, on repo: the
// fake one here, the real one on Postgres in integration_test.go.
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

func keys(m map[string]any) []string {
	return slices.Sorted(maps.Keys(m))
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

// sameFailure fails the test unless the error bodies a and b are the same in
// everything but path and timestamp, which name the request and its moment,
// and requestId, which the real router adds to each request.
func sameFailure(t *testing.T, label string, a, b []byte) {
	t.Helper()
	var fa, fb response.Failure
	decode(t, a, &fa)
	decode(t, b, &fb)
	for _, f := range []*response.Failure{&fa, &fb} {
		f.Path, f.RequestID, f.Timestamp = "", "", time.Time{}
	}
	if !reflect.DeepEqual(fa, fb) {
		t.Errorf("%s: the bodies differ:\n%s\n%s", label, a, b)
	}
}

// The binding refuses a missing or bad workspaceId, a missing, empty or too
// long name, and a body that is not JSON, naming the JSON field. Nothing is
// stored.
func TestCreateRefusesABadBody(t *testing.T) {
	long := strings.Repeat("a", 101)
	for _, tt := range []struct {
		label, body, message string
		field                string // the field the errors name, if any
	}{
		{"no workspaceId", `{"name":"Cells"}`, "Validation failed", "workspaceId"},
		{"workspaceId 0", `{"workspaceId":0,"name":"Cells"}`, "Validation failed", "workspaceId"},
		{"workspaceId -1", `{"workspaceId":-1,"name":"Cells"}`, "Validation failed", "workspaceId"},
		{"workspaceId as text", `{"workspaceId":"100","name":"Cells"}`, "Invalid JSON body", ""},
		{"no name", `{"workspaceId":100}`, "Validation failed", "name"},
		{"empty name", `{"workspaceId":100,"name":""}`, "Validation failed", "name"},
		{"101 characters", `{"workspaceId":100,"name":"` + long + `"}`, "Validation failed", "name"},
		{"not JSON", `{"name":`, "Invalid JSON body", ""},
	} {
		repo := newFakeRepository()
		body := newTestAPI(t, repo).expect(t, tt.label, owner, http.MethodPost, "/workbenches", tt.body, http.StatusBadRequest)
		wantFailure(t, tt.label, body, tt.message, tt.field)
		if len(repo.workbenches) != 2 {
			t.Errorf("%s: a workbench was stored anyway", tt.label)
		}
	}
}

// Rename's binding refuses a missing, empty or too long name, and a body that
// is not JSON. The name stays.
func TestRenameRefusesABadBody(t *testing.T) {
	for _, tt := range []struct {
		label, body, message string
		field                string // the field the errors name, if any
	}{
		{"no name", `{}`, "Validation failed", "name"},
		{"empty name", `{"name":""}`, "Validation failed", "name"},
		{"101 characters", `{"name":"` + strings.Repeat("a", 101) + `"}`, "Validation failed", "name"},
		{"not JSON", `{"name":`, "Invalid JSON body", ""},
	} {
		repo := newFakeRepository()
		body := newTestAPI(t, repo).expect(t, tt.label, owner, http.MethodPatch, "/workbenches/10", tt.body, http.StatusBadRequest)
		wantFailure(t, tt.label, body, tt.message, tt.field)
		if name := repo.workbenches[workbenchID].Name; name != "Cells" {
			t.Errorf("%s: the name is %q now, want Cells", tt.label, name)
		}
	}
}

// GET /workbenches needs ?workspaceId= with a positive integer: a missing,
// empty or non-positive one fails validation (naming the query field), and
// one that is no number, or too large for an int64, is 400 as well, not 500.
func TestListNeedsAWorkspaceID(t *testing.T) {
	api := newTestAPI(t, newFakeRepository())
	for _, tt := range []struct {
		query, message string
		field          string // the field the errors name, if any
	}{
		{"", "Validation failed", "workspaceId"},
		{"?workspaceId=", "Validation failed", "workspaceId"},
		{"?workspaceId=0", "Validation failed", "workspaceId"},
		{"?workspaceId=-3", "Validation failed", "workspaceId"},
		{"?workspaceid=100", "Validation failed", "workspaceId"},
		{"?workspaceId=abc", "Invalid number in the request", ""},
		{"?workspaceId=1.5", "Invalid number in the request", ""},
		{"?workspaceId=99999999999999999999", "Invalid number in the request", ""},
	} {
		body := api.expect(t, tt.query, owner, http.MethodGet, "/workbenches"+tt.query, "", http.StatusBadRequest)
		wantFailure(t, tt.query, body, tt.message, tt.field)
	}
}

// A workbench id that is not a positive integer is 400 Invalid id, on each
// route that takes one.
func TestBadIDIs400(t *testing.T) {
	api := newTestAPI(t, newFakeRepository())
	for _, route := range []struct{ method, suffix, body string }{
		{http.MethodPatch, "", `{"name":"Genetics"}`},
		{http.MethodDelete, "", ""},
		{http.MethodGet, "/resources", ""},
		{http.MethodPut, "/resources", `{"resourceIds":[]}`},
	} {
		for _, id := range []string{"abc", "0", "-1", "1.5"} {
			path := "/workbenches/" + id + route.suffix
			body := api.expect(t, route.method+" "+path, owner, route.method, path, route.body, http.StatusBadRequest)
			wantFailure(t, route.method+" "+path, body, "Invalid id", "")
		}
	}
}

// On a slice, "required" refuses only a missing one: {"resourceIds": []} is
// accepted, and unlinks everything. A missing field, null, an id that is not
// positive, ids that are not numbers, and 51 different ids are 400, and change
// nothing.
func TestSetResourcesBody(t *testing.T) {
	fiftyOne := make([]string, maxResources+1)
	for i := range fiftyOne {
		fiftyOne[i] = strconv.Itoa(5000 + i)
	}
	for _, tt := range []struct {
		label, body, message string
		field                string // the field the errors name, if any
	}{
		{"no field", `{}`, "Validation failed", "resourceIds"},
		{"null", `{"resourceIds":null}`, "Validation failed", "resourceIds"},
		{"an id of 0", `{"resourceIds":[0]}`, "Validation failed", "resourceIds[0]"},
		{"a 0 after a good id", `{"resourceIds":[1001,0]}`, "Validation failed", "resourceIds[1]"},
		{"a negative id", `{"resourceIds":[-5]}`, "Validation failed", "resourceIds[0]"},
		{"ids as text", `{"resourceIds":["1001"]}`, "Invalid JSON body", ""},
		{"not a list", `{"resourceIds":1001}`, "Invalid JSON body", ""},
		{"51 ids", `{"resourceIds":[` + strings.Join(fiftyOne, ",") + `]}`, "A workbench can have at most 50 resources", ""},
	} {
		repo := newFakeRepository()
		repo.links[workbenchID] = []int64{resourceA}
		body := newTestAPI(t, repo).expect(t, tt.label, owner, http.MethodPut, "/workbenches/10/resources", tt.body, http.StatusBadRequest)
		wantFailure(t, tt.label, body, tt.message, tt.field)
		if !slices.Equal(repo.links[workbenchID], []int64{resourceA}) || len(repo.setCalls) != 0 {
			t.Errorf("%s: links %v, or the repository was asked; want the old list", tt.label, repo.links[workbenchID])
		}
	}

	repo := newFakeRepository()
	repo.links[workbenchID] = []int64{resourceA}
	body := newTestAPI(t, repo).expect(t, "an empty list", owner, http.MethodPut, "/workbenches/10/resources", `{"resourceIds":[]}`, http.StatusOK)
	if !strings.Contains(string(body), `"data":[]`) || len(repo.links[workbenchID]) != 0 {
		t.Errorf("an empty list: got %s, links %v; want data [] and no links", body, repo.links[workbenchID])
	}
}

// Every route answers {"success": true, "data": ...}, with the agreed
// camelCase fields and no others: none of a resource's internal columns, and
// times in UTC. Delete answers a message. Empty lists are [], not null.
func TestSuccessShapes(t *testing.T) {
	repo := newFakeRepository()
	api := newTestAPI(t, repo)
	workbenchFields := []string{"createdAt", "createdById", "id", "name", "resourceCount", "updatedAt", "workspaceId"}
	resourceFields := []string{"createdAt", "extractionStatus", "id", "mimeType", "originalName", "sizeBytes"}

	var created success[map[string]any]
	decode(t, api.expect(t, "create", owner, http.MethodPost, "/workbenches", `{"workspaceId":100,"name":"Genetics"}`, http.StatusCreated), &created)
	if !created.Success || !slices.Equal(keys(created.Data), workbenchFields) || !strings.HasSuffix(created.Data["createdAt"].(string), "Z") {
		t.Errorf("create: got %+v, want success, the fields %v, and times in UTC", created, workbenchFields)
	}

	var list success[[]map[string]any]
	decode(t, api.expect(t, "list", member, http.MethodGet, "/workbenches?workspaceId=100", "", http.StatusOK), &list)
	if len(list.Data) != 2 || !slices.Equal(keys(list.Data[0]), workbenchFields) {
		t.Errorf("list: got %+v, want 2 workbenches with the fields %v", list.Data, workbenchFields)
	}

	var renamed success[map[string]any]
	decode(t, api.expect(t, "rename", editor, http.MethodPatch, "/workbenches/10", `{"name":"Cell biology"}`, http.StatusOK), &renamed)
	if renamed.Data["name"] != "Cell biology" || !slices.Equal(keys(renamed.Data), workbenchFields) {
		t.Errorf("rename: got %+v, want the new name and the fields %v", renamed.Data, workbenchFields)
	}

	var set, listed success[[]map[string]any]
	decode(t, api.expect(t, "set resources", editor, http.MethodPut, "/workbenches/10/resources", `{"resourceIds":[1002,1001]}`, http.StatusOK), &set)
	decode(t, api.expect(t, "list resources", member, http.MethodGet, "/workbenches/10/resources", "", http.StatusOK), &listed)
	for label, got := range map[string][]map[string]any{"set resources": set.Data, "list resources": listed.Data} {
		if len(got) != 2 || got[0]["originalName"] != "a.pdf" || !slices.Equal(keys(got[0]), resourceFields) {
			t.Errorf("%s: got %+v, want a.pdf first, with the fields %v", label, got, resourceFields)
		}
	}

	var deleted success[map[string]any]
	decode(t, api.expect(t, "delete", owner, http.MethodDelete, "/workbenches/10", "", http.StatusOK), &deleted)
	if !deleted.Success || len(deleted.Data) != 1 || deleted.Data["message"] != "Workbench deleted" {
		t.Errorf("delete: got %+v, want the message Workbench deleted", deleted)
	}

	// The id decodes as a float64, which %v writes without a fraction.
	for _, path := range []string{"/workbenches?workspaceId=300", fmt.Sprintf("/workbenches/%v/resources", created.Data["id"])} {
		if body := api.expect(t, path, owner, http.MethodGet, path, "", http.StatusOK); !strings.Contains(string(body), `"data":[]`) {
			t.Errorf("%s: got %s, want data []", path, body)
		}
	}
}

// A workbench id that does not exist at all gets the same 404 body as the
// outsider gets for a workbench that exists, on every route that takes a
// workbench id: "Workbench not found". So an outsider cannot learn that the
// id exists. The same goes for a member of another workspace.
func TestOtherWorkbenchesLookMissing(t *testing.T) {
	api := newTestAPI(t, newFakeRepository())
	for _, route := range []struct{ method, suffix, body string }{
		{http.MethodPatch, "", `{"name":"Genetics"}`},
		{http.MethodDelete, "", ""},
		{http.MethodGet, "/resources", ""},
		{http.MethodPut, "/resources", `{"resourceIds":[1001]}`},
	} {
		label := route.method + " /workbenches/:id" + route.suffix
		send := func(who string, userID, id int64) []byte {
			t.Helper()
			path := fmt.Sprintf("/workbenches/%d%s", id, route.suffix)
			return api.expect(t, label+", "+who, userID, route.method, path, route.body, http.StatusNotFound)
		}
		hidden := send("the outsider", outsider, workbenchID)
		wantFailure(t, label, hidden, "Workbench not found", "")
		sameFailure(t, label+", the outsider and no such workbench", hidden, send("no such workbench", outsider, noWorkbenchID))
		sameFailure(t, label+", the outsider and a member, no such workbench", hidden, send("a member, no such workbench", owner, noWorkbenchID))
		sameFailure(t, label+", the outsider and another workspace's", hidden, send("another workspace's", owner, otherWorkbenchID))
	}
}
