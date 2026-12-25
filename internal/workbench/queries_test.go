package workbench

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/aytan04/studya/internal/db"
	"github.com/aytan04/studya/internal/testutil"
	"github.com/aytan04/studya/internal/workspace"
)

// These tests check the SQL of queries/workbenches.sql on a real, migrated
// database (repository_test.go checks the repository on it). They run only
// when TEST_DATABASE_URL is set (make test-db sets it to DATABASE_URL).
// Their rows come from package testutil: in testutil.Tx, which is rolled
// back when the test ends, or on the pool (testutil.DB), where the users
// that testutil made are deleted when the test ends, and with them the
// rest.

// newWorkbench creates a workbench named name in the workspace, made by
// createdByID, and returns its id.
func newWorkbench(t *testing.T, conn db.DBTX, workspaceID, createdByID int64, name string) int64 {
	t.Helper()
	return testutil.NewWorkbench(t, conn, workspaceID, func(wb *db.Workbench) {
		wb.Name, wb.CreatedByID = name, &createdByID
	}).ID
}

// The internal columns newResource fills in. No answer may hold them.
const (
	secretPath     = "/srv/uploads/secret-path.pdf"
	secretGemini   = "files/secret-gemini-file"
	secretURI      = "https://generativelanguage.example/secret-uri"
	secretHTML     = "<p>secret extracted text</p>"
	resourceStatus = "done"
)

// newResource inserts a resource of the workspace named name, a PDF of 2048
// bytes with every internal column filled in, and returns its id.
func newResource(t *testing.T, conn db.DBTX, workspaceID int64, name string) int64 {
	t.Helper()
	gemini, uri, html := secretGemini, secretURI, secretHTML
	return testutil.NewResource(t, conn, workspaceID, resourceStatus, func(r *db.Resource) {
		r.OriginalName, r.FilePath, r.MimeType, r.SizeBytes = name, secretPath, "application/pdf", 2048
		r.GeminiFileName, r.GeminiFileUri, r.ContentHtml = &gemini, &uri, &html
	}).ID
}

// linked returns the ids of the resources linked to the workbench, in order.
func linked(t *testing.T, conn db.DBTX, workbenchID int64) []int64 {
	t.Helper()
	rows, err := conn.Query(context.Background(), "SELECT resource_id FROM workbench_resources WHERE workbench_id = $1 ORDER BY resource_id", workbenchID)
	if err != nil {
		t.Fatal(err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil {
		t.Fatal(err)
	}
	return ids
}

// sorted returns a sorted copy of ids.
func sorted(ids ...int64) []int64 {
	return slices.Sorted(slices.Values(ids))
}

// roleWorkspace is a workspace with an owner, an editor and a member, and a
// workbench in it; and an outsider, who owns a workspace of their own.
type roleWorkspace struct {
	ws, otherWS                     int64
	owner, editor, member, outsider int64
	workbench                       int64
}

func newRoleWorkspace(t *testing.T, conn db.DBTX) roleWorkspace {
	t.Helper()
	w := roleWorkspace{
		owner:    testutil.NewUser(t, conn).ID,
		editor:   testutil.NewUser(t, conn).ID,
		member:   testutil.NewUser(t, conn).ID,
		outsider: testutil.NewUser(t, conn).ID,
	}
	w.ws = testutil.NewWorkspace(t, conn, w.owner).ID
	testutil.AddMember(t, conn, w.ws, w.editor, string(workspace.RoleEditor))
	testutil.AddMember(t, conn, w.ws, w.member, string(workspace.RoleMember))
	w.otherWS = testutil.NewWorkspace(t, conn, w.outsider).ID
	w.workbench = newWorkbench(t, conn, w.ws, w.owner, "Cells")
	return w
}

// GetWorkbenchForUser finds the workbench with the role of each member. For
// an outsider, even one who owns another workspace, and for an id that does
// not exist, it finds nothing, in the same way.
func TestGetWorkbenchForUserWithPostgres(t *testing.T) {
	tx := testutil.Tx(t)
	q := db.New(tx)
	ctx := context.Background()
	w := newRoleWorkspace(t, tx)

	for user, want := range map[int64]workspace.Role{w.owner: workspace.RoleOwner, w.editor: workspace.RoleEditor, w.member: workspace.RoleMember} {
		got, err := q.GetWorkbenchForUser(ctx, db.GetWorkbenchForUserParams{ID: w.workbench, UserID: user})
		if err != nil || got.Role != string(want) || got.ID != w.workbench || got.WorkspaceID != w.ws || got.Name != "Cells" {
			t.Errorf("user %d: got %+v, %v; want workbench %d with the role %s", user, got, err, w.workbench, want)
		}
	}
	for label, p := range map[string]db.GetWorkbenchForUserParams{
		"an outsider":       {ID: w.workbench, UserID: w.outsider},
		"no such workbench": {ID: w.workbench + 1_000_000, UserID: w.owner},
	} {
		if _, err := q.GetWorkbenchForUser(ctx, p); !errors.Is(err, pgx.ErrNoRows) {
			t.Errorf("%s: got %v, want pgx.ErrNoRows", label, err)
		}
	}
}

// The queries that change a workbench check the role again: they find it
// only in its own workspace, and only for its owner or an editor. So even
// with a bug in Go a member, an outsider, or the owner of another workspace
// changes nothing.
func TestWritesCheckTheRoleInSQLWithPostgres(t *testing.T) {
	tx := testutil.Tx(t)
	q := db.New(tx)
	ctx := context.Background()
	w := newRoleWorkspace(t, tx)

	type who struct{ workspaceID, userID int64 }
	refused := map[string]who{
		"a member":                       {w.ws, w.member},
		"an outsider":                    {w.ws, w.outsider},
		"the owner of another workspace": {w.otherWS, w.outsider},
		"the owner, naming another":      {w.otherWS, w.owner},
	}
	for label, p := range refused {
		if _, err := q.RenameWorkbench(ctx, db.RenameWorkbenchParams{ID: w.workbench, WorkspaceID: p.workspaceID, UserID: p.userID, Name: "Hacked"}); !errors.Is(err, pgx.ErrNoRows) {
			t.Errorf("rename by %s: got %v, want pgx.ErrNoRows", label, err)
		}
		if n, err := q.DeleteWorkbench(ctx, db.DeleteWorkbenchParams{ID: w.workbench, WorkspaceID: p.workspaceID, UserID: p.userID}); err != nil || n != 0 {
			t.Errorf("delete by %s: deleted %d, %v; want 0", label, n, err)
		}
		if _, err := q.LockWorkbench(ctx, db.LockWorkbenchParams{ID: w.workbench, WorkspaceID: p.workspaceID, UserID: p.userID}); !errors.Is(err, pgx.ErrNoRows) {
			t.Errorf("lock by %s: got %v, want pgx.ErrNoRows", label, err)
		}
	}
	got, err := q.GetWorkbenchForUser(ctx, db.GetWorkbenchForUserParams{ID: w.workbench, UserID: w.owner})
	if err != nil || got.Name != "Cells" {
		t.Fatalf("after the refused writes: got %+v, %v; want Cells, unchanged", got, err)
	}

	// An editor may: the lock, a rename (with the resource count), a delete.
	if id, err := q.LockWorkbench(ctx, db.LockWorkbenchParams{ID: w.workbench, WorkspaceID: w.ws, UserID: w.editor}); err != nil || id != w.workbench {
		t.Errorf("lock by the editor: got %d, %v", id, err)
	}
	if _, err := q.LinkWorkbenchResources(ctx, db.LinkWorkbenchResourcesParams{WorkbenchID: w.workbench, ResourceIds: []int64{newResource(t, tx, w.ws, "a.pdf")}, WorkspaceID: w.ws}); err != nil {
		t.Fatal(err)
	}
	renamed, err := q.RenameWorkbench(ctx, db.RenameWorkbenchParams{ID: w.workbench, WorkspaceID: w.ws, UserID: w.editor, Name: "Genetics"})
	if err != nil || renamed.Name != "Genetics" || renamed.ResourceCount != 1 {
		t.Errorf("rename by the editor: got %+v, %v; want Genetics, with 1 resource", renamed, err)
	}
	if n, err := q.DeleteWorkbench(ctx, db.DeleteWorkbenchParams{ID: w.workbench, WorkspaceID: w.ws, UserID: w.editor}); err != nil || n != 1 {
		t.Errorf("delete by the editor: deleted %d, %v; want 1", n, err)
	}
}

// ListWorkbenches lists one workspace's workbenches, the most recently
// updated first, and by id when two were updated at the same moment, each with
// its resource count.
func TestListWorkbenchesWithPostgres(t *testing.T) {
	tx := testutil.Tx(t)
	q := db.New(tx)
	ctx := context.Background()
	w := newRoleWorkspace(t, tx)

	// The trigger sets updated_at only on UPDATE, so an INSERT can date one
	// back. Within the transaction, now() is the same moment for the others.
	var older int64
	if err := tx.QueryRow(ctx, "INSERT INTO workbenches (workspace_id, name, updated_at) VALUES ($1, 'Older', now() - interval '1 hour') RETURNING id", w.ws).Scan(&older); err != nil {
		t.Fatal(err)
	}
	newer := newWorkbench(t, tx, w.ws, w.editor, "Newer")
	newWorkbench(t, tx, w.otherWS, w.outsider, "Not listed")
	a, b := newResource(t, tx, w.ws, "a.pdf"), newResource(t, tx, w.ws, "b.pdf")
	if _, err := q.LinkWorkbenchResources(ctx, db.LinkWorkbenchResourcesParams{WorkbenchID: w.workbench, ResourceIds: []int64{a, b}, WorkspaceID: w.ws}); err != nil {
		t.Fatal(err)
	}

	rows, err := q.ListWorkbenches(ctx, w.ws)
	if err != nil {
		t.Fatal(err)
	}
	var ids, counts []int64
	for _, r := range rows {
		ids, counts = append(ids, r.ID), append(counts, r.ResourceCount)
	}
	if want := []int64{newer, w.workbench, older}; !slices.Equal(ids, want) || !slices.Equal(counts, []int64{0, 2, 0}) {
		t.Errorf("got the ids %v with the counts %v; want %v with [0 2 0]", ids, counts, want)
	}
}

// ListWorkbenchResources lists the linked resources only, by name and then
// by id, with the public columns.
func TestListWorkbenchResourcesWithPostgres(t *testing.T) {
	tx := testutil.Tx(t)
	q := db.New(tx)
	ctx := context.Background()
	w := newRoleWorkspace(t, tx)
	b, a1, a2 := newResource(t, tx, w.ws, "b.pdf"), newResource(t, tx, w.ws, "a.pdf"), newResource(t, tx, w.ws, "a.pdf")
	newResource(t, tx, w.ws, "not linked.pdf")
	if _, err := q.LinkWorkbenchResources(ctx, db.LinkWorkbenchResourcesParams{WorkbenchID: w.workbench, ResourceIds: []int64{b, a2, a1}, WorkspaceID: w.ws}); err != nil {
		t.Fatal(err)
	}

	rows, err := q.ListWorkbenchResources(ctx, w.workbench)
	if err != nil {
		t.Fatal(err)
	}
	var ids []int64
	for _, r := range rows {
		ids = append(ids, r.ID)
		if r.MimeType != "application/pdf" || r.SizeBytes != 2048 || r.ExtractionStatus != resourceStatus || r.CreatedAt.IsZero() {
			t.Errorf("got %+v, want the resource's columns", r)
		}
	}
	if want := []int64{a1, a2, b}; !slices.Equal(ids, want) {
		t.Errorf("got %v, want %v: a.pdf twice by id, then b.pdf", ids, want)
	}
}

// LinkWorkbenchResources links only resources of the workspace, and says how
// many it linked: an id of another workspace, or of no resource, links
// nothing. An id that comes twice is linked once, so the service must remove
// repeats before it compares the count.
func TestLinkWorkbenchResourcesWithPostgres(t *testing.T) {
	tx := testutil.Tx(t)
	q := db.New(tx)
	ctx := context.Background()
	w := newRoleWorkspace(t, tx)
	a, b := newResource(t, tx, w.ws, "a.pdf"), newResource(t, tx, w.ws, "b.pdf")
	foreign := newResource(t, tx, w.otherWS, "foreign.pdf")

	for _, tt := range []struct {
		label string
		ids   []int64
		want  []int64
	}{
		{"two of the workspace", []int64{b, a}, sorted(a, b)},
		{"one twice", []int64{a, a}, []int64{a}},
		{"one of another workspace", []int64{a, foreign}, []int64{a}},
		{"one that does not exist", []int64{a, foreign + 1_000_000}, []int64{a}},
		{"none", []int64{}, nil},
	} {
		if err := q.ClearWorkbenchResources(ctx, w.workbench); err != nil {
			t.Fatal(err)
		}
		n, err := q.LinkWorkbenchResources(ctx, db.LinkWorkbenchResourcesParams{WorkbenchID: w.workbench, ResourceIds: tt.ids, WorkspaceID: w.ws})
		if got := linked(t, tx, w.workbench); err != nil || n != int64(len(tt.want)) || !slices.Equal(got, tt.want) {
			t.Errorf("%s: linked %d (%v), %v; want %v", tt.label, n, got, err, tt.want)
		}
	}
}
