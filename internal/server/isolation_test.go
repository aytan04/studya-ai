package server_test

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/aytan04/studya/internal/auth"
	"github.com/aytan04/studya/internal/chat"
	"github.com/aytan04/studya/internal/config"
	"github.com/aytan04/studya/internal/db"
	"github.com/aytan04/studya/internal/flashcard"
	"github.com/aytan04/studya/internal/invite"
	"github.com/aytan04/studya/internal/mail"
	"github.com/aytan04/studya/internal/question"
	"github.com/aytan04/studya/internal/quiz"
	"github.com/aytan04/studya/internal/resource"
	"github.com/aytan04/studya/internal/resourcegroup"
	"github.com/aytan04/studya/internal/server/servertest"
	"github.com/aytan04/studya/internal/testutil"
	"github.com/aytan04/studya/internal/workbench"
	"github.com/aytan04/studya/internal/workspace"
)

// The isolation matrix: every protected route, called by every kind of
// user, with the ids of W1 and with the ids of W2, through the real router
// on the real database. Its rules:
//
//   - Who is not in the workspace (the outsider, the other workspace's
//     owner) gets 404 "<Thing> not found", as for an id that does not
//     exist: never 403, and never 200.
//   - A member may view; an editor may view and edit; the owner may view,
//     edit and manage. Anything else is 403.
//   - The routes that name no workspace (the account, the settings, the
//     list and the creation of workspaces) work for everyone signed in.
//
// Two routes have rules of their own: the owner cannot leave their
// workspace (400), and only the person an invite was sent to can accept it
// (403 for anyone else). And a chat is private (rule own): only the user
// who made it reaches it. Everyone else gets 404, even the owner of its
// workspace, as for a chat that does not exist.
//
// A request that is refused, or that only reads, runs in one shared world,
// which must be exactly as it was when the matrix ends. A request that
// succeeds and writes runs in a fresh world of its own.

// perm is who may call a route.
type perm int

const (
	signedIn perm = iota // anyone signed in: the route names no workspace
	view
	edit
	manage
	// own: only the user who made the row, whatever their role. Anyone else
	// gets 404: the owner of its workspace too, never 403.
	own
)

// may is what each role may do. It is written out here, not taken from
// package workspace: the matrix checks that package's table too.
var may = map[string]map[perm]bool{
	"owner":  {view: true, edit: true, manage: true},
	"editor": {view: true, edit: true},
	"member": {view: true},
}

// roles are the users of a world: W1's owner, editor and member, W2's
// owner, and the outsider, who is in no workspace.
var roles = []string{"owner", "editor", "member", "owner2", "outsider"}

// things are the ids of one workspace's rows that the routes name.
type things struct {
	workspace    int64
	workbench    int64 // with resource linked to it, and two questions
	resource     int64 // in group, and linked to workbench
	freeResource int64 // in no group, and linked to nothing
	group        int64
	question     int64 // a true_false question of medium difficulty
	choice       int64 // a multiple_choice question
	quiz         int64 // with question, then choice
	attempt      int64 // the member's attempt at quiz: question right, choice skipped
	set          int64 // a flashcard set with two cards
	card         int64 // the first card of set
	chat         int64 // the member's chat in workbench, with a question and its answer
	member       int64 // the member id (not the user id) of a member who is not the owner
}

// world is the data that the matrix's requests run on. W1 has its owner, an
// editor and a member; W2 has its owner and a member; the outsider is in no
// workspace, but has an invite to W1 that waits for them.
type world struct {
	users       map[string]db.User // by the names in roles
	w1, w2      things
	inviteToken string   // the token of the outsider's invite, from its email
	secrets     []string // values that no answer may hold
}

func (w world) of(inW1 bool) things {
	if inW1 {
		return w.w1
	}
	return w.w2
}

// newWorld makes a world on the test database. Its users, and so all of
// it, are deleted when the test ends.
func newWorld(t *testing.T, srv *servertest.Server) world {
	t.Helper()
	pool := srv.Pool
	w := world{users: map[string]db.User{}}
	user := func(change ...func(*db.User)) db.User {
		u := testutil.NewUser(t, pool, append(change, testutil.WithPassword("correct horse"))...)
		w.secrets = append(w.secrets, *u.PasswordHash)
		return u
	}
	for _, who := range []string{"owner", "editor", "member", "owner2"} {
		w.users[who] = user()
	}
	w1 := testutil.NewWorkspace(t, pool, w.users["owner"].ID)
	testutil.AddMember(t, pool, w1.ID, w.users["editor"].ID, "editor")
	w.w1 = w.fill(t, pool, w1.ID, w.users["owner"].ID)
	w.w1.member = testutil.AddMember(t, pool, w1.ID, w.users["member"].ID, "member").ID
	w.w1.attempt = attempt(t, pool, w.w1, w.users["member"].ID)
	w.w1.chat = makeChat(t, pool, w.w1, w.users["member"].ID)
	w2 := testutil.NewWorkspace(t, pool, w.users["owner2"].ID)
	w.w2 = w.fill(t, pool, w2.ID, w.users["owner2"].ID)
	member2 := user()
	w.w2.member = testutil.AddMember(t, pool, w2.ID, member2.ID, "member").ID
	w.w2.attempt = attempt(t, pool, w.w2, member2.ID)
	w.w2.chat = makeChat(t, pool, w.w2, member2.ID)

	// The outsider is invited to W1 before they have an account, so the
	// invite waits for them, with a token in its email.
	email := testutil.Email()
	testutil.MustStatus(t, testutil.Do(t, srv, http.MethodPost, fmt.Sprintf("/api/v1/workspaces/%d/invites", w1.ID),
		srv.Token(t, w.users["owner"].ID), invite.InviteRequest{Email: email, Role: workspace.RoleMember}), http.StatusCreated)
	w.inviteToken = inviteToken(t, srv.Mail.WaitFor(t, email))
	w.secrets = append(w.secrets, w.inviteToken)
	w.users["outsider"] = user(func(u *db.User) { u.Email = email })
	return w
}

// fill puts in the workspace the rows that the routes name, made by
// ownerID.
func (w *world) fill(t *testing.T, pool *pgxpool.Pool, workspaceID, ownerID int64) things {
	t.Helper()
	ctx := context.Background()
	q := db.New(pool)
	th := things{workspace: workspaceID}
	th.workbench = testutil.NewWorkbench(t, pool, workspaceID, func(wb *db.Workbench) { wb.CreatedByID = &ownerID }).ID
	// resource makes a file that is done, with its text and a Gemini copy
	// for two days: the AI routes can use it at once.
	resource := func(name string) int64 {
		html, key := "<p>Cells divide.</p>", strings.ToLower(rand.Text())
		gemini, uri, expires := "files/"+key, "https://gemini.test/files/"+key, time.Now().Add(47*time.Hour)
		r := testutil.NewResource(t, pool, workspaceID, "done", func(r *db.Resource) {
			r.OriginalName, r.UploadedByID, r.ContentHtml = name, &ownerID, &html
			r.GeminiFileName, r.GeminiFileUri, r.GeminiExpiresAt = &gemini, &uri, &expires
		})
		w.secrets = append(w.secrets, r.FilePath, gemini, uri)
		return r.ID
	}
	th.resource, th.freeResource = resource("cells.pdf"), resource("genes.pdf")
	if _, err := q.LinkWorkbenchResources(ctx, db.LinkWorkbenchResourcesParams{
		WorkbenchID: th.workbench, ResourceIds: []int64{th.resource}, WorkspaceID: workspaceID,
	}); err != nil {
		t.Fatal(err)
	}
	g, err := q.CreateGroup(ctx, db.CreateGroupParams{WorkspaceID: workspaceID, Name: "Week 1"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := q.AddResourceToGroup(ctx, db.AddResourceToGroupParams{GroupID: g.ID, ResourceID: th.resource}); err != nil {
		t.Fatal(err)
	}
	th.group = g.ID
	th.question = testutil.NewQuestion(t, pool, th.workbench, "true_false").ID
	th.choice = testutil.NewQuestion(t, pool, th.workbench, "multiple_choice").ID
	th.quiz = testutil.NewQuiz(t, pool, workspaceID, []int64{th.question, th.choice}, func(qz *db.Quiz) { qz.CreatedByID = &ownerID }).ID
	th.set = testutil.NewFlashcardSet(t, pool, workspaceID, func(s *db.FlashcardSet) { s.CreatedByID = &ownerID }).ID
	th.card = testutil.NewFlashcard(t, pool, th.set).ID
	testutil.NewFlashcard(t, pool, th.set)
	return th
}

// attempt makes the user's attempt at the quiz of th, as POST
// /quizzes/:id/attempts would save it: the true_false question right, the
// multiple_choice one skipped. It returns the attempt's id.
func attempt(t *testing.T, pool *pgxpool.Pool, th things, userID int64) int64 {
	t.Helper()
	a := testutil.NewAttempt(t, pool, th.quiz, userID, func(a *db.QuizAttempt) { a.Score, a.Total, a.Percentage = 1, 2, 50 })
	testutil.NewAttemptAnswer(t, pool, a.ID, th.question)
	testutil.NewAttemptAnswer(t, pool, a.ID, th.choice, func(aa *db.AttemptAnswer) {
		aa.Position, aa.Answer, aa.Answered, aa.IsCorrect = 2, "", false, false
	})
	return a.ID
}

// makeChat makes the user's chat in the workbench of th, with the user's
// question and the AI's answer. It returns the chat's id.
func makeChat(t *testing.T, pool *pgxpool.Pool, th things, userID int64) int64 {
	t.Helper()
	c := testutil.NewChat(t, pool, th.workbench, userID, func(c *db.Chat) { c.Title = "Cells" })
	testutil.NewMessage(t, pool, c.ID)
	testutil.NewMessage(t, pool, c.ID, func(m *db.Message) { m.Role, m.Content = "assistant", "The unit of life." })
	return c.ID
}

// inviteToken is the token in the link of an invite email.
func inviteToken(t *testing.T, m mail.Message) string {
	t.Helper()
	_, link, found := strings.Cut(m.Text, servertest.Origin+"/invites/accept?token=")
	if !found {
		t.Fatalf("the invite email has no link: %s", m.Text)
	}
	token, err := url.QueryUnescape(strings.Fields(link)[0])
	if err != nil {
		t.Fatal(err)
	}
	return token
}

// aiAnswer is the fake AI model's answer to the three AI routes: one
// true_false question of medium difficulty, as the generation and the
// regeneration of questions in the matrix ask for, and the 5 cards that its
// flashcard generation asks for. Each route reads the fields of its own
// answer, and JSON leaves out the others.
const aiAnswer = `{"questions":[{"type":"true_false","difficulty":"medium","text":"Is the cell the unit of life?",` +
	`"options":["True","False"],"correctAnswer":"True","explanation":"The notes say so."}],` +
	`"title":"Cells","description":"The parts of a cell.","cards":[` +
	`{"front":"Mitosis","back":"Cell division into two cells."},{"front":"Meiosis","back":"Cell division into four sex cells."},` +
	`{"front":"Osmosis","back":"Water moving through a membrane."},{"front":"Enzyme","back":"A protein that speeds up a reaction."},` +
	`{"front":"Ribosome","back":"The part of the cell that makes proteins."}]}`

// call is one request of the matrix: as the user of token, with the ids of
// one workspace (of).
type call struct {
	t     *testing.T
	srv   *servertest.Server
	w     world
	of    things
	token string
}

func (c call) do(method, path string, body any) testutil.Result {
	c.t.Helper()
	return testutil.Do(c.t, c.srv, method, path, c.token, body)
}

// matrixRoute is one row of the matrix: a protected route as
// router.Routes() names it, who may call it, what its 404 names, the status
// of a success, and how to call it.
type matrixRoute struct {
	name   string
	perm   perm
	thing  string // the 404 says "<thing> not found"
	status int
	send   func(c call) testutil.Result
}

// writes reports whether a success of the route changes rows.
func (r matrixRoute) writes() bool { return !strings.HasPrefix(r.name, "GET ") }

// matrix is every protected route. A route added later must be added here
// too: TestIsolationMatrix fails until it is.
var matrix = []matrixRoute{
	{"POST /api/v1/auth/logout", signedIn, "", http.StatusOK, func(c call) testutil.Result {
		return c.do(http.MethodPost, "/api/v1/auth/logout", nil)
	}},
	{"GET /api/v1/auth/me", signedIn, "", http.StatusOK, func(c call) testutil.Result {
		return c.do(http.MethodGet, "/api/v1/auth/me", nil)
	}},
	{"GET /api/v1/settings/profile", signedIn, "", http.StatusOK, func(c call) testutil.Result {
		return c.do(http.MethodGet, "/api/v1/settings/profile", nil)
	}},
	{"PATCH /api/v1/settings/profile", signedIn, "", http.StatusOK, func(c call) testutil.Result {
		return c.do(http.MethodPatch, "/api/v1/settings/profile", `{"name":"Ana"}`)
	}},
	{"POST /api/v1/workspaces", signedIn, "", http.StatusCreated, func(c call) testutil.Result {
		return c.do(http.MethodPost, "/api/v1/workspaces", `{"name":"Chemistry"}`)
	}},
	{"GET /api/v1/workspaces", signedIn, "", http.StatusOK, func(c call) testutil.Result {
		return c.do(http.MethodGet, "/api/v1/workspaces", nil)
	}},
	{"GET /api/v1/workspaces/:id/overview", view, "Workspace", http.StatusOK, func(c call) testutil.Result {
		return c.do(http.MethodGet, fmt.Sprintf("/api/v1/workspaces/%d/overview", c.of.workspace), nil)
	}},
	{"PATCH /api/v1/workspaces/:id", edit, "Workspace", http.StatusOK, func(c call) testutil.Result {
		return c.do(http.MethodPatch, fmt.Sprintf("/api/v1/workspaces/%d", c.of.workspace), `{"name":"Cells"}`)
	}},
	{"DELETE /api/v1/workspaces/:id", manage, "Workspace", http.StatusOK, func(c call) testutil.Result {
		return c.do(http.MethodDelete, fmt.Sprintf("/api/v1/workspaces/%d", c.of.workspace), nil)
	}},
	{"GET /api/v1/workspaces/:id/members", view, "Workspace", http.StatusOK, func(c call) testutil.Result {
		return c.do(http.MethodGet, fmt.Sprintf("/api/v1/workspaces/%d/members", c.of.workspace), nil)
	}},
	{"PATCH /api/v1/workspaces/:id/members/:memberId", manage, "Workspace", http.StatusOK, func(c call) testutil.Result {
		return c.do(http.MethodPatch, fmt.Sprintf("/api/v1/workspaces/%d/members/%d", c.of.workspace, c.of.member), `{"role":"editor"}`)
	}},
	{"DELETE /api/v1/workspaces/:id/members/:memberId", manage, "Workspace", http.StatusOK, func(c call) testutil.Result {
		return c.do(http.MethodDelete, fmt.Sprintf("/api/v1/workspaces/%d/members/%d", c.of.workspace, c.of.member), nil)
	}},
	{"DELETE /api/v1/workspaces/:id/members/me", view, "Workspace", http.StatusOK, func(c call) testutil.Result {
		return c.do(http.MethodDelete, fmt.Sprintf("/api/v1/workspaces/%d/members/me", c.of.workspace), nil)
	}},
	{"POST /api/v1/workspaces/:id/invites", manage, "Workspace", http.StatusCreated, func(c call) testutil.Result {
		return c.do(http.MethodPost, fmt.Sprintf("/api/v1/workspaces/%d/invites", c.of.workspace),
			invite.InviteRequest{Email: testutil.Email(), Role: workspace.RoleMember})
	}},
	{"POST /api/v1/invites/accept", signedIn, "", http.StatusOK, func(c call) testutil.Result {
		return c.do(http.MethodPost, "/api/v1/invites/accept", invite.AcceptRequest{Token: c.w.inviteToken})
	}},
	{"POST /api/v1/workbenches", edit, "Workspace", http.StatusCreated, func(c call) testutil.Result {
		return c.do(http.MethodPost, "/api/v1/workbenches", map[string]any{"workspaceId": c.of.workspace, "name": "Genetics"})
	}},
	{"GET /api/v1/workbenches", view, "Workspace", http.StatusOK, func(c call) testutil.Result {
		return c.do(http.MethodGet, fmt.Sprintf("/api/v1/workbenches?workspaceId=%d", c.of.workspace), nil)
	}},
	{"PATCH /api/v1/workbenches/:id", edit, "Workbench", http.StatusOK, func(c call) testutil.Result {
		return c.do(http.MethodPatch, fmt.Sprintf("/api/v1/workbenches/%d", c.of.workbench), `{"name":"Genetics"}`)
	}},
	{"DELETE /api/v1/workbenches/:id", edit, "Workbench", http.StatusOK, func(c call) testutil.Result {
		return c.do(http.MethodDelete, fmt.Sprintf("/api/v1/workbenches/%d", c.of.workbench), nil)
	}},
	{"GET /api/v1/workbenches/:id/resources", view, "Workbench", http.StatusOK, func(c call) testutil.Result {
		return c.do(http.MethodGet, fmt.Sprintf("/api/v1/workbenches/%d/resources", c.of.workbench), nil)
	}},
	{"PUT /api/v1/workbenches/:id/resources", edit, "Workbench", http.StatusOK, func(c call) testutil.Result {
		return c.do(http.MethodPut, fmt.Sprintf("/api/v1/workbenches/%d/resources", c.of.workbench),
			map[string][]int64{"resourceIds": {c.of.resource, c.of.freeResource}})
	}},
	{"POST /api/v1/resources/upload", edit, "Workspace", http.StatusCreated, func(c call) testutil.Result {
		return c.srv.Upload(c.t, c.token, c.of.workspace, "notes.txt", "Cells divide.")
	}},
	{"GET /api/v1/resources", view, "Workspace", http.StatusOK, func(c call) testutil.Result {
		return c.do(http.MethodGet, fmt.Sprintf("/api/v1/resources?workspaceId=%d", c.of.workspace), nil)
	}},
	{"GET /api/v1/resources/:id/content", view, "Resource", http.StatusOK, func(c call) testutil.Result {
		return c.do(http.MethodGet, fmt.Sprintf("/api/v1/resources/%d/content", c.of.resource), nil)
	}},
	{"DELETE /api/v1/resources/:id", edit, "Resource", http.StatusOK, func(c call) testutil.Result {
		return c.do(http.MethodDelete, fmt.Sprintf("/api/v1/resources/%d", c.of.resource), nil)
	}},
	{"POST /api/v1/resource-groups", edit, "Workspace", http.StatusCreated, func(c call) testutil.Result {
		return c.do(http.MethodPost, "/api/v1/resource-groups", map[string]any{"workspaceId": c.of.workspace, "name": "Week 2"})
	}},
	{"GET /api/v1/resource-groups", view, "Workspace", http.StatusOK, func(c call) testutil.Result {
		return c.do(http.MethodGet, fmt.Sprintf("/api/v1/resource-groups?workspaceId=%d", c.of.workspace), nil)
	}},
	{"PATCH /api/v1/resource-groups/:id", edit, "Resource group", http.StatusOK, func(c call) testutil.Result {
		return c.do(http.MethodPatch, fmt.Sprintf("/api/v1/resource-groups/%d", c.of.group), `{"name":"Week 3"}`)
	}},
	{"DELETE /api/v1/resource-groups/:id", edit, "Resource group", http.StatusOK, func(c call) testutil.Result {
		return c.do(http.MethodDelete, fmt.Sprintf("/api/v1/resource-groups/%d", c.of.group), nil)
	}},
	{"POST /api/v1/resource-groups/:id/resources/:resourceId", edit, "Resource group", http.StatusOK, func(c call) testutil.Result {
		return c.do(http.MethodPost, fmt.Sprintf("/api/v1/resource-groups/%d/resources/%d", c.of.group, c.of.freeResource), nil)
	}},
	{"DELETE /api/v1/resource-groups/:id/resources/:resourceId", edit, "Resource group", http.StatusOK, func(c call) testutil.Result {
		return c.do(http.MethodDelete, fmt.Sprintf("/api/v1/resource-groups/%d/resources/%d", c.of.group, c.of.resource), nil)
	}},
	{"POST /api/v1/questions", edit, "Workbench", http.StatusCreated, func(c call) testutil.Result {
		return c.do(http.MethodPost, "/api/v1/questions", map[string]any{
			"workbenchId": c.of.workbench, "count": 1, "types": []string{"true_false"}, "difficulty": "medium",
		})
	}},
	{"GET /api/v1/questions", view, "Workbench", http.StatusOK, func(c call) testutil.Result {
		return c.do(http.MethodGet, fmt.Sprintf("/api/v1/questions?workbenchId=%d", c.of.workbench), nil)
	}},
	{"GET /api/v1/questions/export/pdf", view, "Workbench", http.StatusOK, func(c call) testutil.Result {
		return c.do(http.MethodGet, fmt.Sprintf("/api/v1/questions/export/pdf?workbenchId=%d", c.of.workbench), nil)
	}},
	{"PATCH /api/v1/questions/:id", edit, "Question", http.StatusOK, func(c call) testutil.Result {
		return c.do(http.MethodPatch, fmt.Sprintf("/api/v1/questions/%d", c.of.question), `{"text":"Which process copies a cell?"}`)
	}},
	{"DELETE /api/v1/questions/:id", edit, "Question", http.StatusOK, func(c call) testutil.Result {
		return c.do(http.MethodDelete, fmt.Sprintf("/api/v1/questions/%d", c.of.question), nil)
	}},
	{"POST /api/v1/questions/:id/regenerate", edit, "Question", http.StatusOK, func(c call) testutil.Result {
		return c.do(http.MethodPost, fmt.Sprintf("/api/v1/questions/%d/regenerate", c.of.question), nil)
	}},
	{"POST /api/v1/quizzes", edit, "Workspace", http.StatusCreated, func(c call) testutil.Result {
		return c.do(http.MethodPost, "/api/v1/quizzes", map[string]any{
			"workspaceId": c.of.workspace, "title": "Week 2", "questionIds": []int64{c.of.question},
		})
	}},
	{"GET /api/v1/quizzes", view, "Workspace", http.StatusOK, func(c call) testutil.Result {
		return c.do(http.MethodGet, fmt.Sprintf("/api/v1/quizzes?workspaceId=%d", c.of.workspace), nil)
	}},
	{"GET /api/v1/quizzes/:id", view, "Quiz", http.StatusOK, func(c call) testutil.Result {
		return c.do(http.MethodGet, fmt.Sprintf("/api/v1/quizzes/%d", c.of.quiz), nil)
	}},
	{"DELETE /api/v1/quizzes/:id", edit, "Quiz", http.StatusOK, func(c call) testutil.Result {
		return c.do(http.MethodDelete, fmt.Sprintf("/api/v1/quizzes/%d", c.of.quiz), nil)
	}},
	{"POST /api/v1/quizzes/:id/attempts", view, "Quiz", http.StatusCreated, func(c call) testutil.Result {
		return c.do(http.MethodPost, fmt.Sprintf("/api/v1/quizzes/%d/attempts", c.of.quiz),
			map[string]any{"answers": []map[string]any{{"questionId": c.of.question, "answer": "True"}}})
	}},
	{"GET /api/v1/quizzes/:id/attempts", view, "Quiz", http.StatusOK, func(c call) testutil.Result {
		return c.do(http.MethodGet, fmt.Sprintf("/api/v1/quizzes/%d/attempts", c.of.quiz), nil)
	}},
	// The world's attempt is its member's: the member gets their own, the
	// owner and the editor may see anyone's.
	{"GET /api/v1/quizzes/:id/attempts/:attemptId", view, "Quiz", http.StatusOK, func(c call) testutil.Result {
		return c.do(http.MethodGet, fmt.Sprintf("/api/v1/quizzes/%d/attempts/%d", c.of.quiz, c.of.attempt), nil)
	}},
	{"POST /api/v1/flashcards/sets", edit, "Workspace", http.StatusCreated, func(c call) testutil.Result {
		return c.do(http.MethodPost, "/api/v1/flashcards/sets", map[string]any{
			"workspaceId": c.of.workspace, "workbenchId": c.of.workbench, "count": 5,
		})
	}},
	{"GET /api/v1/flashcards/sets", view, "Workspace", http.StatusOK, func(c call) testutil.Result {
		return c.do(http.MethodGet, fmt.Sprintf("/api/v1/flashcards/sets?workspaceId=%d", c.of.workspace), nil)
	}},
	{"GET /api/v1/flashcards/sets/:id", view, "Flashcard set", http.StatusOK, func(c call) testutil.Result {
		return c.do(http.MethodGet, fmt.Sprintf("/api/v1/flashcards/sets/%d", c.of.set), nil)
	}},
	{"PATCH /api/v1/flashcards/sets/:id", edit, "Flashcard set", http.StatusOK, func(c call) testutil.Result {
		return c.do(http.MethodPatch, fmt.Sprintf("/api/v1/flashcards/sets/%d", c.of.set), `{"title":"Cell parts, week 2"}`)
	}},
	{"DELETE /api/v1/flashcards/sets/:id", edit, "Flashcard set", http.StatusOK, func(c call) testutil.Result {
		return c.do(http.MethodDelete, fmt.Sprintf("/api/v1/flashcards/sets/%d", c.of.set), nil)
	}},
	{"POST /api/v1/flashcards/sets/:id/cards", edit, "Flashcard set", http.StatusCreated, func(c call) testutil.Result {
		return c.do(http.MethodPost, fmt.Sprintf("/api/v1/flashcards/sets/%d/cards", c.of.set),
			`{"front":"What do ribosomes make?","back":"Proteins"}`)
	}},
	{"PATCH /api/v1/flashcards/cards/:id", edit, "Flashcard", http.StatusOK, func(c call) testutil.Result {
		return c.do(http.MethodPatch, fmt.Sprintf("/api/v1/flashcards/cards/%d", c.of.card), `{"front":"What holds the DNA?","position":1}`)
	}},
	{"DELETE /api/v1/flashcards/cards/:id", edit, "Flashcard", http.StatusOK, func(c call) testutil.Result {
		return c.do(http.MethodDelete, fmt.Sprintf("/api/v1/flashcards/cards/%d", c.of.card), nil)
	}},
	{"POST /api/v1/chat", view, "Workbench", http.StatusCreated, func(c call) testutil.Result {
		return c.do(http.MethodPost, "/api/v1/chat", map[string]any{"workbenchId": c.of.workbench, "title": "Mitosis"})
	}},
	{"GET /api/v1/chat", view, "Workbench", http.StatusOK, func(c call) testutil.Result {
		return c.do(http.MethodGet, fmt.Sprintf("/api/v1/chat?workbenchId=%d", c.of.workbench), nil)
	}},
	// The world's chats are its members': W1's is its member's, W2's is
	// W2's member's, who is none of roles. So the owners and the editor get
	// 404 for a chat of their own workspace.
	{"GET /api/v1/chat/:id", own, "Chat", http.StatusOK, func(c call) testutil.Result {
		return c.do(http.MethodGet, fmt.Sprintf("/api/v1/chat/%d", c.of.chat), nil)
	}},
	{"DELETE /api/v1/chat/:id", own, "Chat", http.StatusOK, func(c call) testutil.Result {
		return c.do(http.MethodDelete, fmt.Sprintf("/api/v1/chat/%d", c.of.chat), nil)
	}},
	{"POST /api/v1/chat/ws-ticket", signedIn, "", http.StatusCreated, func(c call) testutil.Result {
		return c.do(http.MethodPost, "/api/v1/chat/ws-ticket", nil)
	}},
}

// roleIn is the role that the user named who has in W1 (inW1) or in W2;
// "" when they are not in that workspace.
func roleIn(who string, inW1 bool) string {
	switch {
	case inW1 && (who == "owner" || who == "editor" || who == "member"):
		return who
	case !inW1 && who == "owner2":
		return "owner"
	}
	return ""
}

// outcome is what a call must get: its status, and for an error, its
// message.
type outcome struct {
	status  int
	message string
}

// want is what the user named who must get from r, with the ids of W1
// (inW1) or of W2.
func want(r matrixRoute, who string, inW1 bool) outcome {
	if r.name == "POST /api/v1/invites/accept" {
		if who == "outsider" { // the invite was sent to them
			return outcome{status: r.status}
		}
		return outcome{http.StatusForbidden, "This invite was sent to a different email address"}
	}
	if r.perm == signedIn {
		return outcome{status: r.status}
	}
	if r.perm == own {
		// Of the rows the routes with own name, only W1's are one of
		// roles' own: the member's (see makeChat in newWorld).
		if who == "member" && inW1 {
			return outcome{status: r.status}
		}
		return outcome{http.StatusNotFound, r.thing + " not found"}
	}
	role := roleIn(who, inW1)
	switch {
	case role == "":
		return outcome{http.StatusNotFound, r.thing + " not found"}
	case !may[role][r.perm]:
		return outcome{http.StatusForbidden, "You don't have permission to do this"}
	case role == "owner" && r.name == "DELETE /api/v1/workspaces/:id/members/me":
		return outcome{http.StatusBadRequest, "The owner cannot leave. Delete the workspace instead."}
	}
	return outcome{status: r.status}
}

// answer is the body of one answer that the matrix got, and the values that
// the world it ran in must keep to itself.
type answer struct {
	label   string
	body    []byte
	secrets []string
}

// check sends r as the user named who, with the ids of W1 or W2, and reports
// an answer that is not want.
func check(t *testing.T, srv *servertest.Server, r matrixRoute, w world, who string, inW1 bool, want outcome) answer {
	t.Helper()
	label := fmt.Sprintf("%s as %s with the ids of %s", r.name, who, map[bool]string{true: "W1", false: "W2"}[inW1])
	res := r.send(call{t: t, srv: srv, w: w, of: w.of(inW1), token: srv.Token(t, w.users[who].ID)})
	if res.Status != want.status || (want.message != "" && (res.Message != want.message || res.Success)) {
		t.Errorf("%s: %v; want %d %s", label, res, want.status, want.message)
	}
	return answer{label, res.Body, w.secrets}
}

// snapshotQueries read what the world's two workspaces ($1) hold.
var snapshotQueries = []string{
	"SELECT id, name, owner_id, updated_at FROM workspaces WHERE id = ANY($1) ORDER BY id",
	"SELECT id, workspace_id, user_id, role FROM workspace_members WHERE workspace_id = ANY($1) ORDER BY id",
	"SELECT id, workspace_id, email, role, status, token_hash FROM workspace_invites WHERE workspace_id = ANY($1) ORDER BY id",
	"SELECT id, workspace_id, name, updated_at FROM workbenches WHERE workspace_id = ANY($1) ORDER BY id",
	`SELECT l.workbench_id, l.resource_id FROM workbench_resources l JOIN workbenches wb ON wb.id = l.workbench_id
		WHERE wb.workspace_id = ANY($1) ORDER BY 1, 2`,
	"SELECT id, workspace_id, original_name, extraction_status FROM resources WHERE workspace_id = ANY($1) ORDER BY id",
	"SELECT id, workspace_id, name, updated_at FROM resource_groups WHERE workspace_id = ANY($1) ORDER BY id",
	`SELECT i.group_id, i.resource_id FROM resource_group_items i JOIN resource_groups g ON g.id = i.group_id
		WHERE g.workspace_id = ANY($1) ORDER BY 1, 2`,
	`SELECT q.id, q.workbench_id, q.type, q.text, q.correct_answer, q.updated_at FROM questions q
		JOIN workbenches wb ON wb.id = q.workbench_id WHERE wb.workspace_id = ANY($1) ORDER BY q.id`,
	"SELECT id, workspace_id, title, created_by_id FROM quizzes WHERE workspace_id = ANY($1) ORDER BY id",
	`SELECT qq.quiz_id, qq.question_id, qq.position FROM quiz_questions qq JOIN quizzes qz ON qz.id = qq.quiz_id
		WHERE qz.workspace_id = ANY($1) ORDER BY 1, 2`,
	`SELECT a.id, a.quiz_id, a.user_id, a.score, a.total, a.percentage FROM quiz_attempts a JOIN quizzes qz ON qz.id = a.quiz_id
		WHERE qz.workspace_id = ANY($1) ORDER BY a.id`,
	`SELECT aa.id, aa.attempt_id, aa.question_id, aa.answer, aa.is_correct, aa.answered, aa.position, aa.question_type,
		aa.question_text, aa.question_options, aa.correct_answer, aa.explanation FROM attempt_answers aa
		JOIN quiz_attempts a ON a.id = aa.attempt_id JOIN quizzes qz ON qz.id = a.quiz_id
		WHERE qz.workspace_id = ANY($1) ORDER BY aa.id`,
	"SELECT id, workspace_id, title, description, created_by_id, updated_at FROM flashcard_sets WHERE workspace_id = ANY($1) ORDER BY id",
	`SELECT f.id, f.set_id, f.front, f.back, f.position, f.updated_at FROM flashcards f
		JOIN flashcard_sets fs ON fs.id = f.set_id WHERE fs.workspace_id = ANY($1) ORDER BY f.id`,
	`SELECT c.id, c.workbench_id, c.user_id, c.title, c.updated_at FROM chats c
		JOIN workbenches wb ON wb.id = c.workbench_id WHERE wb.workspace_id = ANY($1) ORDER BY c.id`,
	`SELECT m.id, m.chat_id, m.role, m.content FROM messages m JOIN chats c ON c.id = m.chat_id
		JOIN workbenches wb ON wb.id = c.workbench_id WHERE wb.workspace_id = ANY($1) ORDER BY m.id`,
}

// snapshot is what the world's two workspaces hold, as text: their rows,
// and their files in the storage.
func snapshot(t *testing.T, srv *servertest.Server, w world) string {
	t.Helper()
	ids := []int64{w.w1.workspace, w.w2.workspace}
	var b strings.Builder
	for _, sql := range snapshotQueries {
		rows, err := srv.Pool.Query(context.Background(), sql, ids)
		if err != nil {
			t.Fatal(err)
		}
		for rows.Next() {
			values, err := rows.Values()
			if err != nil {
				t.Fatal(err)
			}
			fmt.Fprintln(&b, values...)
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		fmt.Fprintln(&b, "--")
	}
	for _, id := range ids {
		files, err := os.ReadDir(filepath.Join(srv.Files.Root(), strconv.FormatInt(id, 10)))
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			t.Fatal(err)
		}
		for _, f := range files {
			fmt.Fprintln(&b, "file", id, f.Name())
		}
	}
	return b.String()
}

// secretKeys are the names of columns that no answer may hold, as the API
// would name them and as the database does.
var secretKeys = []string{
	"passwordHash", "password_hash", "refreshTokenHash", "refresh_token_hash",
	"filePath", "file_path", "geminiFileUri", "gemini_file_uri",
	"geminiFileName", "gemini_file_name", "tokenHash", "token_hash",
}

func TestIsolationMatrix(t *testing.T) {
	srv := servertest.New(t, servertest.Options{})
	srv.AI.Text = aiAnswer
	shared := newWorld(t, srv)
	before := snapshot(t, srv, shared)
	var answers []answer // every answer, for the last check

	// The safety net: a protected route that the matrix does not test fails
	// here, so that each route of the days to come joins the matrix.
	t.Run("every protected route is in the matrix", func(t *testing.T) {
		public := map[string]bool{
			"GET /health":                       true,
			"POST /api/v1/auth/register":        true,
			"POST /api/v1/auth/login":           true,
			"POST /api/v1/auth/refresh":         true,
			"POST /api/v1/auth/google":          true,
			"POST /api/v1/auth/forgot-password": true,
			"POST /api/v1/auth/reset-password":  true,
			// The contact form: anyone may write, and it reads no workspace.
			"POST /api/v1/contact": true,
			// Swagger UI and its docs (only with SWAGGER_ENABLED): they read
			// no row at all.
			"GET /swagger/*any": true,
		}
		// The WebSocket: its sign-in is a ticket or an Authorization header,
		// which it checks after the upgrade, closing with 4401, never a 401.
		// So the matrix cannot send it: internal/ws and socket_test.go test
		// it, as five users too.
		socket := map[string]bool{"GET /chat": true}
		inMatrix := map[string]bool{}
		for _, r := range matrix {
			if inMatrix[r.name] {
				t.Errorf("%s is in the matrix twice", r.name)
			}
			inMatrix[r.name] = true
		}
		routes := map[string]bool{}
		for _, r := range srv.Router.Routes() {
			name := r.Method + " " + r.Path
			routes[name] = true
			if (public[name] || socket[name]) && inMatrix[name] {
				t.Errorf("%s is public or the WebSocket, and in the matrix too", name)
			}
			if !public[name] && !socket[name] && !inMatrix[name] {
				t.Errorf("%s is a protected route that the isolation matrix does not test: add it to the matrix", name)
			}
		}
		for name := range inMatrix {
			if !routes[name] {
				t.Errorf("the matrix tests %s, which is not a route", name)
			}
		}
		for name := range public {
			if !routes[name] {
				t.Errorf("%s is listed as public, but is not a route", name)
			}
		}
		for name := range socket {
			if !routes[name] {
				t.Errorf("%s is listed as the WebSocket, but is not a route", name)
			}
		}
	})

	// Every protected route refuses a request without a valid access token,
	// before it reads anything.
	t.Run("without a valid access token", func(t *testing.T) {
		owner := shared.users["owner"].ID
		expired, err := auth.NewTokenManager(&config.Config{
			JWTAccessSecret: srv.Config.JWTAccessSecret, JWTRefreshSecret: srv.Config.JWTRefreshSecret,
			JWTAccessTTL: -time.Hour, JWTRefreshTTL: time.Hour,
		}).Issue(owner)
		if err != nil {
			t.Fatal(err)
		}
		fresh, err := srv.Tokens.Issue(owner)
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range matrix {
			for _, tt := range []struct{ label, token, message string }{
				{"no token", "", "Missing or invalid Authorization header"},
				{"an expired access token", expired.AccessToken, "Invalid or expired token"},
				{"a refresh token", fresh.RefreshToken, "Invalid or expired token"},
			} {
				res := r.send(call{t: t, srv: srv, w: shared, of: shared.w1, token: tt.token})
				if res.Status != http.StatusUnauthorized || res.Message != tt.message {
					t.Errorf("%s with %s: %v; want 401 %s", r.name, tt.label, res, tt.message)
				}
			}
		}
	})

	t.Run("the matrix", func(t *testing.T) {
		for _, r := range matrix {
			for _, inW1 := range []bool{true, false} {
				if r.perm == signedIn && !inW1 {
					continue // the route names no workspace
				}
				for _, who := range roles {
					want := want(r, who, inW1)
					if want.status < 300 && r.writes() {
						t.Run(fmt.Sprintf("%s as %s in %v", r.name, who, map[bool]string{true: "W1", false: "W2"}[inW1]), func(t *testing.T) {
							answers = append(answers, check(t, srv, r, newWorld(t, srv), who, inW1, want))
						})
						continue
					}
					answers = append(answers, check(t, srv, r, shared, who, inW1, want))
				}
			}
		}
	})

	// A request that mixes the ids of two workspaces is refused, and changes
	// nothing.
	t.Run("mixed ids", func(t *testing.T) {
		owner := srv.Token(t, shared.users["owner"].ID)
		w1, w2 := shared.w1, shared.w2
		for _, tt := range []struct {
			label, method, path string
			body                any
			want                outcome
		}{
			{"W1's workbench with W2's resource", http.MethodPut, fmt.Sprintf("/api/v1/workbenches/%d/resources", w1.workbench),
				map[string][]int64{"resourceIds": {w1.freeResource, w2.resource}},
				outcome{http.StatusBadRequest, "Some resources do not exist in this workspace"}},
			{"W1's group with W2's resource", http.MethodPost, fmt.Sprintf("/api/v1/resource-groups/%d/resources/%d", w1.group, w2.resource),
				nil, outcome{http.StatusNotFound, "Resource not found"}},
			{"W1's group without W2's resource", http.MethodDelete, fmt.Sprintf("/api/v1/resource-groups/%d/resources/%d", w1.group, w2.resource),
				nil, outcome{http.StatusOK, ""}}, // a resource that is not in the group is fine, and changes nothing
			{"W1's workspace with W2's member, a new role", http.MethodPatch, fmt.Sprintf("/api/v1/workspaces/%d/members/%d", w1.workspace, w2.member),
				`{"role":"editor"}`, outcome{http.StatusNotFound, "Member not found"}},
			{"W1's workspace with W2's member, removed", http.MethodDelete, fmt.Sprintf("/api/v1/workspaces/%d/members/%d", w1.workspace, w2.member),
				nil, outcome{http.StatusNotFound, "Member not found"}},
			{"W1's quiz with W2's question", http.MethodPost, "/api/v1/quizzes",
				map[string]any{"workspaceId": w1.workspace, "title": "Mixed", "questionIds": []int64{w1.question, w2.question}},
				outcome{http.StatusBadRequest, "Some questions do not exist in this workspace"}},
			{"W1's quiz with W2's attempt", http.MethodGet, fmt.Sprintf("/api/v1/quizzes/%d/attempts/%d", w1.quiz, w2.attempt),
				nil, outcome{http.StatusNotFound, "Attempt not found"}},
			{"W1's quiz, an answer to W2's question", http.MethodPost, fmt.Sprintf("/api/v1/quizzes/%d/attempts", w1.quiz),
				map[string]any{"answers": []map[string]any{{"questionId": w2.question, "answer": "True"}}},
				outcome{http.StatusBadRequest, "Answer for a question that is not in this quiz"}},
			{"W1's flashcards from W2's workbench", http.MethodPost, "/api/v1/flashcards/sets",
				map[string]any{"workspaceId": w1.workspace, "workbenchId": w2.workbench, "count": 5},
				outcome{http.StatusNotFound, "Workbench not found"}},
			{"W1's flashcards from W1's resource and W2's", http.MethodPost, "/api/v1/flashcards/sets",
				map[string]any{"workspaceId": w1.workspace, "resourceIds": []int64{w1.freeResource, w2.resource}, "count": 5},
				outcome{http.StatusBadRequest, "Some resources do not exist in this workspace"}},
		} {
			res := testutil.Do(t, srv, tt.method, tt.path, owner, tt.body)
			if res.Status != tt.want.status || res.Message != tt.want.message {
				t.Errorf("%s: %v; want %d %s", tt.label, res, tt.want.status, tt.want.message)
			}
			answers = append(answers, answer{tt.label, res.Body, shared.secrets})
		}
	})

	// The lists hold the rows of the workspace they name, and only those;
	// GET /workspaces holds the user's own workspaces only.
	t.Run("lists", func(t *testing.T) {
		get := func(who, path string) testutil.Result {
			t.Helper()
			res := testutil.MustOK(t, testutil.Do(t, srv, http.MethodGet, path, srv.Token(t, shared.users[who].ID), nil))
			answers = append(answers, answer{"GET " + path + " as " + who, res.Body, shared.secrets})
			return res
		}
		for who, want := range map[string][]int64{
			"owner": {shared.w1.workspace}, "editor": {shared.w1.workspace}, "member": {shared.w1.workspace},
			"owner2": {shared.w2.workspace}, "outsider": nil,
		} {
			var ids []int64
			for _, ws := range testutil.Data[[]workspace.WorkspaceResponse](t, get(who, "/api/v1/workspaces")) {
				ids = append(ids, ws.ID)
			}
			if !slices.Equal(ids, want) {
				t.Errorf("GET /workspaces as %s: %v, want %v", who, ids, want)
			}
		}
		for who, th := range map[string]things{"owner": shared.w1, "member": shared.w1, "owner2": shared.w2} {
			var workbenches, resources, groups, questions, quizzes []int64
			for _, wb := range testutil.Data[[]workbench.WorkbenchResponse](t, get(who, fmt.Sprintf("/api/v1/workbenches?workspaceId=%d", th.workspace))) {
				workbenches = append(workbenches, wb.ID)
				if wb.WorkspaceID != th.workspace {
					t.Errorf("%s lists workbench %d of workspace %d, want only workspace %d's", who, wb.ID, wb.WorkspaceID, th.workspace)
				}
			}
			for _, r := range testutil.Data[[]resource.ResourceResponse](t, get(who, fmt.Sprintf("/api/v1/resources?workspaceId=%d", th.workspace))) {
				resources = append(resources, r.ID)
				if r.WorkspaceID != th.workspace {
					t.Errorf("%s lists resource %d of workspace %d, want only workspace %d's", who, r.ID, r.WorkspaceID, th.workspace)
				}
			}
			for _, g := range testutil.Data[[]resourcegroup.GroupResponse](t, get(who, fmt.Sprintf("/api/v1/resource-groups?workspaceId=%d", th.workspace))) {
				groups = append(groups, g.ID)
				if g.WorkspaceID != th.workspace {
					t.Errorf("%s lists group %d of workspace %d, want only workspace %d's", who, g.ID, g.WorkspaceID, th.workspace)
				}
			}
			for _, q := range testutil.Data[[]question.QuestionResponse](t, get(who, fmt.Sprintf("/api/v1/questions?workbenchId=%d", th.workbench))) {
				questions = append(questions, q.ID)
				if q.WorkbenchID != th.workbench {
					t.Errorf("%s lists question %d of workbench %d, want only workbench %d's", who, q.ID, q.WorkbenchID, th.workbench)
				}
			}
			for _, qz := range testutil.Data[[]quiz.QuizSummary](t, get(who, fmt.Sprintf("/api/v1/quizzes?workspaceId=%d", th.workspace))) {
				quizzes = append(quizzes, qz.ID)
				if qz.WorkspaceID != th.workspace {
					t.Errorf("%s lists quiz %d of workspace %d, want only workspace %d's", who, qz.ID, qz.WorkspaceID, th.workspace)
				}
			}
			var sets []int64
			for _, s := range testutil.Data[[]flashcard.SetResponse](t, get(who, fmt.Sprintf("/api/v1/flashcards/sets?workspaceId=%d", th.workspace))) {
				sets = append(sets, s.ID)
				if s.WorkspaceID != th.workspace || s.CardCount != 2 {
					t.Errorf("%s lists set %d of workspace %d with %d cards, want only workspace %d's, with 2 cards",
						who, s.ID, s.WorkspaceID, s.CardCount, th.workspace)
				}
			}
			if !slices.Equal(sets, []int64{th.set}) {
				t.Errorf("%s lists the flashcard sets %v, want only %d", who, sets, th.set)
			}
			// The world's attempt is its member's: the member lists it as
			// their own, an owner lists it with all=true, and nobody lists
			// another workspace's.
			attemptsPath := fmt.Sprintf("/api/v1/quizzes/%d/attempts", th.quiz)
			if who != "member" {
				attemptsPath += "?all=true"
			}
			var attempts []int64
			for _, a := range testutil.Data[[]quiz.AttemptSummary](t, get(who, attemptsPath)) {
				attempts = append(attempts, a.ID)
			}
			if !slices.Equal(attempts, []int64{th.attempt}) {
				t.Errorf("%s lists the attempts %v at quiz %d, want only %d", who, attempts, th.quiz, th.attempt)
			}
			// A chat is its user's alone: the member lists their own, and
			// an owner lists none, though each workbench has a chat.
			var chats, wantChats []int64
			for _, ch := range testutil.Data[[]chat.ChatResponse](t, get(who, fmt.Sprintf("/api/v1/chat?workbenchId=%d", th.workbench))) {
				chats = append(chats, ch.ID)
				if ch.WorkbenchID != th.workbench || ch.MessageCount != 2 {
					t.Errorf("%s lists chat %d of workbench %d with %d messages, want workbench %d's, with 2",
						who, ch.ID, ch.WorkbenchID, ch.MessageCount, th.workbench)
				}
			}
			if who == "member" {
				wantChats = []int64{th.chat}
			}
			if !slices.Equal(chats, wantChats) {
				t.Errorf("%s lists the chats %v of workbench %d, want %v", who, chats, th.workbench, wantChats)
			}
			// The counts of the world, so that an empty list cannot pass.
			slices.Sort(resources)
			if !slices.Equal(workbenches, []int64{th.workbench}) || !slices.Equal(resources, []int64{th.resource, th.freeResource}) ||
				!slices.Equal(groups, []int64{th.group}) || len(questions) != 2 || !slices.Contains(questions, th.question) ||
				!slices.Equal(quizzes, []int64{th.quiz}) {
				t.Errorf("the lists of %s: workbenches %v, resources %v, groups %v, questions %v, quizzes %v; want the world's",
					who, workbenches, resources, groups, questions, quizzes)
			}
		}
	})

	// Nothing that was refused, or only read, changed the shared world: not
	// a row of its workspaces, and not a file.
	t.Run("the refused requests changed nothing", func(t *testing.T) {
		if after := snapshot(t, srv, shared); after != before {
			t.Errorf("the shared world changed.\nbefore:\n%s\nafter:\n%s", before, after)
		}
	})

	// No answer of all of the above holds a secret column, by its name or by
	// its value: password and token hashes, storage paths, Gemini copies,
	// and the invite's token, which only its email may hold.
	t.Run("no answer holds a secret", func(t *testing.T) {
		if len(answers) < 300 {
			t.Fatalf("only %d answers to look at", len(answers))
		}
		for _, a := range answers {
			for _, key := range secretKeys {
				if strings.Contains(string(a.body), `"`+key+`"`) {
					t.Errorf("%s: the answer holds the key %q: %.300s", a.label, key, a.body)
				}
			}
			for _, secret := range a.secrets {
				if strings.Contains(string(a.body), secret) {
					t.Errorf("%s: the answer holds the secret %q: %.300s", a.label, secret, a.body)
				}
			}
		}
	})

	// A student who answers a quiz must not see its answers: GET
	// /quizzes/:id without withAnswers holds no correctAnswer and no
	// explanation, for anyone, and nor do POST /quizzes (which answers as that
	// GET does) and the list. (An attempt shows them: after the attempt, that
	// is its point.)
	t.Run("a quiz hides its answers", func(t *testing.T) {
		checked := 0
		for _, a := range answers {
			if !strings.HasPrefix(a.label, "GET /api/v1/quizzes/:id as ") && !strings.HasPrefix(a.label, "POST /api/v1/quizzes as ") &&
				!strings.HasPrefix(a.label, "GET /api/v1/quizzes as ") {
				continue
			}
			checked++
			for _, key := range []string{`"correctAnswer"`, `"explanation"`} {
				if strings.Contains(string(a.body), key) {
					t.Errorf("%s: the answer holds %s: %.300s", a.label, key, a.body)
				}
			}
		}
		// 3 routes, each sent by 5 users with the ids of both workspaces.
		if checked != 30 {
			t.Errorf("%d answers of the 3 quiz routes to look at, want 30", checked)
		}
	})
}
