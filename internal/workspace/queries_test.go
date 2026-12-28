package workspace

import (
	"context"
	"crypto/rand"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/aytan04/studya/internal/database"
	"github.com/aytan04/studya/internal/db"
)

// These tests check the SQL of queries/workspaces.sql on a real, migrated
// database (repository_test.go checks the repository and the service on it).
// They run only when TEST_DATABASE_URL is set (make test-db sets it to
// DATABASE_URL).
//
// Every row a test creates gets the same now(), the start of its transaction,
// so a test that needs times apart sets them itself.

// testPool connects to the test database, or skips the test without one.
func testPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	url := os.Getenv("TEST_DATABASE_URL")
	if url == "" {
		t.Skip("TEST_DATABASE_URL is not set; run make test-db")
	}
	pool, err := database.NewPostgres(context.Background(), url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	return pool
}

// testTx returns a transaction that is rolled back when the test ends, so the
// test leaves no data behind.
func testTx(t *testing.T) pgx.Tx {
	t.Helper()
	tx, err := testPool(t).Begin(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
	return tx
}

// newUser creates a user whose email cannot clash with a real account.
func newUser(t *testing.T, q *db.Queries) int64 {
	t.Helper()
	u, err := q.CreateUser(context.Background(), db.CreateUserParams{
		Email: "integration-" + strings.ToLower(rand.Text()) + "@example.com",
		Name:  "Test user",
	})
	if err != nil {
		t.Fatal(err)
	}
	return u.ID
}

// newWorkspace creates a workspace with the queries CreateWithOwner runs:
// CreateWorkspace, then AddMember to make the owner a member.
func newWorkspace(t *testing.T, q *db.Queries, ownerID int64) int64 {
	t.Helper()
	ws, err := q.CreateWorkspace(context.Background(), db.CreateWorkspaceParams{Name: "Biology", OwnerID: ownerID})
	if err != nil {
		t.Fatal(err)
	}
	addMember(t, q, ws.ID, ownerID, RoleOwner)
	return ws.ID
}

// newWorkspaceAt is newWorkspace with a name and an updated_at of the test's
// choosing, which only an INSERT can set: on UPDATE the trigger sets now().
func newWorkspaceAt(t *testing.T, tx pgx.Tx, ownerID int64, name string, updatedAt time.Time) int64 {
	t.Helper()
	id := insertID(t, tx, "INSERT INTO workspaces (name, owner_id, updated_at) VALUES ($1, $2, $3) RETURNING id", name, ownerID, updatedAt)
	addMember(t, db.New(tx), id, ownerID, RoleOwner)
	return id
}

func addMember(t *testing.T, q *db.Queries, workspaceID, userID int64, role Role) {
	t.Helper()
	_, err := q.AddMember(context.Background(), db.AddMemberParams{WorkspaceID: workspaceID, UserID: userID, Role: string(role)})
	if err != nil {
		t.Fatal(err)
	}
}

// committedUser creates a user for a test that commits for real (on
// testPool), and deletes them when the test ends, which deletes their
// workspaces, and all in them, too.
func committedUser(t *testing.T, pool *pgxpool.Pool) int64 {
	t.Helper()
	id := newUser(t, db.New(pool))
	t.Cleanup(func() { _, _ = pool.Exec(context.Background(), "DELETE FROM users WHERE id = $1", id) })
	return id
}

// insertID runs an INSERT … RETURNING id, for rows that no query creates yet,
// or with columns that no query sets.
func insertID(t *testing.T, conn db.DBTX, sql string, args ...any) int64 {
	t.Helper()
	var id int64
	if err := conn.QueryRow(context.Background(), sql, args...).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

type wantWorkspace struct {
	id      int64
	name    string
	ownerID int64
	role    Role
	members int64
	updated time.Time
}

func checkWorkspace(t *testing.T, label string, got db.ListWorkspacesForUserRow, want wantWorkspace) {
	t.Helper()
	if got.ID != want.id || got.Name != want.name || got.OwnerID != want.ownerID || Role(got.Role) != want.role ||
		got.MemberCount != want.members || !got.UpdatedAt.Equal(want.updated) {
		t.Errorf("%s: got %+v, want %+v", label, got, want)
	}
}

// ListWorkspacesForUser returns only the user's workspaces, most recently
// updated first and, on a tie, newest id first, each with the user's role and
// its number of members. GetWorkspaceForUser returns the same row for one of
// them, and nothing for a workspace the user is not in.
func TestWorkspacesForUserWithPostgres(t *testing.T) {
	tx := testTx(t)
	q := db.New(tx)
	ctx := context.Background()
	ali, bob, carol := newUser(t, q), newUser(t, q), newUser(t, q)
	day := func(d int) time.Time { return time.Date(2026, 12, d, 9, 0, 0, 0, time.UTC) }

	// Created in this order, so the ids grow down the list, and updated_at
	// does not: ordered by id, the list would come out differently.
	renamed := newWorkspaceAt(t, tx, ali, "Renamed", day(3)) // the oldest id, the newest update
	edited := newWorkspaceAt(t, tx, bob, "Edited", day(2))
	addMember(t, q, edited, ali, RoleEditor)
	addMember(t, q, edited, carol, RoleMember)
	joined := newWorkspaceAt(t, tx, bob, "Joined", day(2)) // as new as edited, with a larger id
	addMember(t, q, joined, ali, RoleMember)
	stale := newWorkspaceAt(t, tx, ali, "Stale", day(1))       // the newest id, the oldest update
	notAlis := newWorkspaceAt(t, tx, bob, "Not Ali's", day(4)) // the newest of all, but Ali is not in it

	want := []wantWorkspace{
		{renamed, "Renamed", ali, RoleOwner, 1, day(3)},
		{joined, "Joined", bob, RoleMember, 2, day(2)},
		{edited, "Edited", bob, RoleEditor, 3, day(2)},
		{stale, "Stale", ali, RoleOwner, 1, day(1)},
	}
	got, err := q.ListWorkspacesForUser(ctx, ali)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != len(want) {
		t.Fatalf("got %d workspaces, want %d: %+v", len(got), len(want), got)
	}
	for i := range want {
		checkWorkspace(t, "ListWorkspacesForUser", got[i], want[i])
	}

	one, err := q.GetWorkspaceForUser(ctx, db.GetWorkspaceForUserParams{ID: edited, UserID: ali})
	if err != nil {
		t.Fatal(err)
	}
	// The conversion compiles only while both queries return the same columns.
	checkWorkspace(t, "GetWorkspaceForUser", db.ListWorkspacesForUserRow(one), want[2])
	for _, id := range []int64{notAlis, -1} {
		if _, err := q.GetWorkspaceForUser(ctx, db.GetWorkspaceForUserParams{ID: id, UserID: ali}); !errors.Is(err, pgx.ErrNoRows) {
			t.Errorf("GetWorkspaceForUser(%d): got %v, want pgx.ErrNoRows", id, err)
		}
	}
}

// UpdateWorkspaceName renames the workspace for exactly the roles that
// Role.Can lets edit, and for no one outside it, not even someone who may edit
// another workspace. The row it returns has the updated_at the trigger set.
func TestUpdateWorkspaceNameWithPostgres(t *testing.T) {
	tx := testTx(t)
	q := db.New(tx)
	ctx := context.Background()
	longAgo := time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)
	users := map[Role]int64{RoleOwner: newUser(t, q), RoleEditor: newUser(t, q), RoleMember: newUser(t, q)}
	ws := newWorkspaceAt(t, tx, users[RoleOwner], "Old name", longAgo)
	addMember(t, q, ws, users[RoleEditor], RoleEditor)
	addMember(t, q, ws, users[RoleMember], RoleMember)
	editorElsewhere := newUser(t, q)
	addMember(t, q, newWorkspace(t, q, users[RoleOwner]), editorElsewhere, RoleEditor)

	rename := func(userID, workspaceID int64, name string) (db.Workspace, error) {
		return q.UpdateWorkspaceName(ctx, db.UpdateWorkspaceNameParams{ID: workspaceID, Name: name, UserID: userID})
	}
	storedName := func() string {
		t.Helper()
		var name string
		if err := tx.QueryRow(ctx, "SELECT name FROM workspaces WHERE id = $1", ws).Scan(&name); err != nil {
			t.Fatal(err)
		}
		return name
	}

	for _, role := range []Role{RoleMember, RoleEditor, RoleOwner} {
		name, before := "Renamed by "+string(role), storedName()
		got, err := rename(users[role], ws, name)
		if !role.Can(PermEdit) {
			if !errors.Is(err, pgx.ErrNoRows) {
				t.Errorf("%s: got %+v, %v; want pgx.ErrNoRows", role, got, err)
			}
			if after := storedName(); after != before {
				t.Errorf("%s: the name changed from %q to %q", role, before, after)
			}
			continue
		}
		if err != nil || got.Name != name {
			t.Errorf("%s: got %q, %v; want %q", role, got.Name, err, name)
		}
		if !got.UpdatedAt.After(longAgo) {
			t.Errorf("%s: got updated_at %v, want the time of the rename", role, got.UpdatedAt)
		}
	}

	before := storedName()
	for _, c := range []struct {
		name        string
		userID      int64
		workspaceID int64
	}{
		{"editor of another workspace", editorElsewhere, ws},
		{"no such workspace", users[RoleOwner], -1},
	} {
		if _, err := rename(c.userID, c.workspaceID, "Taken over"); !errors.Is(err, pgx.ErrNoRows) {
			t.Errorf("%s: got %v, want pgx.ErrNoRows", c.name, err)
		}
	}
	if after := storedName(); after != before {
		t.Errorf("the name changed from %q to %q", before, after)
	}
}

// DeleteWorkspaceByOwner deletes nothing for anyone but the owner: not for an
// editor or a member of the workspace, nor for the owner of another one. For
// the owner it deletes the workspace and, by ON DELETE CASCADE, what is in it.
func TestDeleteWorkspaceByOwnerWithPostgres(t *testing.T) {
	tx := testTx(t)
	q := db.New(tx)
	ctx := context.Background()
	owner, editor, member, otherOwner := newUser(t, q), newUser(t, q), newUser(t, q), newUser(t, q)
	ws := newWorkspace(t, q, owner)
	addMember(t, q, ws, editor, RoleEditor)
	addMember(t, q, ws, member, RoleMember)
	newWorkspace(t, q, otherOwner)
	insertID(t, tx, "INSERT INTO workbenches (workspace_id, name) VALUES ($1, 'Cells') RETURNING id", ws)

	deleteAs := func(userID int64) int64 {
		t.Helper()
		n, err := q.DeleteWorkspaceByOwner(ctx, db.DeleteWorkspaceByOwnerParams{ID: ws, OwnerID: userID})
		if err != nil {
			t.Fatal(err)
		}
		return n
	}
	for name, userID := range map[string]int64{"editor": editor, "member": member, "owner of another workspace": otherOwner} {
		if n := deleteAs(userID); n != 0 {
			t.Errorf("%s deleted %d rows, want 0", name, n)
		}
	}
	if n := deleteAs(owner); n != 1 {
		t.Fatalf("owner deleted %d rows, want 1", n)
	}

	var left int64
	err := tx.QueryRow(ctx, `SELECT (SELECT count(*) FROM workspaces WHERE id = $1)
		+ (SELECT count(*) FROM workspace_members WHERE workspace_id = $1)
		+ (SELECT count(*) FROM workbenches WHERE workspace_id = $1)`, ws).Scan(&left)
	if err != nil {
		t.Fatal(err)
	}
	if left != 0 {
		t.Errorf("%d rows of the workspace are left, want 0", left)
	}
}

// GetWorkspaceCounts counts each kind of row in the workspace (questions and
// chats through its workbenches) and none of another workspace's; of the
// chats, only the user's own. Each count differs from the others, so two
// columns mixed up would show.
func TestGetWorkspaceCountsWithPostgres(t *testing.T) {
	tx := testTx(t)
	q := db.New(tx)
	ctx := context.Background()
	owner, member, quiet := newUser(t, q), newUser(t, q), newUser(t, q)

	insertN := func(n int, sql string, args ...any) {
		t.Helper()
		for range n {
			if _, err := tx.Exec(ctx, sql, args...); err != nil {
				t.Fatal(err)
			}
		}
	}
	const (
		workbench = "INSERT INTO workbenches (workspace_id, name) VALUES ($1, 'Cells') RETURNING id"
		resource  = "INSERT INTO resources (workspace_id, original_name, file_path, mime_type, size_bytes) VALUES ($1, 'cells.pdf', 'uploads/cells.pdf', 'application/pdf', 1)"
		question  = "INSERT INTO questions (workbench_id, type, text, correct_answer) VALUES ($1, 'true_false', 'Cells have walls', 'false')"
		quiz      = "INSERT INTO quizzes (workspace_id, title) VALUES ($1, 'Cells quiz')"
		set       = "INSERT INTO flashcard_sets (workspace_id, title) VALUES ($1, 'Cell parts')"
		chat      = "INSERT INTO chats (workbench_id, user_id) VALUES ($1, $2)"
	)
	fill := func(ws int64) {
		t.Helper()
		wb1, wb2 := insertID(t, tx, workbench, ws), insertID(t, tx, workbench, ws)
		insertID(t, tx, workbench, ws) // one without questions or chats
		insertN(1, resource, ws)
		insertN(3, question, wb1)
		insertN(1, question, wb2)
		insertN(5, quiz, ws)
		insertN(6, set, ws)
		insertN(4, chat, wb1, owner)
		insertN(3, chat, wb2, member)
	}

	ws := newWorkspace(t, q, owner)
	addMember(t, q, ws, member, RoleMember)
	addMember(t, q, ws, quiet, RoleMember) // a member without chats
	fill(ws)
	other := newWorkspace(t, q, owner)
	addMember(t, q, other, member, RoleMember)
	fill(other) // just as full, and none of it may count
	empty := newWorkspace(t, q, owner)

	// The owner's 4 chats, the member's 3, the quiet member's none: each
	// sees only their own.
	for _, tt := range []struct {
		name   string
		userID int64
		chats  int64
	}{{"owner", owner, 4}, {"member", member, 3}, {"member without chats", quiet, 0}} {
		got, err := q.GetWorkspaceCounts(ctx, db.GetWorkspaceCountsParams{WorkspaceID: ws, UserID: tt.userID})
		want := db.GetWorkspaceCountsRow{Members: 3, Workbenches: 3, Resources: 1, Questions: 4, Quizzes: 5, FlashcardSets: 6, Chats: tt.chats}
		if err != nil || got != want {
			t.Errorf("as the %s: got %+v, %v; want %+v", tt.name, got, err, want)
		}
	}
	got, err := q.GetWorkspaceCounts(ctx, db.GetWorkspaceCountsParams{WorkspaceID: empty, UserID: owner})
	if want := (db.GetWorkspaceCountsRow{Members: 1}); err != nil || got != want {
		t.Errorf("empty workspace: got %+v, %v; want %+v", got, err, want)
	}
}

// ListRecentActivity lists the workbenches, resources, quizzes and flashcard
// sets of the workspace newest first (newest id first for rows of the same
// moment), stops at the limit, and leaves other workspaces out.
func TestListRecentActivityWithPostgres(t *testing.T) {
	tx := testTx(t)
	q := db.New(tx)
	ctx := context.Background()
	owner := newUser(t, q)
	ws, other := newWorkspace(t, q, owner), newWorkspace(t, q, owner)
	at := func(hour int) time.Time { return time.Date(2026, 12, 20, hour, 0, 0, 0, time.UTC) }
	const resource = "INSERT INTO resources (workspace_id, original_name, file_path, mime_type, size_bytes, created_at) VALUES ($1, $2, 'uploads/file.pdf', 'application/pdf', 1, $3) RETURNING id"

	wb := insertID(t, tx, "INSERT INTO workbenches (workspace_id, name, created_at) VALUES ($1, 'Cells', $2) RETURNING id", ws, at(1))
	older := insertID(t, tx, resource, ws, "cells.pdf", at(2))
	newer := insertID(t, tx, resource, ws, "genes.pdf", at(2)) // the same moment as older, a larger id
	quiz := insertID(t, tx, "INSERT INTO quizzes (workspace_id, title, created_at) VALUES ($1, 'Cells quiz', $2) RETURNING id", ws, at(3))
	set := insertID(t, tx, "INSERT INTO flashcard_sets (workspace_id, title, created_at) VALUES ($1, 'Cell parts', $2) RETURNING id", ws, at(4))
	insertID(t, tx, "INSERT INTO quizzes (workspace_id, title, created_at) VALUES ($1, 'Not here', $2) RETURNING id", other, at(5))

	want := []db.ListRecentActivityRow{
		{Type: "flashcard_set", ID: set, Title: "Cell parts", CreatedAt: at(4)},
		{Type: "quiz", ID: quiz, Title: "Cells quiz", CreatedAt: at(3)},
		{Type: "resource", ID: newer, Title: "genes.pdf", CreatedAt: at(2)},
		{Type: "resource", ID: older, Title: "cells.pdf", CreatedAt: at(2)},
		{Type: "workbench", ID: wb, Title: "Cells", CreatedAt: at(1)},
	}
	for _, limit := range []int32{10, 2} {
		got, err := q.ListRecentActivity(ctx, db.ListRecentActivityParams{WorkspaceID: ws, Limit: limit})
		if err != nil {
			t.Fatal(err)
		}
		w := want[:min(int(limit), len(want))]
		if len(got) != len(w) {
			t.Fatalf("limit %d: got %d rows, want %d: %+v", limit, len(got), len(w), got)
		}
		for i := range w {
			if got[i].Type != w[i].Type || got[i].ID != w[i].ID || got[i].Title != w[i].Title || !got[i].CreatedAt.Equal(w[i].CreatedAt) {
				t.Errorf("limit %d, row %d: got %+v, want %+v", limit, i, got[i], w[i])
			}
		}
	}
}
