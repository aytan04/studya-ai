package resourcegroup

import (
	"context"
	"crypto/rand"
	"errors"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/aytan04/studya/internal/database"
	"github.com/aytan04/studya/internal/db"
	"github.com/aytan04/studya/internal/workspace"
)

// These tests check the SQL of queries/resource_groups.sql on a real, migrated
// database (repository_test.go checks the repository on it). They run only
// when TEST_DATABASE_URL is set (make test-db sets it to DATABASE_URL).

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

// randomEmail cannot clash with a real account the database may hold.
func randomEmail() string {
	return "integration-" + strings.ToLower(rand.Text()) + "@example.com"
}

// newUser creates a user, and returns their id.
func newUser(t *testing.T, q *db.Queries) int64 {
	t.Helper()
	u, err := q.CreateUser(context.Background(), db.CreateUserParams{Email: randomEmail(), Name: "Test user"})
	if err != nil {
		t.Fatal(err)
	}
	return u.ID
}

// newWorkspace creates a workspace owned by ownerID, who is its first member.
func newWorkspace(t *testing.T, q *db.Queries, ownerID int64) int64 {
	t.Helper()
	ws, err := q.CreateWorkspace(context.Background(), db.CreateWorkspaceParams{Name: "Biology", OwnerID: ownerID})
	if err != nil {
		t.Fatal(err)
	}
	joinAs(t, q, ws.ID, ownerID, workspace.RoleOwner)
	return ws.ID
}

// joinAs adds the user to the workspace with role.
func joinAs(t *testing.T, q *db.Queries, workspaceID, userID int64, role workspace.Role) {
	t.Helper()
	if _, err := q.AddMember(context.Background(), db.AddMemberParams{WorkspaceID: workspaceID, UserID: userID, Role: string(role)}); err != nil {
		t.Fatal(err)
	}
}

// newGroup creates a group in the workspace.
func newGroup(t *testing.T, q *db.Queries, workspaceID int64, name string) int64 {
	t.Helper()
	g, err := q.CreateGroup(context.Background(), db.CreateGroupParams{WorkspaceID: workspaceID, Name: name})
	if err != nil {
		t.Fatal(err)
	}
	return g.ID
}

// newResource inserts a resource of the workspace straight into the table, as
// an upload would leave it.
func newResource(t *testing.T, conn db.DBTX, workspaceID int64, name string) int64 {
	t.Helper()
	var id int64
	err := conn.QueryRow(context.Background(), `INSERT INTO resources (workspace_id, original_name, file_path, mime_type, size_bytes)
		VALUES ($1, $2, 'test/' || $2, 'application/pdf', 2048) RETURNING id`, workspaceID, name).Scan(&id)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

// itemsOf returns the ids of the resources in the group, smallest first.
func itemsOf(t *testing.T, conn db.DBTX, groupID int64) []int64 {
	t.Helper()
	rows, err := conn.Query(context.Background(), "SELECT resource_id FROM resource_group_items WHERE group_id = $1 ORDER BY resource_id", groupID)
	if err != nil {
		t.Fatal(err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil {
		t.Fatal(err)
	}
	return ids
}

// countRows counts the rows of the table where column is value.
func countRows(t *testing.T, conn db.DBTX, table, column string, value int64) int64 {
	t.Helper()
	var n int64
	if err := conn.QueryRow(context.Background(), "SELECT count(*) FROM "+table+" WHERE "+column+" = $1", value).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// roleWorkspace is a workspace with an owner, an editor and a member, and a
// group in it; and an outsider, who owns a workspace of their own, with a
// group of its own.
type roleWorkspace struct {
	ws, otherWS                     int64
	owner, editor, member, outsider int64
	group, otherGroup               int64
}

func newRoleWorkspace(t *testing.T, q *db.Queries) roleWorkspace {
	t.Helper()
	w := roleWorkspace{owner: newUser(t, q), editor: newUser(t, q), member: newUser(t, q), outsider: newUser(t, q)}
	w.ws = newWorkspace(t, q, w.owner)
	joinAs(t, q, w.ws, w.editor, workspace.RoleEditor)
	joinAs(t, q, w.ws, w.member, workspace.RoleMember)
	w.otherWS = newWorkspace(t, q, w.outsider)
	w.group = newGroup(t, q, w.ws, "Week 1")
	w.otherGroup = newGroup(t, q, w.otherWS, "Other")
	return w
}

// ListGroups gives the workspace's groups oldest first, none of another
// workspace's, each with its resource ids smallest first, and an empty array,
// not NULL, for a group without any. GetGroup gives one group the same way.
func TestListGroupsWithPostgres(t *testing.T) {
	tx := testTx(t)
	q := db.New(tx)
	ctx := context.Background()
	w := newRoleWorkspace(t, q)
	empty := newGroup(t, q, w.ws, "Week 2")
	a, b := newResource(t, tx, w.ws, "a.pdf"), newResource(t, tx, w.ws, "b.pdf")
	// b first, then a: the list must sort them.
	for _, r := range []int64{b, a} {
		if _, err := q.AddResourceToGroup(ctx, db.AddResourceToGroupParams{GroupID: w.group, ResourceID: r}); err != nil {
			t.Fatal(err)
		}
	}
	// Both groups were made in this one transaction, so at the same now():
	// make Week 2 the older, to see the list order by created_at first.
	if _, err := tx.Exec(ctx, "UPDATE resource_groups SET created_at = created_at - interval '1 hour' WHERE id = $1", empty); err != nil {
		t.Fatal(err)
	}

	rows, err := q.ListGroups(ctx, w.ws)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 2 || rows[0].ID != empty || rows[1].ID != w.group {
		t.Fatalf("listed %+v, want Week 2, then Week 1, and nothing of another workspace", rows)
	}
	if rows[0].ResourceIds == nil || len(rows[0].ResourceIds) != 0 {
		t.Errorf("the empty group: resource ids %#v, want [] (not nil)", rows[0].ResourceIds)
	}
	if got := rows[1].ResourceIds; !slices.Equal(got, []int64{a, b}) {
		t.Errorf("Week 1: resource ids %v, want %v", got, []int64{a, b})
	}

	one, err := q.GetGroup(ctx, w.group)
	if err != nil || one.Name != "Week 1" || !slices.Equal(one.ResourceIds, []int64{a, b}) {
		t.Errorf("GetGroup: got %+v, %v; want Week 1 with %v", one, err, []int64{a, b})
	}
	if _, err := q.GetGroup(ctx, w.group+1_000_000); !errors.Is(err, pgx.ErrNoRows) {
		t.Errorf("GetGroup of no group: got %v, want no rows", err)
	}
}

// GetGroupForUser finds the group with the role of each member. For an
// outsider, even one who owns another workspace, and for an id that does not
// exist, it finds nothing, in the same way.
func TestGetGroupForUserWithPostgres(t *testing.T) {
	tx := testTx(t)
	q := db.New(tx)
	ctx := context.Background()
	w := newRoleWorkspace(t, q)

	for userID, want := range map[int64]workspace.Role{w.owner: workspace.RoleOwner, w.editor: workspace.RoleEditor, w.member: workspace.RoleMember} {
		got, err := q.GetGroupForUser(ctx, db.GetGroupForUserParams{ID: w.group, UserID: userID})
		if err != nil || got.WorkspaceID != w.ws || got.Role != string(want) {
			t.Errorf("as a %s: got %+v, %v", want, got, err)
		}
	}
	for label, p := range map[string]db.GetGroupForUserParams{
		"an outsider":   {ID: w.group, UserID: w.outsider},
		"no such group": {ID: w.group + 1_000_000, UserID: w.owner},
	} {
		if _, err := q.GetGroupForUser(ctx, p); !errors.Is(err, pgx.ErrNoRows) {
			t.Errorf("%s: got %v, want no rows", label, err)
		}
	}
}

// The writes find the group only for the owner and editors of its own
// workspace: a member, an outsider, and the right user with the wrong
// workspace change nothing.
func TestGroupWritesCheckTheRoleInSQLWithPostgres(t *testing.T) {
	tx := testTx(t)
	q := db.New(tx)
	ctx := context.Background()
	w := newRoleWorkspace(t, q)

	for _, tt := range []struct {
		label       string
		workspaceID int64
		userID      int64
		finds       bool
	}{
		{"the owner", w.ws, w.owner, true},
		{"an editor", w.ws, w.editor, true},
		{"a member", w.ws, w.member, false},
		{"an outsider", w.ws, w.outsider, false},
		{"the owner, with another workspace", w.otherWS, w.owner, false},
	} {
		if _, err := q.LockGroup(ctx, db.LockGroupParams{ID: w.group, WorkspaceID: tt.workspaceID, UserID: tt.userID}); (err == nil) != tt.finds {
			t.Errorf("LockGroup by %s: got %v, want found: %v", tt.label, err, tt.finds)
		}
		n, err := q.RenameGroup(ctx, db.RenameGroupParams{ID: w.group, WorkspaceID: tt.workspaceID, UserID: tt.userID, Name: tt.label})
		if err != nil || (n == 1) != tt.finds {
			t.Errorf("RenameGroup by %s: %d rows, %v; want renamed: %v", tt.label, n, err, tt.finds)
		}
	}
	for _, userID := range []int64{w.member, w.outsider} {
		if n, err := q.DeleteGroup(ctx, db.DeleteGroupParams{ID: w.group, WorkspaceID: w.ws, UserID: userID}); err != nil || n != 0 {
			t.Errorf("DeleteGroup by user %d: %d rows, %v; want none", userID, n, err)
		}
	}
	if countRows(t, tx, "resource_groups", "id", w.group) != 1 {
		t.Error("a refused delete deleted the group")
	}
}

// AddResourceToGroup adds a resource of the group's own workspace once; a
// second add, and a resource of another workspace, add no row.
// LockResourceInWorkspace finds a resource only in its own workspace.
func TestAddResourceToGroupWithPostgres(t *testing.T) {
	tx := testTx(t)
	q := db.New(tx)
	ctx := context.Background()
	w := newRoleWorkspace(t, q)
	mine, foreign := newResource(t, tx, w.ws, "a.pdf"), newResource(t, tx, w.otherWS, "f.pdf")

	for _, tt := range []struct {
		label    string
		resource int64
		want     int64
	}{
		{"a resource of the workspace", mine, 1},
		{"the same again", mine, 0},
		{"another workspace's", foreign, 0},
	} {
		if n, err := q.AddResourceToGroup(ctx, db.AddResourceToGroupParams{GroupID: w.group, ResourceID: tt.resource}); err != nil || n != tt.want {
			t.Errorf("%s: %d rows, %v; want %d", tt.label, n, err, tt.want)
		}
	}
	if got := itemsOf(t, tx, w.group); !slices.Equal(got, []int64{mine}) {
		t.Errorf("the group holds %v, want %v", got, []int64{mine})
	}

	if id, err := q.LockResourceInWorkspace(ctx, db.LockResourceInWorkspaceParams{ID: mine, WorkspaceID: w.ws}); err != nil || id != mine {
		t.Errorf("LockResourceInWorkspace of a resource of the workspace: got %d, %v", id, err)
	}
	if _, err := q.LockResourceInWorkspace(ctx, db.LockResourceInWorkspaceParams{ID: foreign, WorkspaceID: w.ws}); !errors.Is(err, pgx.ErrNoRows) {
		t.Errorf("LockResourceInWorkspace of another workspace's resource: got %v, want no rows", err)
	}
}

// Deleting a group deletes its items, not its resources. Deleting a resource
// takes it out of every group (ON DELETE CASCADE).
func TestDeletesWithPostgres(t *testing.T) {
	tx := testTx(t)
	q := db.New(tx)
	ctx := context.Background()
	w := newRoleWorkspace(t, q)
	other := newGroup(t, q, w.ws, "Week 2")
	a, b := newResource(t, tx, w.ws, "a.pdf"), newResource(t, tx, w.ws, "b.pdf")
	for _, g := range []int64{w.group, other} {
		for _, r := range []int64{a, b} {
			if _, err := q.AddResourceToGroup(ctx, db.AddResourceToGroupParams{GroupID: g, ResourceID: r}); err != nil {
				t.Fatal(err)
			}
		}
	}

	if n, err := q.DeleteGroup(ctx, db.DeleteGroupParams{ID: w.group, WorkspaceID: w.ws, UserID: w.editor}); err != nil || n != 1 {
		t.Fatalf("DeleteGroup by the editor: %d rows, %v; want 1", n, err)
	}
	if countRows(t, tx, "resource_group_items", "group_id", w.group) != 0 || countRows(t, tx, "resources", "workspace_id", w.ws) != 2 {
		t.Error("the deleted group left items behind, or took resources with it")
	}

	if _, err := tx.Exec(ctx, "DELETE FROM resources WHERE id = $1", a); err != nil {
		t.Fatal(err)
	}
	if got := itemsOf(t, tx, other); !slices.Equal(got, []int64{b}) {
		t.Errorf("after deleting a, Week 2 holds %v, want %v", got, []int64{b})
	}
}
