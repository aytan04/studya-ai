package flashcard

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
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

// testAPI is the flashcard routes behind the real RequireAuth and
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

// request is a request as userID, with body as JSON.
func (a testAPI) request(t *testing.T, userID int64, method, path, body string) *http.Request {
	t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	pair, err := a.tokens.Issue(userID)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+pair.AccessToken)
	return req
}

// expect sends method path with body as userID, and fails the test unless
// the status is want.
func (a testAPI) expect(t *testing.T, userID int64, method, path, body string, want int) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	a.r.ServeHTTP(rec, a.request(t, userID, method, path, body))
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

// data decodes the data of a success body as an object, key by key.
func data(t *testing.T, raw []byte) map[string]json.RawMessage {
	t.Helper()
	var body struct {
		Success bool            `json:"success"`
		Data    json.RawMessage `json:"data"`
	}
	var m map[string]json.RawMessage
	if err := json.Unmarshal(raw, &body); err != nil || !body.Success || json.Unmarshal(body.Data, &m) != nil {
		t.Fatalf("not a success with an object: %s", raw)
	}
	return m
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
	setKeys  = []string{"cardCount", "createdAt", "createdById", "description", "id", "title", "updatedAt", "workspaceId"}
	cardKeys = []string{"back", "createdAt", "front", "id", "position", "setId", "updatedAt"}
)

// The binding refuses a bad body before the service runs: 400, with the
// field named as the JSON names it.
func TestGenerateRefusesABadBody(t *testing.T) {
	tests := []struct{ name, body, field string }{
		{"no workspaceId", `{"workbenchId": 10}`, "workspaceId"},
		{"a workspaceId of 0", `{"workspaceId": 0, "workbenchId": 10}`, "workspaceId"},
		{"a workbenchId below 1", `{"workspaceId": 7, "workbenchId": -1}`, "workbenchId"},
		{"a count of 4", `{"workspaceId": 7, "workbenchId": 10, "count": 4}`, "count"},
		{"a count of 51", `{"workspaceId": 7, "workbenchId": 10, "count": 51}`, "count"},
		{"11 resources", `{"workspaceId": 7, "resourceIds": [1,2,3,4,5,6,7,8,9,10,11]}`, "resourceIds"},
		{"a resource id of 0", `{"workspaceId": 7, "resourceIds": [200, 0]}`, "resourceIds[1]"},
		{"a title of 201 characters", fmt.Sprintf(`{"workspaceId": 7, "workbenchId": 10, "title": %q}`, strings.Repeat("ə", 201)), "title"},
		{"a language of 31 characters", fmt.Sprintf(`{"workspaceId": 7, "workbenchId": 10, "language": %q}`, strings.Repeat("a", 31)), "language"},
		{"instructions of 501 characters", fmt.Sprintf(`{"workspaceId": 7, "workbenchId": 10, "instructions": %q}`, strings.Repeat("é", 501)), "instructions"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			a := newTestAPI(t)
			rec := a.expect(t, editor, http.MethodPost, "/flashcards/sets", tt.body, http.StatusBadRequest)
			if f := failure(t, rec); f.Message != "Validation failed" || len(f.Errors) != 1 || f.Errors[0].Field != tt.field {
				t.Errorf("got %s, want Validation failed for %q", rec.Body, tt.field)
			}
			a.st.wantStoppedBeforeTheLock()
		})
	}
	t.Run("not JSON", func(t *testing.T) {
		a := newTestAPI(t)
		rec := a.expect(t, editor, http.MethodPost, "/flashcards/sets", `{"workspaceId":`, http.StatusBadRequest)
		if f := failure(t, rec); f.Message != "Invalid JSON body" {
			t.Errorf("got %s, want Invalid JSON body", rec.Body)
		}
	})
}

// POST answers 201 with {requested, created, set}: the set in the fields of
// SetResponse, with its cards in the fields of CardResponse.
func TestGenerateOverHTTP(t *testing.T) {
	a := newTestAPI(t)
	rec := a.expect(t, editor, http.MethodPost, "/flashcards/sets", `{"workspaceId": 7, "workbenchId": 10, "count": 0}`, http.StatusCreated)
	got := data(t, rec.Body.Bytes())
	if !slices.Equal(keys(got), []string{"created", "requested", "set"}) || string(got["requested"]) != "20" || string(got["created"]) != "20" {
		t.Fatalf("POST answered %s", rec.Body)
	}
	var set map[string]json.RawMessage
	if err := json.Unmarshal(got["set"], &set); err != nil {
		t.Fatal(err)
	}
	if want := append(slices.Clone(setKeys), "cards"); !slices.Equal(keys(set), slices.Sorted(slices.Values(want))) {
		t.Errorf("the set's keys %v, want %v", keys(set), want)
	}
	var cards []map[string]json.RawMessage
	if err := json.Unmarshal(set["cards"], &cards); err != nil || len(cards) != 20 || !slices.Equal(keys(cards[0]), cardKeys) {
		t.Errorf("the cards: %s", set["cards"])
	}
	if string(cards[19]["position"]) != "19" {
		t.Errorf("the last card's position: %s", cards[19]["position"])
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
	for _, tt := range []struct {
		method, path, body string
		want               bool
	}{
		{http.MethodPost, "/flashcards/sets", `{"workspaceId": 7, "workbenchId": 10}`, true},
		{http.MethodGet, "/flashcards/sets?workspaceId=7", "", false},
	} {
		rec := &deadlineRecorder{ResponseRecorder: httptest.NewRecorder()}
		start := time.Now()
		a.r.ServeHTTP(rec, a.request(t, editor, tt.method, tt.path, tt.body))
		if left := rec.deadline.Sub(start); tt.want && (left < 120*time.Second || left > 125*time.Second) {
			t.Errorf("%s: a deadline %v from the start, want 120s", tt.method, left)
		}
		if !tt.want && !rec.deadline.IsZero() {
			t.Errorf("%s: a deadline of its own, want the server's", tt.method)
		}
	}
}

// The waits go out as Retry-After: the user's "ai-generate" limit, and the
// free tier's 429.
func TestGenerateSendsRetryAfter(t *testing.T) {
	t.Run("the user's limit", func(t *testing.T) {
		a := newTestAPI(t)
		a.st.count.err = &response.AppError{Status: http.StatusTooManyRequests, Message: "Too many requests, try again later", RetryAfter: 6 * time.Minute}
		rec := a.expect(t, editor, http.MethodPost, "/flashcards/sets", `{"workspaceId": 7, "workbenchId": 10}`, http.StatusTooManyRequests)
		if got := rec.Header().Get("Retry-After"); got != "360" {
			t.Errorf("Retry-After %q, want 360", got)
		}
	})
	t.Run("the free tier's 429", func(t *testing.T) {
		a := newTestAPI(t)
		a.st.gen.Answers = []aitest.Answer{{Err: ai.RateLimitError(17 * time.Second)}}
		rec := a.expect(t, editor, http.MethodPost, "/flashcards/sets", `{"workspaceId": 7, "workbenchId": 10}`, http.StatusTooManyRequests)
		if got := rec.Header().Get("Retry-After"); got != "60" {
			t.Errorf("Retry-After %q, want 60", got)
		}
	})
}

// The set routes answer the shapes of PART 3, and refuse a bad request.
func TestSetRoutesOverHTTP(t *testing.T) {
	a := newTestAPI(t)
	set, _ := a.st.repo.add(2)
	path := fmt.Sprintf("/flashcards/sets/%d", set)

	rec := a.expect(t, member, http.MethodGet, "/flashcards/sets?workspaceId=7", "", http.StatusOK)
	var list struct {
		Data []map[string]json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil || len(list.Data) != 1 || !slices.Equal(keys(list.Data[0]), setKeys) ||
		string(list.Data[0]["cardCount"]) != "2" {
		t.Errorf("the list: %s; want one set in the fields of SetResponse, with 2 cards", rec.Body)
	}
	for _, query := range []string{"", "?workspaceId=0", "?workspaceId=abc"} {
		a.expect(t, member, http.MethodGet, "/flashcards/sets"+query, "", http.StatusBadRequest)
	}

	got := data(t, a.expect(t, member, http.MethodGet, path, "", http.StatusOK).Body.Bytes())
	if _, ok := got["cards"]; !ok || len(got) != len(setKeys)+1 {
		t.Errorf("GET %s: keys %v, want the set's and cards", path, keys(got))
	}

	got = data(t, a.expect(t, editor, http.MethodPatch, path, `{"title": " Cells "}`, http.StatusOK).Body.Bytes())
	if !slices.Equal(keys(got), setKeys) || string(got["title"]) != `"Cells"` {
		t.Errorf("PATCH %s: %v", path, got)
	}
	if f := failure(t, a.expect(t, editor, http.MethodPatch, path, `{}`, http.StatusBadRequest)); f.Message != "Nothing to update" {
		t.Errorf("PATCH {}: %+v", f)
	}
	if f := failure(t, a.expect(t, editor, http.MethodPatch, path, fmt.Sprintf(`{"description": %q}`, strings.Repeat("ə", 1001)),
		http.StatusBadRequest)); f.Message != "Validation failed" || f.Errors[0].Field != "description" {
		t.Errorf("PATCH a long description: %+v", f)
	}
	a.expect(t, editor, http.MethodGet, "/flashcards/sets/abc", "", http.StatusBadRequest)

	rec = a.expect(t, editor, http.MethodDelete, path, "", http.StatusOK)
	if got := data(t, rec.Body.Bytes()); string(got["message"]) != `"Flashcard set deleted"` || len(got) != 1 {
		t.Errorf("DELETE answered %s", rec.Body)
	}
}

// The card routes answer CardResponse, and refuse a bad request.
func TestCardRoutesOverHTTP(t *testing.T) {
	a := newTestAPI(t)
	set, ids := a.st.repo.add(2)

	rec := a.expect(t, editor, http.MethodPost, fmt.Sprintf("/flashcards/sets/%d/cards", set),
		`{"front": "Azərbaycanın paytaxtı?", "back": "Bakı"}`, http.StatusCreated)
	if got := data(t, rec.Body.Bytes()); !slices.Equal(keys(got), cardKeys) || string(got["position"]) != "2" {
		t.Errorf("POST a card: %s", rec.Body)
	}
	for _, tt := range []struct{ body, field string }{
		{`{"back": "Bakı"}`, "front"},
		{`{"front": "Paytaxt?"}`, "back"},
		{fmt.Sprintf(`{"front": %q, "back": "x"}`, strings.Repeat("ə", 301)), "front"},
	} {
		rec := a.expect(t, editor, http.MethodPost, fmt.Sprintf("/flashcards/sets/%d/cards", set), tt.body, http.StatusBadRequest)
		if f := failure(t, rec); f.Message != "Validation failed" || f.Errors[0].Field != tt.field {
			t.Errorf("POST %s: %s, want Validation failed for %q", tt.body, rec.Body, tt.field)
		}
	}

	path := fmt.Sprintf("/flashcards/cards/%d", ids[0])
	rec = a.expect(t, editor, http.MethodPatch, path, `{"position": 1}`, http.StatusOK)
	if got := data(t, rec.Body.Bytes()); !slices.Equal(keys(got), cardKeys) || string(got["position"]) != "1" {
		t.Errorf("PATCH the position: %s", rec.Body)
	}
	if f := failure(t, a.expect(t, editor, http.MethodPatch, path, `{"position": -1}`, http.StatusBadRequest)); f.Errors[0].Field != "position" {
		t.Errorf("PATCH a position of -1: %+v", f)
	}
	if f := failure(t, a.expect(t, editor, http.MethodPatch, path, `{"front": "", "back": "x"}`, http.StatusBadRequest)); f.Message != "Front must be 3 to 300 characters" {
		t.Errorf("PATCH an empty front: %+v", f)
	}
	a.expect(t, editor, http.MethodPatch, "/flashcards/cards/0", `{"position": 1}`, http.StatusBadRequest)

	rec = a.expect(t, editor, http.MethodDelete, path, "", http.StatusOK)
	if got := data(t, rec.Body.Bytes()); string(got["message"]) != `"Flashcard deleted"` || len(got) != 1 {
		t.Errorf("DELETE answered %s", rec.Body)
	}
}
