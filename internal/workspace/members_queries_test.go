package workspace

import (
	"context"
	"crypto/rand"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/aytan04/studya/internal/db"
)

// These tests check the SQL of queries/members.sql on a real, migrated
// database. Like queries_test.go, they run only when TEST_DATABASE_URL is set,
// inside the transaction testTx rolls back.
//
// The writes are called straight, with no service and no Require before them:
// what they refuse, they refuse on their own, even if Go has a bug.

// userNamed is newUser with a name of the test's choosing, so a test can tell
// whose name a row has.
func userNamed(t *testing.T, q *db.Queries, name string) db.User {
	t.Helper()
	u, err := q.CreateUser(context.Background(), db.CreateUserParams{
		Email: "integration-" + strings.ToLower(rand.Text()) + "@example.com",
		Name:  name,
	})
	if err != nil {
		t.Fatal(err)
	}
	return u
}

// memberIDOf returns the member id of the user's row in the workspace.
func memberIDOf(t *testing.T, conn db.DBTX, workspaceID, userID int64) int64 {
	t.Helper()
	var id int64
	err := conn.QueryRow(context.Background(), "SELECT id FROM workspace_members WHERE workspace_id = $1 AND user_id = $2", workspaceID, userID).Scan(&id)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

// storedRole is the role in the member row, or "" when there is no such row.
func storedRole(t *testing.T, conn db.DBTX, memberID int64) Role {
	t.Helper()
	var role string
	err := conn.QueryRow(context.Background(), "SELECT role FROM workspace_members WHERE id = $1", memberID).Scan(&role)
	if errors.Is(err, pgx.ErrNoRows) {
		return ""
	}
	if err != nil {
		t.Fatal(err)
	}
	return Role(role)
}

// ListMembers lists the members of the workspace and of no other, each with
// their own name and email: the owner first, though they joined last, then the
// others by the time they joined, and by id for the same time.
func TestListMembersWithPostgres(t *testing.T) {
	tx := testTx(t)
	q := db.New(tx)
	ctx := context.Background()
	day := func(d int) time.Time { return time.Date(2026, 12, d, 9, 0, 0, 0, time.UTC) }
	owner, early, late, sameTime := userNamed(t, q, "Owner"), userNamed(t, q, "Early"), userNamed(t, q, "Late"), userNamed(t, q, "Same time")
	ws := insertID(t, tx, "INSERT INTO workspaces (name, owner_id) VALUES ('Biology', $1) RETURNING id", owner.ID)
	join := func(u db.User, role Role, joinedAt time.Time) db.ListMembersRow {
		t.Helper()
		id := insertID(t, tx, "INSERT INTO workspace_members (workspace_id, user_id, role, joined_at) VALUES ($1, $2, $3, $4) RETURNING id",
			ws, u.ID, string(role), joinedAt)
		return db.ListMembersRow{ID: id, UserID: u.ID, Name: u.Name, Email: u.Email, Role: string(role), JoinedAt: joinedAt}
	}

	// Inserted in this order, so neither the ids nor joined_at alone give the
	// order of the list.
	l := join(late, RoleEditor, day(3))
	e := join(early, RoleMember, day(1))
	s := join(sameTime, RoleMember, day(3)) // joined with late, a larger id
	o := join(owner, RoleOwner, day(5))     // the last to join
	// Early is in another workspace too, and must not be listed twice.
	addMember(t, q, newWorkspace(t, q, newUser(t, q)), early.ID, RoleEditor)

	got, err := q.ListMembers(ctx, ws)
	if err != nil {
		t.Fatal(err)
	}
	want := []db.ListMembersRow{o, e, l, s}
	if len(got) != len(want) {
		t.Fatalf("got %d members, want %d: %+v", len(got), len(want), got)
	}
	for i := range want {
		g, w := got[i], want[i]
		if g.ID != w.ID || g.UserID != w.UserID || g.Name != w.Name || g.Email != w.Email || g.Role != w.Role || !g.JoinedAt.Equal(w.JoinedAt) {
			t.Errorf("row %d: got %+v, want %+v", i, g, w)
		}
	}
}

// GetMember finds a member by member id only in that member's workspace: the
// id of a member of another workspace finds nothing, and neither does the
// right id with another workspace's id.
func TestGetMemberWithPostgres(t *testing.T) {
	tx := testTx(t)
	q := db.New(tx)
	ctx := context.Background()
	owner, member, stranger := newUser(t, q), userNamed(t, q, "Member"), newUser(t, q)
	ws := newWorkspace(t, q, owner)
	addMember(t, q, ws, member.ID, RoleMember)
	other := newWorkspace(t, q, owner)
	addMember(t, q, other, stranger, RoleMember)
	id, elsewhere := memberIDOf(t, tx, ws, member.ID), memberIDOf(t, tx, other, stranger)

	got, err := q.GetMember(ctx, db.GetMemberParams{ID: id, WorkspaceID: ws})
	if err != nil {
		t.Fatal(err)
	}
	if got.ID != id || got.UserID != member.ID || got.Name != "Member" || got.Email != member.Email || Role(got.Role) != RoleMember {
		t.Errorf("got %+v, want the member %d, user %d", got, id, member.ID)
	}
	for _, c := range []struct {
		label                 string
		memberID, workspaceID int64
	}{
		{"a member of another workspace", elsewhere, ws},
		{"the member, with another workspace", id, other},
		{"no such member", -1, ws},
	} {
		if _, err := q.GetMember(ctx, db.GetMemberParams{ID: c.memberID, WorkspaceID: c.workspaceID}); !errors.Is(err, pgx.ErrNoRows) {
			t.Errorf("%s: got %v, want pgx.ErrNoRows", c.label, err)
		}
	}
}

// UpdateMemberRole changes the role of an editor or a member. It refuses the
// owner's row, a member of another workspace, and any new role but editor and
// member: owner too, so nobody can become a second owner. What it refuses, it
// leaves as it was.
func TestUpdateMemberRoleWithPostgres(t *testing.T) {
	tx := testTx(t)
	q := db.New(tx)
	ctx := context.Background()
	owner, editor, member, stranger := newUser(t, q), newUser(t, q), newUser(t, q), newUser(t, q)
	ws := newWorkspace(t, q, owner)
	addMember(t, q, ws, editor, RoleEditor)
	addMember(t, q, ws, member, RoleMember)
	other := newWorkspace(t, q, owner)
	addMember(t, q, other, stranger, RoleMember)
	ownerRow, editorRow, memberRow := memberIDOf(t, tx, ws, owner), memberIDOf(t, tx, ws, editor), memberIDOf(t, tx, ws, member)
	strangerRow := memberIDOf(t, tx, other, stranger)

	update := func(memberID, workspaceID int64, role Role) (db.WorkspaceMember, error) {
		return q.UpdateMemberRole(ctx, db.UpdateMemberRoleParams{ID: memberID, WorkspaceID: workspaceID, Role: string(role)})
	}
	for _, c := range []struct {
		label                 string
		memberID, workspaceID int64
		role                  Role
	}{
		{"the owner's row", ownerRow, ws, RoleEditor},
		{"the owner's row, to owner", ownerRow, ws, RoleOwner},
		{"a member, to owner", memberRow, ws, RoleOwner},
		{"a member, to an unknown role", memberRow, ws, "admin"},
		{"a member of another workspace", strangerRow, ws, RoleEditor},
		{"no such member", -1, ws, RoleEditor},
	} {
		if got, err := update(c.memberID, c.workspaceID, c.role); !errors.Is(err, pgx.ErrNoRows) {
			t.Errorf("%s: got %+v, %v; want pgx.ErrNoRows", c.label, got, err)
		}
	}

	got, err := update(memberRow, ws, RoleEditor)
	if err != nil || got.ID != memberRow || got.UserID != member || got.WorkspaceID != ws || Role(got.Role) != RoleEditor {
		t.Errorf("member to editor: got %+v, %v; want member %d as an editor", got, err, memberRow)
	}
	if _, err := update(editorRow, ws, RoleMember); err != nil {
		t.Errorf("editor to member: %v", err)
	}
	for id, want := range map[int64]Role{ownerRow: RoleOwner, editorRow: RoleMember, memberRow: RoleEditor, strangerRow: RoleMember} {
		if got := storedRole(t, tx, id); got != want {
			t.Errorf("member %d: role %q, want %q", id, got, want)
		}
	}
}

// DeleteMember removes an editor or a member from their workspace, and never
// the owner, nor a member of another workspace.
func TestDeleteMemberWithPostgres(t *testing.T) {
	tx := testTx(t)
	q := db.New(tx)
	ctx := context.Background()
	owner, editor, stranger := newUser(t, q), newUser(t, q), newUser(t, q)
	ws := newWorkspace(t, q, owner)
	addMember(t, q, ws, editor, RoleEditor)
	other := newWorkspace(t, q, owner)
	addMember(t, q, other, stranger, RoleMember)
	ownerRow, editorRow, strangerRow := memberIDOf(t, tx, ws, owner), memberIDOf(t, tx, ws, editor), memberIDOf(t, tx, other, stranger)

	deleteRow := func(memberID, workspaceID int64) int64 {
		t.Helper()
		n, err := q.DeleteMember(ctx, db.DeleteMemberParams{ID: memberID, WorkspaceID: workspaceID})
		if err != nil {
			t.Fatal(err)
		}
		return n
	}
	for _, c := range []struct {
		label                 string
		memberID, workspaceID int64
	}{
		{"the owner's row", ownerRow, ws},
		{"a member of another workspace", strangerRow, ws},
		{"no such member", -1, ws},
	} {
		if n := deleteRow(c.memberID, c.workspaceID); n != 0 {
			t.Errorf("%s: deleted %d rows, want 0", c.label, n)
		}
	}
	if n := deleteRow(editorRow, ws); n != 1 {
		t.Errorf("the editor: deleted %d rows, want 1", n)
	}
	if n := deleteRow(editorRow, ws); n != 0 {
		t.Errorf("the editor again: deleted %d rows, want 0", n)
	}
	for id, want := range map[int64]Role{ownerRow: RoleOwner, editorRow: "", strangerRow: RoleMember} {
		if got := storedRole(t, tx, id); got != want {
			t.Errorf("member %d: role %q, want %q", id, got, want)
		}
	}
}

// DeleteOwnMembership takes an editor or a member out of the workspace, and
// never the owner. A user who is not in the workspace deletes nothing, not
// even their row in another workspace.
func TestDeleteOwnMembershipWithPostgres(t *testing.T) {
	tx := testTx(t)
	q := db.New(tx)
	ctx := context.Background()
	owner, member, stranger := newUser(t, q), newUser(t, q), newUser(t, q)
	ws := newWorkspace(t, q, owner)
	addMember(t, q, ws, member, RoleMember)
	other := newWorkspace(t, q, owner)
	addMember(t, q, other, stranger, RoleMember)
	ownerRow, memberRow, strangerRow := memberIDOf(t, tx, ws, owner), memberIDOf(t, tx, ws, member), memberIDOf(t, tx, other, stranger)

	leave := func(userID int64) int64 {
		t.Helper()
		n, err := q.DeleteOwnMembership(ctx, db.DeleteOwnMembershipParams{WorkspaceID: ws, UserID: userID})
		if err != nil {
			t.Fatal(err)
		}
		return n
	}
	for label, userID := range map[string]int64{"the owner": owner, "a member of another workspace": stranger} {
		if n := leave(userID); n != 0 {
			t.Errorf("%s: deleted %d rows, want 0", label, n)
		}
	}
	if n := leave(member); n != 1 {
		t.Errorf("the member: deleted %d rows, want 1", n)
	}
	if n := leave(member); n != 0 {
		t.Errorf("the member again: deleted %d rows, want 0", n)
	}
	for id, want := range map[int64]Role{ownerRow: RoleOwner, memberRow: "", strangerRow: RoleMember} {
		if got := storedRole(t, tx, id); got != want {
			t.Errorf("member %d: role %q, want %q", id, got, want)
		}
	}
}
