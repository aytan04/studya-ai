package workspace

import (
	"context"
	"fmt"
	"net/http"
	"testing"

	"github.com/aytan04/studya/internal/db"
)

// The member routes through the whole stack, from the HTTP request to
// Postgres and back. A owns the workspace. B and C are added to it straight in
// the database: the invites that will add them do not exist yet. Like
// integration_test.go, it runs only when TEST_DATABASE_URL is set.
func TestMembersWithPostgres(t *testing.T) {
	tx := testTx(t)
	q := db.New(tx)
	ctx := context.Background()
	api := newMemberTestAPI(t, NewRepository(tx), NewMemberRepository(tx))
	a, b, c := newUser(t, q), newUser(t, q), newUser(t, q)

	var created success[WorkspaceResponse]
	decode(t, api.expect(t, "A creates", a, http.MethodPost, "/workspaces", `{"name":"Biology"}`, http.StatusCreated), &created)
	id := created.Data.ID
	ws := fmt.Sprintf("/workspaces/%d", id)
	addMember(t, q, id, b, RoleMember)
	addMember(t, q, id, c, RoleMember)

	// B, a member, lists the members: A, the owner, comes first.
	var list success[[]MemberResponse]
	decode(t, api.expect(t, "member B lists", b, http.MethodGet, ws+"/members", "", http.StatusOK), &list)
	if len(list.Data) != 3 || list.Data[0].UserID != a || list.Data[0].Role != RoleOwner {
		t.Fatalf("member B lists: got %+v, want 3 members, A the owner first", list.Data)
	}
	path := map[int64]string{} // user id → the path of their member row
	for _, m := range list.Data {
		path[m.UserID] = fmt.Sprintf("%s/members/%d", ws, m.MemberID)
	}

	// B may change nothing.
	api.expect(t, "member B promotes C", b, http.MethodPatch, path[c], `{"role":"editor"}`, http.StatusForbidden)
	api.expect(t, "member B removes C", b, http.MethodDelete, path[c], "", http.StatusForbidden)

	// A makes B an editor. An editor still may not manage members.
	var changed success[MemberResponse]
	decode(t, api.expect(t, "owner A promotes B", a, http.MethodPatch, path[b], `{"role":"editor"}`, http.StatusOK), &changed)
	if changed.Data.UserID != b || changed.Data.Role != RoleEditor {
		t.Errorf("owner A promotes B: got %+v, want B as an editor", changed.Data)
	}
	api.expect(t, "editor B demotes C", b, http.MethodPatch, path[c], `{"role":"member"}`, http.StatusForbidden)
	api.expect(t, "editor B removes C", b, http.MethodDelete, path[c], "", http.StatusForbidden)

	// The owner stays the owner, and the only one.
	for _, r := range []struct{ label, method, path, body, message string }{
		{"A changes their own role", http.MethodPatch, path[a], `{"role":"member"}`, "The owner's role cannot be changed"},
		{"A makes C an owner", http.MethodPatch, path[c], `{"role":"owner"}`, "Validation failed"},
		{"A removes themselves", http.MethodDelete, path[a], "", "The owner cannot be removed"},
		{"A leaves", http.MethodDelete, ws + "/members/me", "", "The owner cannot leave. Delete the workspace instead."},
	} {
		wantMessage(t, r.label, api.expect(t, r.label, a, r.method, r.path, r.body, http.StatusBadRequest), r.message)
	}

	// C's row in another workspace is no member of this one: 404, and the row
	// stays as it was.
	other := newWorkspace(t, q, b)
	addMember(t, q, other, c, RoleMember)
	elsewhereID := memberIDOf(t, tx, other, c)
	elsewhere := fmt.Sprintf("%s/members/%d", ws, elsewhereID)
	for _, r := range []struct{ label, method, body string }{
		{"A promotes C's row of B's workspace", http.MethodPatch, `{"role":"editor"}`},
		{"A removes C's row of B's workspace", http.MethodDelete, ""},
	} {
		wantMessage(t, r.label, api.expect(t, r.label, a, r.method, elsewhere, r.body, http.StatusNotFound), msgMemberNotFound)
	}
	if role := storedRole(t, tx, elsewhereID); role != RoleMember {
		t.Errorf("C's row in B's workspace: role %q, want member, as it was", role)
	}

	// B and C have chats in the workspace. A removes B, and C leaves. Both are
	// outsiders now, who get 404 for the workspace, and their chats stay.
	wb := insertID(t, tx, "INSERT INTO workbenches (workspace_id, name) VALUES ($1, 'Cells') RETURNING id", id)
	for _, user := range []int64{b, c} {
		insertID(t, tx, "INSERT INTO chats (workbench_id, user_id) VALUES ($1, $2) RETURNING id", wb, user)
	}
	api.expect(t, "owner A removes B", a, http.MethodDelete, path[b], "", http.StatusOK)
	api.expect(t, "C leaves", c, http.MethodDelete, ws+"/members/me", "", http.StatusOK)
	for name, user := range map[string]int64{"B": b, "C": c} {
		for _, r := range []struct{ label, method, path string }{
			{name + ", gone, opens the overview", http.MethodGet, ws + "/overview"},
			{name + ", gone, lists the members", http.MethodGet, ws + "/members"},
			{name + ", gone, leaves again", http.MethodDelete, ws + "/members/me"},
		} {
			wantMessage(t, r.label, api.expect(t, r.label, user, r.method, r.path, "", http.StatusNotFound), msgNotFound)
		}
	}
	var chats int64
	if err := tx.QueryRow(ctx, "SELECT count(*) FROM chats WHERE workbench_id = $1", wb).Scan(&chats); err != nil {
		t.Fatal(err)
	}
	if chats != 2 {
		t.Errorf("%d chats are left, want the 2 of B and C", chats)
	}

	// A is the only member left. C is still in B's workspace: leaving one
	// workspace leaves no other.
	decode(t, api.expect(t, "A lists", a, http.MethodGet, ws+"/members", "", http.StatusOK), &list)
	if len(list.Data) != 1 || list.Data[0].UserID != a {
		t.Errorf("A lists: got %+v, want A alone", list.Data)
	}
	api.expect(t, "C lists B's workspace", c, http.MethodGet, fmt.Sprintf("/workspaces/%d/members", other), "", http.StatusOK)
}
