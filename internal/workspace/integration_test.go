package workspace

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/aytan04/studya/internal/db"
	"github.com/aytan04/studya/internal/storage"
)

// These are the most important tests of the workspaces: the whole API, from
// the HTTP request through RequireAuth, the service and the repository to the
// database and back, with two users, A and B. Like queries_test.go, they run
// only when TEST_DATABASE_URL is set.

// The access rules, step by step, as B goes from outsider to member to
// editor, and what A's delete takes with it.
//
// This test runs on the pool and commits for real, so that "the same
// transaction" below means what it does in the app. In testTx, all runs in one
// session, where even an insert made outside WithTx's transaction would land
// in its savepoint. Deleting A and B when it ends deletes all it made.
func TestWorkspaceAccessWithPostgres(t *testing.T) {
	pool := testPool(t)
	q := db.New(pool)
	ctx := context.Background()
	api := newTestAPI(t, NewRepository(pool))
	a, b := committedUser(t, pool), committedUser(t, pool)

	// A creates a workspace, and A's member row, role owner, comes with it from
	// the same transaction: xmin, the id of the transaction that wrote a row,
	// is the same on both.
	var created success[WorkspaceResponse]
	decode(t, api.expect(t, "A creates", a, http.MethodPost, "/workspaces", `{"name":"Biology"}`, http.StatusCreated), &created)
	id := created.Data.ID
	var role string
	var sameTx bool
	err := pool.QueryRow(ctx, `SELECT m.role, m.xmin = w.xmin FROM workspaces w
		JOIN workspace_members m ON m.workspace_id = w.id
		WHERE w.id = $1 AND m.user_id = $2`, id, a).Scan(&role, &sameTx)
	if err != nil {
		t.Fatalf("A's member row: %v", err)
	}
	if role != "owner" || !sameTx {
		t.Errorf("A's member row: role %q, written with the workspace: %v; want owner, true", role, sameTx)
	}

	// B lists workspaces, and A's is not among them.
	var list success[[]WorkspaceResponse]
	decode(t, api.expect(t, "B lists", b, http.MethodGet, "/workspaces", "", http.StatusOK), &list)
	if list.Data == nil || len(list.Data) != 0 {
		t.Errorf("B lists: got %+v, want []", list.Data)
	}

	ws := fmt.Sprintf("/workspaces/%d", id)

	// B is not a member: to B, the workspace does not exist.
	api.expect(t, "outsider B, overview", b, http.MethodGet, ws+"/overview", "", http.StatusNotFound)
	api.expect(t, "outsider B, rename", b, http.MethodPatch, ws, `{"name":"Mine"}`, http.StatusNotFound)
	api.expect(t, "outsider B, delete", b, http.MethodDelete, ws, "", http.StatusNotFound)

	// B is added as a member: B may look, and change nothing.
	addMember(t, q, id, b, RoleMember)
	api.expect(t, "member B, overview", b, http.MethodGet, ws+"/overview", "", http.StatusOK)
	api.expect(t, "member B, rename", b, http.MethodPatch, ws, `{"name":"Mine"}`, http.StatusForbidden)
	api.expect(t, "member B, delete", b, http.MethodDelete, ws, "", http.StatusForbidden)

	// B becomes an editor: B may rename it, and still not delete it.
	if _, err := pool.Exec(ctx, "UPDATE workspace_members SET role = 'editor' WHERE workspace_id = $1 AND user_id = $2", id, b); err != nil {
		t.Fatal(err)
	}
	var renamed success[WorkspaceResponse]
	decode(t, api.expect(t, "editor B, rename", b, http.MethodPatch, ws, `{"name":"Cells"}`, http.StatusOK), &renamed)
	if renamed.Data.Name != "Cells" || renamed.Data.Role != RoleEditor {
		t.Errorf("editor B, rename: got %+v, want Cells, as an editor", renamed.Data)
	}
	api.expect(t, "editor B, delete", b, http.MethodDelete, ws, "", http.StatusForbidden)

	// Called directly, with no Require before it, the delete query still
	// refuses B: its check in SQL works on its own.
	n, err := q.DeleteWorkspaceByOwner(ctx, db.DeleteWorkspaceByOwnerParams{ID: id, OwnerID: b})
	if err != nil || n != 0 {
		t.Errorf("DeleteWorkspaceByOwner with B as the owner: %d rows, %v; want 0", n, err)
	}

	// A deletes it, and ON DELETE CASCADE takes everything in it along. The
	// resource's file is in the storage, and goes too. B's own workspace has
	// a file in the same storage, which must stay.
	wb := insertID(t, pool, "INSERT INTO workbenches (workspace_id, name) VALUES ($1, 'Cells') RETURNING id", id)
	insertID(t, pool, "INSERT INTO questions (workbench_id, type, text, correct_answer) VALUES ($1, 'true_false', 'Cells have walls', 'false') RETURNING id", wb)
	saveFile := func(workspaceID int64) string {
		t.Helper()
		key := storage.NewKey(workspaceID, ".pdf")
		if _, err := api.files.Save(ctx, key, strings.NewReader("%PDF-1.7"), 100); err != nil {
			t.Fatal(err)
		}
		insertID(t, pool, "INSERT INTO resources (workspace_id, original_name, file_path, mime_type, size_bytes) VALUES ($1, 'cells.pdf', $2, 'application/pdf', 8) RETURNING id", workspaceID, key)
		return key
	}
	key := saveFile(id)
	keyOfB := saveFile(newWorkspace(t, q, b))
	insertID(t, pool, "INSERT INTO quizzes (workspace_id, title) VALUES ($1, 'Cells quiz') RETURNING id", id)
	var deleted success[map[string]string]
	decode(t, api.expect(t, "owner A, delete", a, http.MethodDelete, ws, "", http.StatusOK), &deleted)
	if deleted.Data["message"] != "Workspace deleted" {
		t.Errorf("owner A, delete: got %+v, want the message Workspace deleted", deleted.Data)
	}
	for _, c := range []struct {
		table, column string
		id            int64
	}{
		{"workspaces", "id", id},
		{"workspace_members", "workspace_id", id},
		{"workbenches", "workspace_id", id},
		{"questions", "workbench_id", wb},
		{"resources", "workspace_id", id},
		{"quizzes", "workspace_id", id},
	} {
		var left int64
		if err := pool.QueryRow(ctx, "SELECT count(*) FROM "+c.table+" WHERE "+c.column+" = $1", c.id).Scan(&left); err != nil {
			t.Fatal(err)
		}
		if left != 0 {
			t.Errorf("after the delete, %d rows of %s are left, want 0", left, c.table)
		}
	}
	if _, err := api.files.Open(ctx, key); !errors.Is(err, storage.ErrNotFound) {
		t.Errorf("after the delete, opening the resource's file gave %v, want storage.ErrNotFound", err)
	}
	if f, err := api.files.Open(ctx, keyOfB); err != nil {
		t.Errorf("after A's delete, B's file is gone too: %v", err)
	} else {
		f.Close()
	}
	api.expect(t, "A's overview after the delete", a, http.MethodGet, ws+"/overview", "", http.StatusNotFound)
}

// The overview counts what is in the workspace, and lists its newest activity
// first, 10 items at most.
func TestOverviewWithPostgres(t *testing.T) {
	tx := testTx(t)
	q := db.New(tx)
	api := newTestAPI(t, NewRepository(tx))
	a, b := newUser(t, q), newUser(t, q)
	id := newWorkspace(t, q, a)
	addMember(t, q, id, b, RoleMember)
	at := func(minute int) time.Time { return time.Date(2026, 12, 20, 9, minute, 0, 0, time.UTC) }

	wb := insertID(t, tx, "INSERT INTO workbenches (workspace_id, name, created_at) VALUES ($1, 'Cells', $2) RETURNING id", id, at(1))
	insertID(t, tx, "INSERT INTO workbenches (workspace_id, name, created_at) VALUES ($1, 'Genes', $2) RETURNING id", id, at(2))
	res := insertID(t, tx, "INSERT INTO resources (workspace_id, original_name, file_path, mime_type, size_bytes, created_at) VALUES ($1, 'cells.pdf', 'uploads/cells.pdf', 'application/pdf', 1, $2) RETURNING id", id, at(3))
	for range 3 {
		insertID(t, tx, "INSERT INTO questions (workbench_id, type, text, correct_answer) VALUES ($1, 'true_false', 'Cells have walls', 'false') RETURNING id", wb)
	}
	// Nine quizzes, newer than all the rest, make 12 things to list: the list
	// must stop at 10.
	var quizzes []int64
	for i := range 9 {
		quizzes = append(quizzes, insertID(t, tx, "INSERT INTO quizzes (workspace_id, title, created_at) VALUES ($1, 'Quiz', $2) RETURNING id", id, at(4+i)))
	}

	var got success[OverviewResponse]
	decode(t, api.expect(t, "member B, overview", b, http.MethodGet, fmt.Sprintf("/workspaces/%d/overview", id), "", http.StatusOK), &got)
	if want := (CountsResponse{Members: 2, Workbenches: 2, Resources: 1, Questions: 3, Quizzes: 9}); got.Data.Counts != want {
		t.Errorf("counts: got %+v, want %+v", got.Data.Counts, want)
	}

	// Newest first: the quizzes, then the resource. The two workbenches, the
	// oldest of all, do not make the 10.
	activity := got.Data.RecentActivity
	if len(activity) > 10 {
		t.Errorf("recent activity: got %d items, want 10 at most", len(activity))
	}
	var want, items []string
	for _, quiz := range slices.Backward(quizzes) {
		want = append(want, fmt.Sprintf("quiz %d", quiz))
	}
	want = append(want, fmt.Sprintf("resource %d", res))
	for i, item := range activity {
		items = append(items, fmt.Sprintf("%s %d", item.Type, item.ID))
		if i > 0 && !item.CreatedAt.Before(activity[i-1].CreatedAt) {
			t.Errorf("recent activity: item %d is not older than the one before it", i)
		}
	}
	if !slices.Equal(items, want) {
		t.Errorf("recent activity: got %v, want %v", items, want)
	}
}
