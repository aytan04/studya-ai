package invite

import (
	"cmp"
	"context"
	"fmt"
	"net/http"
	"os"
	"slices"
	"testing"

	"github.com/aytan04/studya/internal/db"
	"github.com/aytan04/studya/internal/workspace"
)

// The role matrix: what each role gets for each action on a workspace's
// members and invites. Each case starts from a fresh workspace, with an owner,
// an editor and a member in it, and an outsider who has an account but is not
// in it. The cases run on Postgres when TEST_DATABASE_URL is set, and on the
// fakes otherwise. The member routes come from package workspace: invite
// imports it, so this package can mount both kinds of routes.

// roleWorld is the fresh workspace of one case.
type roleWorld struct {
	api   testAPI
	path  string           // "/workspaces/<id>"
	users map[string]int64 // "owner", "editor", "member", "outsider": their user ids
	// target is the member id of the member's row: what "change role" and
	// "remove member" act on.
	target int64
}

// newRoleWorld makes a roleWorld on Postgres when TEST_DATABASE_URL is set,
// and on the fakes otherwise.
func newRoleWorld(t *testing.T) roleWorld {
	t.Helper()
	if os.Getenv("TEST_DATABASE_URL") != "" {
		return newPostgresWorld(t)
	}
	return newFakeWorld(t)
}

// newPostgresWorld makes the users and the workspace in testTx, which rolls
// them back when the case ends.
func newPostgresWorld(t *testing.T) roleWorld {
	t.Helper()
	tx := testTx(t)
	q := db.New(tx)
	users := map[string]int64{}
	for _, name := range []string{"owner", "editor", "member", "outsider"} {
		users[name] = newUser(t, q, randomEmail())
	}
	ws := newWorkspace(t, q, users["owner"])
	joinAs(t, q, ws, users["editor"], workspace.RoleEditor)
	target := joinAs(t, q, ws, users["member"], workspace.RoleMember)
	api := newTestAPI(t, NewRepository(tx))
	mountMemberRoutes(api, workspace.NewMemberRepository(tx))
	return roleWorld{api: api, path: fmt.Sprintf("/workspaces/%d", ws), users: users, target: target}
}

// newFakeWorld uses the people of newFakeRepository, which serves the member
// routes too (see the methods below).
func newFakeWorld(t *testing.T) roleWorld {
	t.Helper()
	repo := newFakeRepository()
	api := newTestAPI(t, repo)
	mountMemberRoutes(api, repo)
	return roleWorld{
		api:    api,
		path:   fmt.Sprintf("/workspaces/%d", workspaceID),
		users:  map[string]int64{"owner": owner, "editor": editor, "member": member, "outsider": outsider},
		target: fakeMemberID(workspaceID, member),
	}
}

// mountMemberRoutes adds the member routes of package workspace to api, on
// members, behind the same RequireAuth.
func mountMemberRoutes(api testAPI, members workspace.MemberRepository) {
	workspace.RegisterMemberRoutes(api.r, workspace.NewMemberHandler(workspace.NewMemberService(members)), api.signedIn)
}

// joinAs adds the user to the workspace with role, and returns the member id.
func joinAs(t *testing.T, q *db.Queries, workspaceID, userID int64, role workspace.Role) int64 {
	t.Helper()
	m, err := q.AddMember(context.Background(), db.AddMemberParams{WorkspaceID: workspaceID, UserID: userID, Role: string(role)})
	if err != nil {
		t.Fatal(err)
	}
	return m.ID
}

func TestRoleMatrix(t *testing.T) {
	// The table of the day's task: what each role gets for each action.
	matrix := []struct {
		action                          string
		owner, editor, member, outsider int
	}{
		{"list members", 200, 200, 200, 404},
		{"change role", 200, 403, 403, 404},
		{"remove member", 200, 403, 403, 404},
		{"leave", 400, 200, 200, 404},
		{"invite", 201, 403, 403, 404},
	}
	// request says how an action is sent: its method, path and body.
	request := func(w roleWorld, action string) (method, path, body string) {
		switch action {
		case "list members":
			return http.MethodGet, w.path + "/members", ""
		case "change role":
			return http.MethodPatch, fmt.Sprintf("%s/members/%d", w.path, w.target), `{"role":"editor"}`
		case "remove member":
			return http.MethodDelete, fmt.Sprintf("%s/members/%d", w.path, w.target), ""
		case "leave":
			return http.MethodDelete, w.path + "/members/me", ""
		case "invite":
			return http.MethodPost, w.path + "/invites", `{"email":"` + randomEmail() + `","role":"member"}`
		}
		panic("no request for the action " + action)
	}

	for _, row := range matrix {
		for _, c := range []struct {
			role string
			want int
		}{{"owner", row.owner}, {"editor", row.editor}, {"member", row.member}, {"outsider", row.outsider}} {
			t.Run(row.action+" as "+c.role, func(t *testing.T) {
				w := newRoleWorld(t)
				method, path, body := request(w, row.action)
				if status, got := w.api.call(t, w.users[c.role], method, path, body); status != c.want {
					t.Errorf("%s %s: got %d %s, want %d", method, path, status, got, c.want)
				}
			})
		}
	}
}

// The fake's member ids: the workspace id times 1000, plus the user id. So
// each membership has one, and the fake needs no table to keep them.
func fakeMemberID(workspaceID, userID int64) int64 {
	return workspaceID*1000 + userID
}

// fakeMembership is the membership a fake member id stands for in the
// workspace. The id of another workspace's member stands for a user who is
// not in this one.
func fakeMembership(workspaceID, memberID int64) membership {
	return membership{workspaceID, memberID - workspaceID*1000}
}

// The methods below make the fakeRepository a workspace.MemberRepository as
// well, on the same users and roles, as the real repositories share their
// tables.
var _ workspace.MemberRepository = (*fakeRepository)(nil)

// memberRow is the membership as ListMembers and GetMember return it.
func (f *fakeRepository) memberRow(m membership, role workspace.Role) db.ListMembersRow {
	u := f.users[m.userID]
	return db.ListMembersRow{
		ID: fakeMemberID(m.workspaceID, m.userID), UserID: m.userID, Name: u.Name, Email: u.Email, Role: string(role), JoinedAt: fakeTime,
	}
}

// ListMembers answers in member id order: the matrix checks no order.
func (f *fakeRepository) ListMembers(_ context.Context, workspaceID int64) ([]db.ListMembersRow, error) {
	var rows []db.ListMembersRow
	for m, role := range f.roles {
		if m.workspaceID == workspaceID {
			rows = append(rows, f.memberRow(m, role))
		}
	}
	slices.SortFunc(rows, func(a, b db.ListMembersRow) int { return cmp.Compare(a.ID, b.ID) })
	return rows, nil
}

func (f *fakeRepository) GetMember(_ context.Context, workspaceID, memberID int64) (db.ListMembersRow, error) {
	m := fakeMembership(workspaceID, memberID)
	role, ok := f.roles[m]
	if !ok {
		return db.ListMembersRow{}, workspace.ErrMemberNotFound
	}
	return f.memberRow(m, role), nil
}

// UpdateMemberRole refuses the owner's row, and owner as the new role, as the
// SQL does.
func (f *fakeRepository) UpdateMemberRole(_ context.Context, workspaceID, memberID int64, role workspace.Role) (db.WorkspaceMember, error) {
	m := fakeMembership(workspaceID, memberID)
	old, ok := f.roles[m]
	if !ok || old == workspace.RoleOwner || (role != workspace.RoleEditor && role != workspace.RoleMember) {
		return db.WorkspaceMember{}, workspace.ErrMemberNotFound
	}
	f.roles[m] = role
	return db.WorkspaceMember{ID: memberID, WorkspaceID: workspaceID, UserID: m.userID, Role: string(role), JoinedAt: fakeTime}, nil
}

// DeleteMember refuses the owner's row, as the SQL does.
func (f *fakeRepository) DeleteMember(_ context.Context, workspaceID, memberID int64) error {
	m := fakeMembership(workspaceID, memberID)
	if role, ok := f.roles[m]; !ok || role == workspace.RoleOwner {
		return workspace.ErrMemberNotFound
	}
	delete(f.roles, m)
	return nil
}

// DeleteOwnMembership refuses the owner, as the SQL does.
func (f *fakeRepository) DeleteOwnMembership(_ context.Context, workspaceID, userID int64) error {
	m := membership{workspaceID, userID}
	if role, ok := f.roles[m]; !ok || role == workspace.RoleOwner {
		return workspace.ErrNotMember
	}
	delete(f.roles, m)
	return nil
}
