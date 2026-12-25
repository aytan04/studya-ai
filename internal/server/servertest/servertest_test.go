package servertest_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/aytan04/studya/internal/auth"
	"github.com/aytan04/studya/internal/db"
	"github.com/aytan04/studya/internal/invite"
	"github.com/aytan04/studya/internal/question"
	"github.com/aytan04/studya/internal/resource"
	"github.com/aytan04/studya/internal/server"
	"github.com/aytan04/studya/internal/server/servertest"
	"github.com/aytan04/studya/internal/testutil"
	"github.com/aytan04/studya/internal/workbench"
	"github.com/aytan04/studya/internal/workspace"
)

// These tests show how a test uses servertest, and check that each part of
// the server is wired as main wires it. The ones on the database skip
// without TEST_DATABASE_URL.

// newWorkspace creates a workspace through the router, as the user of token.
func newWorkspace(t *testing.T, srv *servertest.Server, token string) workspace.WorkspaceResponse {
	t.Helper()
	res := testutil.Do(t, srv, http.MethodPost, "/api/v1/workspaces", token, `{"name":"Biology"}`)
	return testutil.Data[workspace.WorkspaceResponse](t, testutil.MustStatus(t, res, http.StatusCreated))
}

// With NoDatabase, the router runs without Postgres: a request that the app
// refuses before it needs the database gets its real answer, with the CORS
// headers. A token from Token gets a request past RequireAuth.
func TestWithoutADatabase(t *testing.T) {
	srv := servertest.New(t, servertest.Options{NoDatabase: true})
	if srv.Pool != nil {
		t.Error("NoDatabase, and still a pool")
	}
	req := httptest.NewRequest(http.MethodGet, "/health", nil)
	req.Header.Set("Origin", servertest.Origin)
	res := testutil.MustOK(t, testutil.Send(t, srv, req))
	if got := res.Header.Get("Access-Control-Allow-Origin"); got != servertest.Origin {
		t.Errorf("Access-Control-Allow-Origin: %q, want %q", got, servertest.Origin)
	}
	testutil.MustFail(t, testutil.Do(t, srv, http.MethodGet, "/api/v1/workspaces", "", nil),
		http.StatusUnauthorized, "Missing or invalid Authorization header")
	testutil.MustFail(t, testutil.Do(t, srv, http.MethodPatch, "/api/v1/workbenches/abc", srv.Token(t, 42), `{"name":"Cells"}`),
		http.StatusBadRequest, "Invalid id")
}

// The rate limits are off unless the test turns them on. Six logins with an
// empty body: the handler refuses each one (400) before it needs the
// database, and with the limits on, the sixth gets the login limit's 429.
func TestRateLimitsAreOffUnlessAsked(t *testing.T) {
	for _, tt := range []struct {
		rateLimit bool
		sixth     int
	}{
		{false, http.StatusBadRequest},
		{true, http.StatusTooManyRequests},
	} {
		srv := servertest.New(t, servertest.Options{NoDatabase: true, RateLimit: tt.rateLimit})
		for i := 1; i <= 6; i++ {
			want := http.StatusBadRequest
			if i == 6 {
				want = tt.sixth
			}
			if res := testutil.Do(t, srv, http.MethodPost, "/api/v1/auth/login", "", `{}`); res.Status != want {
				t.Errorf("RateLimit %v, login %d: %v; want %d", tt.rateLimit, i, res, want)
			}
		}
	}
}

// Change changes the Deps before the router is built, and Logger gets the
// app's logs.
func TestChangeAndLogger(t *testing.T) {
	var logs bytes.Buffer
	srv := servertest.New(t, servertest.Options{
		NoDatabase: true,
		Logger:     slog.New(slog.NewTextHandler(&logs, nil)),
		Change: func(d *server.Deps) {
			d.HealthChecks["disk"] = func(context.Context) error { return errors.New("the disk is full") }
		},
	})
	testutil.MustFail(t, testutil.Do(t, srv, http.MethodGet, "/health", "", nil), http.StatusServiceUnavailable, "Service unavailable")
	if !strings.Contains(logs.String(), "the disk is full") {
		t.Errorf("the logs do not say which check failed: %s", logs.String())
	}
}

// What a test makes through the router is committed for real, and it is
// gone once the test ends: the user from User, their workspace and their
// upload, and the uploads' folder.
func TestWhatATestMakesIsGoneAfterIt(t *testing.T) {
	pool := testutil.DB(t)
	var userID, workspaceID, resourceID int64
	var folder string
	t.Run("the test", func(t *testing.T) {
		srv := servertest.New(t, servertest.Options{})
		u, token := srv.User(t)
		me := testutil.Data[map[string]any](t, testutil.MustOK(t, testutil.Do(t, srv, http.MethodGet, "/api/v1/auth/me", token, nil)))
		if me["email"] != u.Email {
			t.Errorf("GET /auth/me: %v, want the user %s", me, u.Email)
		}
		ws := newWorkspace(t, srv, token)
		r := testutil.Data[resource.ResourceResponse](t, testutil.MustStatus(t,
			srv.Upload(t, token, ws.ID, "notes.txt", "Cells divide."), http.StatusCreated))
		srv.WaitProcessed(t, token, r.ID)
		userID, workspaceID, resourceID, folder = u.ID, ws.ID, r.ID, srv.Files.Root()
	})
	for _, c := range []struct {
		table string
		id    int64
	}{{"users", userID}, {"workspaces", workspaceID}, {"resources", resourceID}} {
		var n int64
		if err := pool.QueryRow(context.Background(), "SELECT count(*) FROM "+c.table+" WHERE id = $1", c.id).Scan(&n); err != nil {
			t.Fatal(err)
		}
		if n != 0 {
			t.Errorf("after the test: %d rows of %s with id %d, want 0", n, c.table, c.id)
		}
	}
	if _, err := os.Stat(folder); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("after the test, the uploads' folder %s is still there: %v", folder, err)
	}
}

// Login signs in through the real route, with WithPassword's password.
func TestLogin(t *testing.T) {
	srv := servertest.New(t, servertest.Options{})
	u, _ := srv.User(t, testutil.WithPassword("correct horse"))
	token := srv.Login(t, u.Email, "correct horse")
	me := testutil.Data[map[string]any](t, testutil.MustOK(t, testutil.Do(t, srv, http.MethodGet, "/api/v1/auth/me", token, nil)))
	if me["email"] != u.Email {
		t.Errorf("GET /auth/me with the login's token: %v, want the user %s", me, u.Email)
	}
	testutil.MustFail(t, testutil.Do(t, srv, http.MethodPost, "/api/v1/auth/login", "",
		auth.LoginRequest{Email: u.Email, Password: "wrong horse"}), http.StatusUnauthorized, "Invalid email or password")
}

// The fake Google signs in only the tokens it was given. A first sign-in
// makes an account through the router, which DeleteUserAtEnd deletes.
func TestGoogleSignIn(t *testing.T) {
	srv := servertest.New(t, servertest.Options{})
	email := testutil.Email()
	testutil.DeleteUserAtEnd(t, email)
	srv.Google.Add("google-token", auth.GoogleUser{Sub: "google-" + email, Email: email, Name: "Ana", EmailVerified: true})

	res := testutil.MustOK(t, testutil.Do(t, srv, http.MethodPost, "/api/v1/auth/google", "", `{"accessToken":"google-token"}`))
	if got := testutil.Data[auth.AuthResponse](t, res); got.User.Email != email || !got.User.GoogleLinked || got.Tokens.AccessToken == "" {
		t.Errorf("the first Google sign-in: %+v, want a new account for %s", got, email)
	}
	testutil.MustFail(t, testutil.Do(t, srv, http.MethodPost, "/api/v1/auth/google", "", `{"accessToken":"another token"}`),
		http.StatusUnauthorized, "Invalid Google token")
}

// oneQuestion is an answer of the fake AI model: one true_false question
// that follows the app's rules.
const oneQuestion = `{"questions":[{"type":"true_false","difficulty":"easy","text":"Is the cell the unit of life?",` +
	`"options":["True","False"],"correctAnswer":"True","explanation":"The notes say so."}]}`

// An upload is processed in the background: its text is read, and the file
// is copied to the fake Gemini. Question generation then asks the fake AI
// model, and saves its answer.
func TestUploadsAndQuestionsRunOnTheFakes(t *testing.T) {
	srv := servertest.New(t, servertest.Options{})
	_, token := srv.User(t)
	ws := newWorkspace(t, srv, token)
	const notes = "The cell is the unit of life."
	r := testutil.Data[resource.ResourceResponse](t, testutil.MustStatus(t, srv.Upload(t, token, ws.ID, "cells.txt", notes), http.StatusCreated))

	content := srv.WaitProcessed(t, token, r.ID)
	if content.ExtractionStatus != "done" || content.HTML == nil || !strings.Contains(*content.HTML, notes) {
		t.Errorf("the processed file: %+v, want done, with its text", content)
	}
	if ups := srv.Gemini.Uploads(); len(ups) != 1 || string(ups[0].Data) != notes {
		t.Errorf("the fake Gemini got %+v, want the file once", ups)
	}

	wb := testutil.Data[workbench.WorkbenchResponse](t, testutil.MustStatus(t, testutil.Do(t, srv, http.MethodPost, "/api/v1/workbenches", token,
		map[string]any{"workspaceId": ws.ID, "name": "Cells"}), http.StatusCreated))
	testutil.MustOK(t, testutil.Do(t, srv, http.MethodPut, fmt.Sprintf("/api/v1/workbenches/%d/resources", wb.ID), token,
		map[string]any{"resourceIds": []int64{r.ID}}))
	srv.AI.Text = oneQuestion
	got := testutil.Data[question.GenerateResponse](t, testutil.MustStatus(t, testutil.Do(t, srv, http.MethodPost, "/api/v1/questions", token,
		map[string]any{"workbenchId": wb.ID, "count": 1, "types": []string{"true_false"}}), http.StatusCreated))
	if got.Created != 1 || len(got.Questions) != 1 || got.Questions[0].Text != "Is the cell the unit of life?" {
		t.Errorf("POST /questions: %+v, want the fake model's question", got)
	}
	if calls := srv.AI.Calls(); len(calls) != 1 {
		t.Errorf("the fake model got %d calls, want 1", len(calls))
	}
}

// The app's emails land in the Mailbox, a moment after the answer. An
// invite to an email without an account carries a link with the invite's
// token, which the new account then accepts.
func TestInviteEmailsGoToTheMailbox(t *testing.T) {
	srv := servertest.New(t, servertest.Options{})
	_, ownerToken := srv.User(t)
	ws := newWorkspace(t, srv, ownerToken)
	email := testutil.Email()
	testutil.MustStatus(t, testutil.Do(t, srv, http.MethodPost, fmt.Sprintf("/api/v1/workspaces/%d/invites", ws.ID), ownerToken,
		invite.InviteRequest{Email: email, Role: workspace.RoleMember}), http.StatusCreated)

	sent := srv.Mail.Wait(t, 1) // the app sends it after its answer
	if len(sent) != 1 || sent[0].ToEmail != email {
		t.Fatalf("the Mailbox holds %+v, want one email to %s", sent, email)
	}
	if got := srv.Mail.WaitFor(t, strings.ToUpper(email)); got != sent[0] {
		t.Errorf("WaitFor: %+v, want the email to %s, found in any case", got, email)
	}
	start := servertest.Origin + "/invites/accept?token="
	_, link, found := strings.Cut(sent[0].Text, start)
	if !found {
		t.Fatalf("the email has no link that starts with %s: %s", start, sent[0].Text)
	}
	token, err := url.QueryUnescape(strings.Fields(link)[0])
	if err != nil {
		t.Fatal(err)
	}

	_, inviteeToken := srv.User(t, func(u *db.User) { u.Email = email })
	accepted := testutil.Data[invite.AcceptResponse](t, testutil.MustOK(t, testutil.Do(t, srv, http.MethodPost, "/api/v1/invites/accept",
		inviteeToken, invite.AcceptRequest{Token: token})))
	if accepted.WorkspaceID != ws.ID || accepted.Role != workspace.RoleMember {
		t.Errorf("the accept: %+v, want a member of workspace %d", accepted, ws.ID)
	}
}

// With NoProcessor, nothing works on an upload: it stays pending, and the
// fake Gemini gets nothing.
func TestNoProcessorLeavesUploadsPending(t *testing.T) {
	srv := servertest.New(t, servertest.Options{NoProcessor: true})
	_, token := srv.User(t)
	ws := newWorkspace(t, srv, token)
	r := testutil.Data[resource.ResourceResponse](t, testutil.MustStatus(t, srv.Upload(t, token, ws.ID, "notes.txt", "Cells divide."), http.StatusCreated))
	time.Sleep(200 * time.Millisecond) // a Processor needs a few milliseconds for such a file
	got := testutil.Data[resource.ContentResponse](t, testutil.MustOK(t,
		testutil.Do(t, srv, http.MethodGet, fmt.Sprintf("/api/v1/resources/%d/content", r.ID), token, nil)))
	if got.ExtractionStatus != "pending" || len(srv.Gemini.Uploads()) != 0 {
		t.Errorf("got %+v and %d Gemini uploads, want pending and none", got, len(srv.Gemini.Uploads()))
	}
}

// Uploads may hold 1 MB unless the test says otherwise.
func TestMaxUploadMB(t *testing.T) {
	big := strings.Repeat("a", 1<<20+1) // 1 MB and one byte
	for _, tt := range []struct {
		maxUploadMB int64
		want        int
	}{
		{0, http.StatusRequestEntityTooLarge},
		{2, http.StatusCreated},
	} {
		srv := servertest.New(t, servertest.Options{MaxUploadMB: tt.maxUploadMB, NoProcessor: true})
		_, token := srv.User(t)
		if res := srv.Upload(t, token, newWorkspace(t, srv, token).ID, "big.txt", big); res.Status != tt.want {
			t.Errorf("MaxUploadMB %d: %v; want %d", tt.maxUploadMB, res, tt.want)
		}
	}
}
