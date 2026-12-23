package invite

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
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

// testAPI is the invite routes behind the real RequireAuth, on repo: the fake
// one here, the real one on Postgres in integration_test.go. Its emails go to
// mailer, what the service logs goes to logs, and its background work runs at
// once.
type testAPI struct {
	r        *gin.Engine
	tokens   *auth.TokenManager
	mailer   *fakeMailer
	logs     *bytes.Buffer
	signedIn gin.HandlersChain // RequireAuth, for a test that mounts more routes
}

func newTestAPI(t *testing.T, repo Repository) testAPI {
	t.Helper()
	tokens := auth.NewTokenManager(&config.Config{
		JWTAccessSecret:  "test-access-secret-at-least-32-chars",
		JWTRefreshSecret: "test-refresh-secret-at-least-32-chars",
		JWTAccessTTL:     time.Minute,
		JWTRefreshTTL:    time.Hour,
	})
	mailer, logs := &fakeMailer{}, &bytes.Buffer{}
	svc := NewService(repo, mailer, testFrontendURL, slog.New(slog.NewTextHandler(logs, nil)))
	svc.runAsync = func(work func()) { work() }
	r := gin.New()
	r.Use(middleware.ErrorHandler())
	signedIn := gin.HandlersChain{auth.NewAuthenticator(tokens, notRevoked{}, slog.New(slog.DiscardHandler)).RequireAuth()}
	// No invite limit here: server/invite_limit_test.go checks the real one.
	RegisterRoutes(r, NewHandler(svc), signedIn, func(*gin.Context) {})
	return testAPI{r: r, tokens: tokens, mailer: mailer, logs: logs, signedIn: signedIn}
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

// Both routes need a signed-in user.
func TestRoutesNeedAToken(t *testing.T) {
	api := newTestAPI(t, newFakeRepository())
	api.expect(t, "invite", 0, http.MethodPost, "/workspaces/100/invites", `{"email":"ana@mail.com","role":"member"}`, http.StatusUnauthorized)
	api.expect(t, "accept", 0, http.MethodPost, "/invites/accept", `{"token":"abc"}`, http.StatusUnauthorized)
}

// The binding refuses a missing or bad email, and a missing role or one but
// editor and member, naming the JSON field; and a body that is not JSON.
// Nothing is stored, and no email goes out.
func TestInviteRefusesABadBody(t *testing.T) {
	for _, tt := range []struct {
		label, body, message string
		field                string // the field the errors name, if any
	}{
		{"no email", `{"role":"member"}`, "Validation failed", "email"},
		{"not an email", `{"email":"ana","role":"member"}`, "Validation failed", "email"},
		{"too long", `{"email":"` + strings.Repeat("a", 243) + `@example.com","role":"member"}`, "Validation failed", "email"},
		{"no role", `{"email":"ana@mail.com"}`, "Validation failed", "role"},
		{"role owner", `{"email":"ana@mail.com","role":"owner"}`, "Validation failed", "role"},
		{"not JSON", `{"email":`, "Invalid JSON body", ""},
	} {
		repo := newFakeRepository()
		api := newTestAPI(t, repo)
		body := api.expect(t, tt.label, owner, http.MethodPost, "/workspaces/100/invites", tt.body, http.StatusBadRequest)
		wantFailure(t, tt.label, body, tt.message, tt.field)
		if len(repo.invites) != 0 || len(api.mailer.sent) != 0 {
			t.Errorf("%s: an invite was stored or sent anyway", tt.label)
		}
	}
}

// The binding refuses a missing, empty or too long token, and a body that is
// not JSON.
func TestAcceptRefusesABadBody(t *testing.T) {
	api := newTestAPI(t, newFakeRepository())
	for _, tt := range []struct {
		label, body, message string
		field                string // the field the errors name, if any
	}{
		{"no token", `{}`, "Validation failed", "token"},
		{"empty token", `{"token":""}`, "Validation failed", "token"},
		{"101 characters", `{"token":"` + strings.Repeat("a", 101) + `"}`, "Validation failed", "token"},
		{"not JSON", `{"token":`, "Invalid JSON body", ""},
	} {
		body := api.expect(t, tt.label, outsider, http.MethodPost, "/invites/accept", tt.body, http.StatusBadRequest)
		wantFailure(t, tt.label, body, tt.message, tt.field)
	}
}

// A workspace id that is not a positive integer is 400 Invalid id.
func TestInviteBadIDIs400(t *testing.T) {
	api := newTestAPI(t, newFakeRepository())
	for _, id := range []string{"abc", "0", "-1", "1.5"} {
		path := "/workspaces/" + id + "/invites"
		body := api.expect(t, path, owner, http.MethodPost, path, `{"email":"ana@mail.com","role":"member"}`, http.StatusBadRequest)
		wantFailure(t, path, body, "Invalid id", "")
	}
}

// Both routes answer {"success": true, "data": ...}: an invite 201, with
// expiresAt only for an email that got a link; an accept 200. The data has the
// agreed camelCase fields, and no others.
func TestSuccessShapes(t *testing.T) {
	repo := newFakeRepository()
	api := newTestAPI(t, repo)

	for _, c := range []struct {
		label, email string
		fields       []string
	}{
		{"invite an account", "outsider@example.com", []string{"email", "role", "status"}},
		{"invite an email", "ana@mail.com", []string{"email", "expiresAt", "role", "status"}},
	} {
		var got success[map[string]any]
		body := `{"email":"` + c.email + `","role":"member"}`
		decode(t, api.expect(t, c.label, owner, http.MethodPost, "/workspaces/100/invites", body, http.StatusCreated), &got)
		if !got.Success || !slices.Equal(keys(got.Data), c.fields) {
			t.Errorf("%s: got %+v, want success and the fields %v", c.label, got, c.fields)
		}
	}

	ana := repo.addUser("ana@mail.com")
	var accepted success[map[string]any]
	body := `{"token":"` + tokenIn(t, api.mailer.sent[len(api.mailer.sent)-1]) + `"}`
	decode(t, api.expect(t, "accept", ana, http.MethodPost, "/invites/accept", body, http.StatusOK), &accepted)
	if want := []string{"role", "workspaceId"}; !accepted.Success || !slices.Equal(keys(accepted.Data), want) {
		t.Errorf("accept: got %+v, want success and the fields %v", accepted, want)
	}
}

// When the email cannot be sent, the invite still stands: 201, as when it
// goes out, for both kinds of invite. The failure is logged, without the
// address, the link or the token.
func TestInviteAnswers201WhenTheEmailFails(t *testing.T) {
	repo := newFakeRepository()
	api := newTestAPI(t, repo)
	api.mailer.err = errors.New("brevo answered 500 Internal Server Error")

	var invited, added success[InviteResponse]
	decode(t, api.expect(t, "an email without an account", owner, http.MethodPost, "/workspaces/100/invites",
		`{"email":"ana@mail.com","role":"member"}`, http.StatusCreated), &invited)
	decode(t, api.expect(t, "an account", owner, http.MethodPost, "/workspaces/100/invites",
		`{"email":"outsider@example.com","role":"member"}`, http.StatusCreated), &added)
	if invited.Data.Status != StatusInvited || added.Data.Status != StatusAdded || len(repo.invites) != 2 {
		t.Errorf("got %q and %q, with %d invites stored; want invited and added, both stored",
			invited.Data.Status, added.Data.Status, len(repo.invites))
	}

	logs := api.logs.String()
	for _, part := range []string{
		`level=ERROR msg="cannot send the invite email" workspace_id=100`,
		`level=ERROR msg="cannot send the member added email" workspace_id=100`,
		"brevo answered 500",
	} {
		if !strings.Contains(logs, part) {
			t.Errorf("the logs lack %q:\n%s", part, logs)
		}
	}
	for _, secret := range []string{tokenIn(t, api.mailer.sent[0]), "invites/accept", "ana@mail.com", "outsider@example.com"} {
		if strings.Contains(logs, secret) {
			t.Errorf("the logs hold %q:\n%s", secret, logs)
		}
	}
}
