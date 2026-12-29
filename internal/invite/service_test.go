package invite

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/aytan04/studya/internal/db"
	"github.com/aytan04/studya/internal/mail"
	"github.com/aytan04/studya/internal/observability/sentrytest"
	"github.com/aytan04/studya/internal/response"
	"github.com/aytan04/studya/internal/user"
	"github.com/aytan04/studya/internal/workspace"
)

// fakeTime is the fake clock's time. It is not in UTC, so the tests see
// whether times go out in UTC: 05:00Z.
var fakeTime = time.Date(2026, 12, 1, 9, 0, 0, 0, time.FixedZone("UTC+4", 4*60*60))

// The fake's workspace and users. The ids are far apart, so a service that
// mixed a user id up with the workspace id would find nothing.
const (
	workspaceID int64 = 100

	owner    int64 = 1 // owns workspaceID
	editor   int64 = 2 // an editor in workspaceID
	member   int64 = 3 // a member in workspaceID
	outsider int64 = 4 // has an account, and is in no workspace
)

// testFrontendURL is where the links in the test emails point.
const testFrontendURL = "https://studya.test"

// membership is a user in a workspace: how the fake keys its roles.
type membership struct{ workspaceID, userID int64 }

// fakeRepository keeps users, roles and invites in memory, and answers like
// the real repository: with the same sentinel errors, and refusing what the
// SQL refuses. A method named in fail returns that error instead.
type fakeRepository struct {
	users   map[int64]db.User
	roles   map[membership]workspace.Role
	names   map[int64]string     // workspace names, by id
	invites []db.WorkspaceInvite // in the order they were made; the id is the place + 1
	fail    map[string]error
}

var _ Repository = (*fakeRepository)(nil)

// newFakeRepository holds workspaceID, "Biology", with owner, editor and member
// in it, and outsider, who has an account and is in no workspace. Each user's
// email is their name in lower case, at example.com.
func newFakeRepository() *fakeRepository {
	f := &fakeRepository{
		users: map[int64]db.User{},
		roles: map[membership]workspace.Role{
			{workspaceID, owner}:  workspace.RoleOwner,
			{workspaceID, editor}: workspace.RoleEditor,
			{workspaceID, member}: workspace.RoleMember,
		},
		names: map[int64]string{workspaceID: "Biology"},
	}
	for id, name := range map[int64]string{owner: "Owner", editor: "Editor", member: "Member", outsider: "Outsider"} {
		f.users[id] = db.User{ID: id, Name: name, Email: strings.ToLower(name) + "@example.com"}
	}
	return f
}

// addUser makes an account with email, as signing up does, and returns its id.
func (f *fakeRepository) addUser(email string) int64 {
	id := int64(10 + len(f.users))
	f.users[id] = db.User{ID: id, Name: "New user", Email: email}
	return id
}

// pending returns the place in f.invites of the email's pending invite to the
// workspace, or -1. Like the unique index, it ignores letter case.
func (f *fakeRepository) pending(workspaceID int64, email string) int {
	for i, inv := range f.invites {
		if inv.WorkspaceID == workspaceID && inv.Status == "pending" && strings.EqualFold(inv.Email, email) {
			return i
		}
	}
	return -1
}

func (f *fakeRepository) GetMembership(_ context.Context, workspaceID, userID int64) (workspace.Role, error) {
	if err := f.fail["GetMembership"]; err != nil {
		return "", err
	}
	role, ok := f.roles[membership{workspaceID, userID}]
	if !ok {
		return "", workspace.ErrNotMember
	}
	return role, nil
}

func (f *fakeRepository) GetWorkspaceName(_ context.Context, workspaceID int64) (string, error) {
	if err := f.fail["GetWorkspaceName"]; err != nil {
		return "", err
	}
	name, ok := f.names[workspaceID]
	if !ok {
		return "", workspace.ErrNotFound
	}
	return name, nil
}

// GetUserByEmail ignores letter case, as the query does.
func (f *fakeRepository) GetUserByEmail(_ context.Context, email string) (db.User, error) {
	if err := f.fail["GetUserByEmail"]; err != nil {
		return db.User{}, err
	}
	for _, u := range f.users {
		if strings.EqualFold(u.Email, email) {
			return u, nil
		}
	}
	return db.User{}, user.ErrNotFound
}

func (f *fakeRepository) GetUserByID(_ context.Context, userID int64) (db.User, error) {
	if err := f.fail["GetUserByID"]; err != nil {
		return db.User{}, err
	}
	u, ok := f.users[userID]
	if !ok {
		return db.User{}, user.ErrNotFound
	}
	return u, nil
}

// AddMember does the three writes of the real one: the member, the pending
// invite revoked, and the accepted invite.
func (f *fakeRepository) AddMember(_ context.Context, m NewMember) error {
	if err := f.fail["AddMember"]; err != nil {
		return err
	}
	key := membership{m.WorkspaceID, m.UserID}
	if _, ok := f.roles[key]; ok {
		return ErrAlreadyMember
	}
	f.roles[key] = m.Role
	if i := f.pending(m.WorkspaceID, m.Email); i >= 0 {
		f.invites[i].Status = "revoked"
	}
	acceptedBy, acceptedAt := m.UserID, fakeTime
	f.invites = append(f.invites, db.WorkspaceInvite{
		ID: int64(len(f.invites) + 1), WorkspaceID: m.WorkspaceID, Email: m.Email, Role: string(m.Role),
		InvitedByID: m.InvitedByID, Status: "accepted", CreatedAt: fakeTime, AcceptedByID: &acceptedBy, AcceptedAt: &acceptedAt,
	})
	return nil
}

// SavePendingInvite gives the email's pending invite the new token, expiry and
// role, or makes one, as the upsert does.
func (f *fakeRepository) SavePendingInvite(_ context.Context, p db.UpsertPendingInviteParams) (db.WorkspaceInvite, error) {
	if err := f.fail["SavePendingInvite"]; err != nil {
		return db.WorkspaceInvite{}, err
	}
	hash, expiresAt := p.TokenHash, p.ExpiresAt
	if i := f.pending(p.WorkspaceID, p.Email); i >= 0 {
		f.invites[i].Role, f.invites[i].TokenHash, f.invites[i].ExpiresAt = p.Role, &hash, &expiresAt
		return f.invites[i], nil
	}
	inv := db.WorkspaceInvite{
		ID: int64(len(f.invites) + 1), WorkspaceID: p.WorkspaceID, Email: p.Email, Role: p.Role,
		InvitedByID: p.InvitedByID, Status: "pending", CreatedAt: fakeTime, TokenHash: &hash, ExpiresAt: &expiresAt,
	}
	f.invites = append(f.invites, inv)
	return inv, nil
}

// AcceptInvite calls check as the real one does, and refuses an invite that is
// not pending, as the SQL does.
func (f *fakeRepository) AcceptInvite(_ context.Context, tokenHash string, userID int64, check func(db.WorkspaceInvite) error) (db.WorkspaceInvite, workspace.Role, error) {
	if err := f.fail["AcceptInvite"]; err != nil {
		return db.WorkspaceInvite{}, "", err
	}
	for i, inv := range f.invites {
		if inv.TokenHash == nil || *inv.TokenHash != tokenHash {
			continue
		}
		if err := check(inv); err != nil {
			return db.WorkspaceInvite{}, "", err
		}
		if inv.Status != "pending" {
			return db.WorkspaceInvite{}, "", ErrInviteNotPending
		}
		key := membership{inv.WorkspaceID, userID}
		if _, ok := f.roles[key]; !ok {
			f.roles[key] = workspace.Role(inv.Role)
		}
		acceptedBy, acceptedAt := userID, fakeTime
		f.invites[i].Status, f.invites[i].AcceptedByID, f.invites[i].AcceptedAt = "accepted", &acceptedBy, &acceptedAt
		return inv, f.roles[key], nil
	}
	return db.WorkspaceInvite{}, "", ErrInviteNotFound
}

// fakeMailer is a mail.Sender that keeps every email it is asked to send, then
// returns err. ctxErrs holds ctx.Err() of each Send: nil while the ctx is live.
type fakeMailer struct {
	sent    []mail.Message
	ctxErrs []error
	err     error
	panic   any // when set, Send panics with it
}

func (f *fakeMailer) Send(ctx context.Context, m mail.Message) error {
	if f.panic != nil {
		panic(f.panic)
	}
	f.sent = append(f.sent, m)
	f.ctxErrs = append(f.ctxErrs, ctx.Err())
	return f.err
}

// serviceTest is a Service on a fakeRepository, with emails in a fakeMailer,
// logs in a buffer and the clock at fakeTime. Background work runs at once,
// before the call that starts it returns.
type serviceTest struct {
	svc    *Service
	repo   *fakeRepository
	mailer *fakeMailer
	logs   *bytes.Buffer
}

func newServiceTest() *serviceTest {
	st := &serviceTest{repo: newFakeRepository(), mailer: &fakeMailer{}, logs: &bytes.Buffer{}}
	logger := slog.New(slog.NewTextHandler(st.logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	st.svc = NewService(st.repo, st.mailer, testFrontendURL+"/", logger) // NewService drops the slash
	st.svc.now = func() time.Time { return fakeTime }
	st.svc.runAsync = func(work func()) { work() }
	return st
}

// invite has the owner invite email as role, and returns the token from the
// link in the email.
func (st *serviceTest) invite(t *testing.T, email string, role workspace.Role) string {
	t.Helper()
	if _, err := st.svc.Invite(context.Background(), owner, workspaceID, email, role); err != nil {
		t.Fatalf("Invite(%s): %v", email, err)
	}
	return tokenIn(t, st.mailer.sent[len(st.mailer.sent)-1])
}

// tokenIn returns the token of the link in an invite email. The text version
// has the link on a line of its own.
func tokenIn(t *testing.T, m mail.Message) string {
	t.Helper()
	_, rest, ok := strings.Cut(m.Text, "\n"+testFrontendURL+"/invites/accept?")
	if !ok {
		t.Fatalf("no link to %s/invites/accept in the email:\n%s", testFrontendURL, m.Text)
	}
	query, _, _ := strings.Cut(rest, "\n")
	values, err := url.ParseQuery(query)
	if err != nil || len(values) != 1 || values.Get("token") == "" {
		t.Fatalf("the link's query %q is not token=<token> (%v)", query, err)
	}
	return values.Get("token")
}

// jsonOf is v as the API sends it.
func jsonOf(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// wantError fails the test unless err reaches the client as status and
// message.
func wantError(t *testing.T, label string, err error, status int, message string) {
	t.Helper()
	if err == nil {
		t.Errorf("%s: got no error, want %d %q", label, status, message)
		return
	}
	if got := response.FromError(err); got.Status != status || got.Message != message {
		t.Errorf("%s: got %d %q (%v), want %d %q", label, got.Status, got.Message, err, status, message)
	}
}

// wantLogs fails the test unless the logs hold each of parts.
func (st *serviceTest) wantLogs(t *testing.T, parts ...string) {
	t.Helper()
	for _, part := range parts {
		if !strings.Contains(st.logs.String(), part) {
			t.Errorf("the logs lack %q:\n%s", part, st.logs)
		}
	}
}

// wantLogsWithout fails the test if the logs hold any of secrets.
func (st *serviceTest) wantLogsWithout(t *testing.T, secrets ...string) {
	t.Helper()
	for _, secret := range secrets {
		if strings.Contains(st.logs.String(), secret) {
			t.Errorf("the logs hold %q:\n%s", secret, st.logs)
		}
	}
}

const (
	msgInvalidInvite = "Invalid or expired invite"
	msgOtherEmail    = "This invite was sent to a different email address"
)

// An email with an account becomes a member at once, with no link: the
// answer says "added", the user gets an email with a link to the workspace,
// and an accepted invite records it. The email is trimmed and in lower case.
func TestInviteAddsAnAccountAtOnce(t *testing.T) {
	st := newServiceTest()
	got, err := st.svc.Invite(context.Background(), owner, workspaceID, "  Outsider@Example.COM ", workspace.RoleEditor)
	if err != nil {
		t.Fatal(err)
	}
	if js, want := jsonOf(t, got), `{"status":"added","email":"outsider@example.com","role":"editor"}`; js != want {
		t.Errorf("got  %s\nwant %s", js, want)
	}
	if role := st.repo.roles[membership{workspaceID, outsider}]; role != workspace.RoleEditor {
		t.Errorf("the outsider's role is %q, want editor", role)
	}
	if len(st.repo.invites) != 1 {
		t.Fatalf("got invites %+v, want one", st.repo.invites)
	}
	inv := st.repo.invites[0]
	if inv.Status != "accepted" || inv.Email != "outsider@example.com" || inv.InvitedByID != owner ||
		inv.AcceptedByID == nil || *inv.AcceptedByID != outsider || inv.TokenHash != nil {
		t.Errorf("got invite %+v, want an accepted one, by the owner, with no token", inv)
	}
	if len(st.mailer.sent) != 1 {
		t.Fatalf("sent %d emails, want one", len(st.mailer.sent))
	}
	if m := st.mailer.sent[0]; m.ToEmail != "outsider@example.com" || m.Subject != "You were added to Biology" ||
		!strings.Contains(m.Text, "\n"+testFrontendURL+"/workspaces/100\n") {
		t.Errorf("sent %q to %s:\n%s\nwant the link to the workspace", m.Subject, m.ToEmail, m.Text)
	}
	st.wantLogs(t, `msg="member added email sent" workspace_id=100 user_id=4`)
	st.wantLogsWithout(t, "outsider@example.com")
}

// An email without an account gets a link with a token that works for 7
// days. The invite keeps only the token's hash. Nobody becomes a member yet,
// and nothing in the log could accept the invite.
func TestInviteSendsALinkToAnEmailWithoutAnAccount(t *testing.T) {
	st := newServiceTest()
	got, err := st.svc.Invite(context.Background(), owner, workspaceID, "Ana@Mail.com", workspace.RoleMember)
	if err != nil {
		t.Fatal(err)
	}
	if js, want := jsonOf(t, got), `{"status":"invited","email":"ana@mail.com","role":"member","expiresAt":"2026-12-08T05:00:00Z"}`; js != want {
		t.Errorf("got  %s\nwant %s", js, want)
	}
	if len(st.mailer.sent) != 1 {
		t.Fatalf("sent %d emails, want one", len(st.mailer.sent))
	}
	m := st.mailer.sent[0]
	if m.ToEmail != "ana@mail.com" || m.Subject != "You're invited to Biology on Studya" {
		t.Errorf("sent %q to %s, want the invite to ana@mail.com", m.Subject, m.ToEmail)
	}
	token := tokenIn(t, m)
	if raw, err := base64.RawURLEncoding.DecodeString(token); err != nil || len(raw) != secretBytes {
		t.Errorf("token %q is not %d bytes in base64url (%v)", token, secretBytes, err)
	}

	if len(st.repo.invites) != 1 {
		t.Fatalf("got invites %+v, want one", st.repo.invites)
	}
	inv := st.repo.invites[0]
	if inv.Status != "pending" || inv.Email != "ana@mail.com" || inv.Role != "member" || inv.InvitedByID != owner {
		t.Errorf("got invite %+v, want a pending one to ana@mail.com", inv)
	}
	if inv.TokenHash == nil || *inv.TokenHash != hashSecret(token) {
		t.Errorf("token_hash %v, want the hash of the token in the link", inv.TokenHash)
	}
	if inv.ExpiresAt == nil || !inv.ExpiresAt.Equal(fakeTime.Add(7*24*time.Hour)) {
		t.Errorf("expires_at %v, want 7 days from now", inv.ExpiresAt)
	}
	if len(st.repo.roles) != 3 {
		t.Errorf("roles %v, want nobody new", st.repo.roles)
	}
	st.wantLogs(t, `msg="invite email sent" workspace_id=100 invite_id=1`)
	st.wantLogsWithout(t, token, "invites/accept", "ana@mail.com")
}

// A second invite to the same email, in any letter case, gives the pending
// invite a new link, expiry and role, and sends it again: there is still one
// invite, and only the new link works.
func TestInviteAgainGivesANewLink(t *testing.T) {
	st := newServiceTest()
	first := st.invite(t, "ana@mail.com", workspace.RoleMember)
	st.svc.now = func() time.Time { return fakeTime.Add(time.Hour) }
	second := st.invite(t, "ANA@mail.com", workspace.RoleEditor)

	if first == second {
		t.Fatal("the second invite has the same token")
	}
	if len(st.repo.invites) != 1 || len(st.mailer.sent) != 2 {
		t.Fatalf("got %d invites and %d emails, want 1 and 2", len(st.repo.invites), len(st.mailer.sent))
	}
	inv := st.repo.invites[0]
	if inv.Role != "editor" || *inv.TokenHash != hashSecret(second) || !inv.ExpiresAt.Equal(fakeTime.Add(time.Hour+7*24*time.Hour)) {
		t.Errorf("got invite %+v, want the new role, token and expiry", inv)
	}

	ana := st.repo.addUser("ana@mail.com")
	_, err := st.svc.Accept(context.Background(), ana, first)
	wantError(t, "the old link", err, http.StatusBadRequest, msgInvalidInvite)
	if _, err := st.svc.Accept(context.Background(), ana, second); err != nil {
		t.Errorf("the new link: %v", err)
	}
}

// Only the owner may invite; Require comes first, so an outsider gets 404
// whatever they send. The owner cannot invite themselves, a member, or anyone
// as owner. Nothing is stored and no email goes out.
func TestInviteRefusals(t *testing.T) {
	st := newServiceTest()
	for _, c := range []struct {
		label   string
		userID  int64
		email   string
		role    workspace.Role
		status  int
		message string
	}{
		{"editor", editor, "ana@mail.com", workspace.RoleMember, http.StatusForbidden, "You don't have permission to do this"},
		{"member", member, "ana@mail.com", workspace.RoleMember, http.StatusForbidden, "You don't have permission to do this"},
		{"outsider", outsider, "ana@mail.com", workspace.RoleMember, http.StatusNotFound, "Workspace not found"},
		{"outsider, their own email", outsider, "outsider@example.com", workspace.RoleMember, http.StatusNotFound, "Workspace not found"},
		{"role owner", owner, "ana@mail.com", workspace.RoleOwner, http.StatusBadRequest, "Role must be editor or member"},
		{"no role", owner, "ana@mail.com", "", http.StatusBadRequest, "Role must be editor or member"},
		{"the owner's own email", owner, " OWNER@example.com ", workspace.RoleEditor, http.StatusBadRequest, "You cannot invite yourself"},
		{"a member", owner, "member@example.com", workspace.RoleEditor, http.StatusConflict, "User is already a member"},
	} {
		_, err := st.svc.Invite(context.Background(), c.userID, workspaceID, c.email, c.role)
		wantError(t, c.label, err, c.status, c.message)
	}
	if len(st.repo.invites) != 0 || len(st.mailer.sent) != 0 || len(st.repo.roles) != 3 {
		t.Errorf("got invites %+v, %d emails and roles %v; want nothing new", st.repo.invites, len(st.mailer.sent), st.repo.roles)
	}
	if role := st.repo.roles[membership{workspaceID, member}]; role != workspace.RoleMember {
		t.Errorf("the member's role changed to %q", role)
	}
}

// Adding an account at once also stops the link of its pending invite, sent
// before the account existed: else a member removed later could get back in
// with it.
func TestAddingAnAccountRevokesItsPendingInvite(t *testing.T) {
	st := newServiceTest()
	old := st.invite(t, "ana@mail.com", workspace.RoleMember)
	ana := st.repo.addUser("ana@mail.com") // Ana signs up, and does not open the link

	got, err := st.svc.Invite(context.Background(), owner, workspaceID, "ana@mail.com", workspace.RoleEditor)
	if err != nil || got.Status != StatusAdded {
		t.Fatalf("got %+v, %v; want added", got, err)
	}
	if st.repo.invites[0].Status != "revoked" {
		t.Errorf("the pending invite is %q, want revoked", st.repo.invites[0].Status)
	}
	delete(st.repo.roles, membership{workspaceID, ana}) // the owner removes Ana
	_, err = st.svc.Accept(context.Background(), ana, old)
	wantError(t, "the old link", err, http.StatusBadRequest, msgInvalidInvite)
	if _, ok := st.repo.roles[membership{workspaceID, ana}]; ok {
		t.Error("the old link let the removed member back in")
	}
}

// The response does not wait for the email: it goes out afterwards, with a ctx
// that the end of the request does not cancel.
func TestInviteDoesNotWaitForTheEmail(t *testing.T) {
	st := newServiceTest()
	var later []func()
	st.svc.runAsync = func(work func()) { later = append(later, work) }
	ctx, cancel := context.WithCancel(context.Background())

	if _, err := st.svc.Invite(ctx, owner, workspaceID, "ana@mail.com", workspace.RoleMember); err != nil {
		t.Fatal(err)
	}
	cancel() // the response is sent
	if len(st.mailer.sent) != 0 || len(later) != 1 {
		t.Fatalf("sent %d emails and left %d jobs, want 0 and 1", len(st.mailer.sent), len(later))
	}
	later[0]()
	if len(st.mailer.sent) != 1 || st.mailer.ctxErrs[0] != nil {
		t.Errorf("sent %d emails, ctx error %v; want one, with a live ctx", len(st.mailer.sent), st.mailer.ctxErrs)
	}
}

// When an email cannot be sent, the invite stands, and the failure is only
// logged: without the address, the link or the token.
func TestInviteMailFailureIsOnlyLogged(t *testing.T) {
	events := sentrytest.Start(t)
	st := newServiceTest()
	st.mailer.err = errors.New("brevo answered 500 Internal Server Error")

	invited, err := st.svc.Invite(context.Background(), owner, workspaceID, "ana@mail.com", workspace.RoleMember)
	if err != nil || invited.Status != StatusInvited {
		t.Fatalf("got %+v, %v; want invited", invited, err)
	}
	added, err := st.svc.Invite(context.Background(), owner, workspaceID, "outsider@example.com", workspace.RoleMember)
	if err != nil || added.Status != StatusAdded {
		t.Fatalf("got %+v, %v; want added", added, err)
	}
	st.wantLogs(t,
		`level=ERROR msg="cannot send the invite email" workspace_id=100 invite_id=1`,
		`level=ERROR msg="cannot send the member added email" workspace_id=100 user_id=4`,
		"brevo answered 500",
	)
	st.wantLogsWithout(t, tokenIn(t, st.mailer.sent[0]), "invites/accept", "ana@mail.com", "outsider@example.com")
	// Sentry gets each, as a warning.
	got := events.Events()
	if len(got) != 2 || got[0].Tags["email"] != "send the invite email" || got[1].Tags["email"] != "send the member added email" ||
		got[0].Level != "warning" || got[1].Level != "warning" {
		t.Errorf("%d events: %+v", len(got), got)
	}
}

// A panic in the email's work is logged and goes to Sentry, and goes no
// further: no Recovery middleware is around it. The invite stands.
func TestAPanicInTheInviteEmail(t *testing.T) {
	events := sentrytest.Start(t)
	st := newServiceTest()
	st.mailer.panic = "the mailer exploded"

	invited, err := st.svc.Invite(context.Background(), owner, workspaceID, "ana@mail.com", workspace.RoleMember)
	if err != nil || invited.Status != StatusInvited {
		t.Fatalf("got %+v, %v; want invited", invited, err)
	}
	st.wantLogs(t, `level=ERROR msg="panic recovered in background job" job="send the invite email" panic="the mailer exploded"`)
	if e := events.One(t); e.Level != "fatal" || e.Tags["component"] != "email" || e.Message != "the mailer exploded" {
		t.Errorf("the event: level %q, tags %v, message %q", e.Level, e.Tags, e.Message)
	}
}

// Accepting makes the user a member with the invite's role, and marks the
// invite accepted. The emails match in any letter case. The link works once.
func TestAccept(t *testing.T) {
	st := newServiceTest()
	token := st.invite(t, "ana@mail.com", workspace.RoleEditor)
	ana := st.repo.addUser("Ana@Mail.COM")

	got, err := st.svc.Accept(context.Background(), ana, token)
	if err != nil {
		t.Fatal(err)
	}
	if js, want := jsonOf(t, got), `{"workspaceId":100,"role":"editor"}`; js != want {
		t.Errorf("got  %s\nwant %s", js, want)
	}
	if role := st.repo.roles[membership{workspaceID, ana}]; role != workspace.RoleEditor {
		t.Errorf("Ana's role is %q, want editor", role)
	}
	if inv := st.repo.invites[0]; inv.Status != "accepted" || inv.AcceptedByID == nil || *inv.AcceptedByID != ana {
		t.Errorf("got invite %+v, want it accepted by Ana", inv)
	}

	_, err = st.svc.Accept(context.Background(), ana, token)
	wantError(t, "the same link again", err, http.StatusBadRequest, msgInvalidInvite)
}

// The token alone is not enough: an account with another email gets 403, and
// the invite stays pending for the right one. An unknown token, an expired
// invite and a revoked one get the same 400.
func TestAcceptRefusals(t *testing.T) {
	st := newServiceTest()
	token := st.invite(t, "ana@mail.com", workspace.RoleMember)
	ana := st.repo.addUser("ana@mail.com")
	ctx := context.Background()

	_, err := st.svc.Accept(ctx, outsider, token)
	wantError(t, "another email", err, http.StatusForbidden, msgOtherEmail)
	_, err = st.svc.Accept(ctx, ana, "no-such-token")
	wantError(t, "an unknown token", err, http.StatusBadRequest, msgInvalidInvite)
	st.svc.now = func() time.Time { return fakeTime.Add(7*24*time.Hour + time.Second) }
	_, err = st.svc.Accept(ctx, ana, token)
	wantError(t, "a second after it expired", err, http.StatusBadRequest, msgInvalidInvite)
	if st.repo.invites[0].Status != "pending" || len(st.repo.roles) != 3 {
		t.Fatalf("got invite %+v and roles %v, want it pending and nobody new", st.repo.invites[0], st.repo.roles)
	}

	st.svc.now = func() time.Time { return fakeTime.Add(7*24*time.Hour - time.Second) }
	st.repo.invites[0].Status = "revoked"
	_, err = st.svc.Accept(ctx, ana, token)
	wantError(t, "a revoked invite", err, http.StatusBadRequest, msgInvalidInvite)
	st.repo.invites[0].Status = "pending"
	if _, err := st.svc.Accept(ctx, ana, token); err != nil {
		t.Errorf("a second before it expires: %v", err)
	}
}

// A user who is a member already keeps their role: the answer gives the role
// they have, and the invite is used up all the same.
func TestAcceptByAMemberKeepsTheirRole(t *testing.T) {
	st := newServiceTest()
	token := st.invite(t, "ana@mail.com", workspace.RoleEditor)
	ana := st.repo.addUser("ana@mail.com")
	st.repo.roles[membership{workspaceID, ana}] = workspace.RoleMember

	got, err := st.svc.Accept(context.Background(), ana, token)
	if err != nil || got.Role != workspace.RoleMember {
		t.Errorf("got %+v, %v; want the role member, as before", got, err)
	}
	if st.repo.invites[0].Status != "accepted" {
		t.Errorf("the invite is %q, want accepted", st.repo.invites[0].Status)
	}
}

// Whatever a repository method answers, the service maps it: the sentinel
// errors to their 4xx, and any other error to a 500 that wraps it.
func TestServiceMapsRepositoryErrors(t *testing.T) {
	ctx := context.Background()
	down := errors.New("connection reset")
	// Each call makes the repository fail (failNow) just before the service
	// call it tests: Accept needs an invite made first.
	invite := func(email string) func(*testing.T, *serviceTest, func()) error {
		return func(_ *testing.T, st *serviceTest, failNow func()) error {
			failNow()
			_, err := st.svc.Invite(ctx, owner, workspaceID, email, workspace.RoleMember)
			return err
		}
	}
	accept := func(t *testing.T, st *serviceTest, failNow func()) error {
		token := st.invite(t, "ana@mail.com", workspace.RoleMember)
		ana := st.repo.addUser("ana@mail.com")
		failNow()
		_, err := st.svc.Accept(ctx, ana, token)
		return err
	}
	for _, c := range []struct {
		label   string
		method  string // the repository method that fails
		err     error  // with this error
		call    func(t *testing.T, st *serviceTest, failNow func()) error
		status  int
		message string
	}{
		{"Invite", "GetMembership", down, invite("ana@mail.com"), http.StatusInternalServerError, "Internal server error"},
		{"Invite", "GetUserByEmail", down, invite("ana@mail.com"), http.StatusInternalServerError, "Internal server error"},
		{"Invite", "GetWorkspaceName", workspace.ErrNotFound, invite("ana@mail.com"), http.StatusNotFound, "Workspace not found"},
		{"Invite", "GetWorkspaceName", down, invite("ana@mail.com"), http.StatusInternalServerError, "Internal server error"},
		{"Invite", "SavePendingInvite", down, invite("ana@mail.com"), http.StatusInternalServerError, "Internal server error"},
		{"Invite", "AddMember", ErrAlreadyMember, invite("outsider@example.com"), http.StatusConflict, "User is already a member"},
		{"Invite", "AddMember", down, invite("outsider@example.com"), http.StatusInternalServerError, "Internal server error"},
		{"Accept", "GetUserByID", user.ErrNotFound, accept, http.StatusNotFound, "User not found"},
		{"Accept", "GetUserByID", down, accept, http.StatusInternalServerError, "Internal server error"},
		{"Accept", "AcceptInvite", ErrInviteNotFound, accept, http.StatusBadRequest, msgInvalidInvite},
		{"Accept", "AcceptInvite", ErrInviteNotPending, accept, http.StatusBadRequest, msgInvalidInvite},
		{"Accept", "AcceptInvite", down, accept, http.StatusInternalServerError, "Internal server error"},
	} {
		st := newServiceTest()
		label := c.label + ", " + c.method + " fails with " + c.err.Error()
		err := c.call(t, st, func() { st.repo.fail = map[string]error{c.method: c.err} })
		wantError(t, label, err, c.status, c.message)
		if c.err == down && !errors.Is(err, down) {
			t.Errorf("%s: got %v, want it to wrap %v", label, err, down)
		}
	}
}
