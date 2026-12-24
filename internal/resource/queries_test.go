package resource

import (
	"context"
	"crypto/rand"
	"errors"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/aytan04/studya/internal/database"
	"github.com/aytan04/studya/internal/db"
	"github.com/aytan04/studya/internal/workspace"
)

// These tests check the SQL of queries/resources.sql on a real, migrated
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

// committedUser creates a user for a test that commits for real (on
// testPool), and deletes them when the test ends, which deletes their
// workspaces, and all in them, too.
func committedUser(t *testing.T, pool *pgxpool.Pool) int64 {
	t.Helper()
	id := newUser(t, db.New(pool))
	t.Cleanup(func() { _, _ = pool.Exec(context.Background(), "DELETE FROM users WHERE id = $1", id) })
	return id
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

// roleWorkspace is a workspace with an owner, an editor and a member; and an
// outsider, who owns a workspace of their own.
type roleWorkspace struct {
	ws, otherWS                     int64
	owner, editor, member, outsider int64
}

func newRoleWorkspace(t *testing.T, q *db.Queries) roleWorkspace {
	t.Helper()
	w := roleWorkspace{owner: newUser(t, q), editor: newUser(t, q), member: newUser(t, q), outsider: newUser(t, q)}
	w.ws = newWorkspace(t, q, w.owner)
	joinAs(t, q, w.ws, w.editor, workspace.RoleEditor)
	joinAs(t, q, w.ws, w.member, workspace.RoleMember)
	w.otherWS = newWorkspace(t, q, w.outsider)
	return w
}

// insertResource inserts a resource with CreateResource, with key as its
// file_path, uploaded by userID.
func insertResource(t *testing.T, q *db.Queries, workspaceID, userID int64, name, key string) db.CreateResourceRow {
	t.Helper()
	row, err := q.CreateResource(context.Background(), db.CreateResourceParams{
		WorkspaceID: workspaceID, UploadedByID: userID, OriginalName: name, FilePath: key,
		MimeType: "application/pdf", SizeBytes: 2048, ExtractionStatus: statusPending,
	})
	if err != nil {
		t.Fatal(err)
	}
	return row
}

// link links the resource to the workbench and puts it in the group.
func link(t *testing.T, conn db.DBTX, workbenchID, groupID, resourceID int64) {
	t.Helper()
	ctx := context.Background()
	if _, err := conn.Exec(ctx, "INSERT INTO workbench_resources (workbench_id, resource_id) VALUES ($1, $2)", workbenchID, resourceID); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec(ctx, "INSERT INTO resource_group_items (group_id, resource_id) VALUES ($1, $2)", groupID, resourceID); err != nil {
		t.Fatal(err)
	}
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

// The rows the queries give have no field for an internal column, so no
// answer built from them can hold one. (This one needs no database.)
func TestRowsHoldNoInternalColumns(t *testing.T) {
	for _, row := range []reflect.Type{
		reflect.TypeFor[db.ListResourcesRow](),
		reflect.TypeFor[db.CreateResourceRow](),
		reflect.TypeFor[db.GetResourceForUserRow](),
		reflect.TypeFor[ResourceResponse](),
	} {
		for _, internal := range []string{"FilePath", "GeminiFileName", "GeminiFileUri", "GeminiExpiresAt", "ContentHtml"} {
			if _, ok := row.FieldByName(internal); ok {
				t.Errorf("%s has the field %s", row.Name(), internal)
			}
		}
	}
	// The content's row and answer hold the text, but never where the file
	// is, or the Gemini copy: ai_ready is worked out in the query.
	for _, row := range []reflect.Type{
		reflect.TypeFor[db.GetResourceContentForUserRow](),
		reflect.TypeFor[ContentResponse](),
	} {
		for _, internal := range []string{"FilePath", "GeminiFileName", "GeminiFileUri", "GeminiExpiresAt"} {
			if _, ok := row.FieldByName(internal); ok {
				t.Errorf("%s has the field %s", row.Name(), internal)
			}
		}
	}
}

// GetResourceContentForUser finds the resource for a member, with their role,
// and works out ai_ready from the Gemini copy: no copy, an expired one, a
// live one. For a user who is not in the workspace, there is no row.
func TestGetResourceContentForUserWithPostgres(t *testing.T) {
	tx := testTx(t)
	q := db.New(tx)
	ctx := context.Background()
	w := newRoleWorkspace(t, q)
	r := insertResource(t, q, w.ws, w.editor, "cells.pdf", "1/cells.pdf")
	if _, err := tx.Exec(ctx, "UPDATE resources SET extraction_status = 'failed', extraction_error = $2, content_html = '<p>x</p>' WHERE id = $1",
		r.ID, reasonUnreadable); err != nil {
		t.Fatal(err)
	}
	get := func(userID int64) (db.GetResourceContentForUserRow, error) {
		return q.GetResourceContentForUser(ctx, db.GetResourceContentForUserParams{ID: r.ID, UserID: userID})
	}

	got, err := get(w.member)
	if err != nil || got.ID != r.ID || got.OriginalName != "cells.pdf" || got.MimeType != "application/pdf" ||
		got.ExtractionStatus != statusFailed || deref(got.ExtractionError) != reasonUnreadable ||
		deref(got.ContentHtml) != "<p>x</p>" || got.Role != string(workspace.RoleMember) || got.AiReady {
		t.Fatalf("for the member: %+v, %v", got, err)
	}
	if _, err := get(w.outsider); !errors.Is(err, pgx.ErrNoRows) {
		t.Errorf("for the outsider: %v, want no rows", err)
	}

	name, uri := "files/abc", "https://gemini.test/files/abc"
	for _, c := range []struct {
		label   string
		expires time.Time
		want    bool
	}{
		{"an expired copy", time.Now().Add(-time.Minute), false},
		{"a live copy", time.Now().Add(time.Hour), true},
	} {
		if _, err := tx.Exec(ctx, "UPDATE resources SET gemini_file_name = $2, gemini_file_uri = $3, gemini_expires_at = $4 WHERE id = $1",
			r.ID, name, uri, c.expires); err != nil {
			t.Fatal(err)
		}
		if got, err := get(w.owner); err != nil || got.AiReady != c.want || got.Role != string(workspace.RoleOwner) {
			t.Errorf("%s: %+v, %v; want ai_ready %v", c.label, got, err, c.want)
		}
	}
}

// CreateResource stores what it gets, the key in file_path. ListResources
// gives the workspace's files newest first (by created_at, then id), and none
// of another workspace's.
func TestCreateAndListResourcesWithPostgres(t *testing.T) {
	tx := testTx(t)
	q := db.New(tx)
	ctx := context.Background()
	w := newRoleWorkspace(t, q)
	a := insertResource(t, q, w.ws, w.editor, "a.pdf", "1/a.pdf")
	b := insertResource(t, q, w.ws, w.owner, "b.pdf", "1/b.pdf")
	insertResource(t, q, w.otherWS, w.outsider, "other.pdf", "2/other.pdf")

	if a.UploadedByID == nil || *a.UploadedByID != w.editor || a.OriginalName != "a.pdf" || a.MimeType != "application/pdf" ||
		a.SizeBytes != 2048 || a.ExtractionStatus != statusPending || a.WorkspaceID != w.ws {
		t.Errorf("CreateResource gave %+v, want what it got", a)
	}
	var key string
	if err := tx.QueryRow(ctx, "SELECT file_path FROM resources WHERE id = $1", a.ID).Scan(&key); err != nil || key != "1/a.pdf" {
		t.Errorf("file_path is %q, %v; want the key 1/a.pdf", key, err)
	}

	// One transaction gives both the same now(): b is the newest by id. With a
	// later created_at, a comes first.
	ids := func() []int64 {
		rows, err := q.ListResources(ctx, w.ws)
		if err != nil {
			t.Fatal(err)
		}
		var ids []int64
		for _, r := range rows {
			ids = append(ids, r.ID)
		}
		return ids
	}
	if got := ids(); !slices.Equal(got, []int64{b.ID, a.ID}) {
		t.Errorf("listed %v, want %v", got, []int64{b.ID, a.ID})
	}
	if _, err := tx.Exec(ctx, "UPDATE resources SET created_at = created_at + interval '1 hour' WHERE id = $1", a.ID); err != nil {
		t.Fatal(err)
	}
	if got := ids(); !slices.Equal(got, []int64{a.ID, b.ID}) {
		t.Errorf("listed %v, want %v", got, []int64{a.ID, b.ID})
	}
	if n, err := q.CountResources(ctx, w.ws); err != nil || n != 2 {
		t.Errorf("CountResources = %d, %v; want 2", n, err)
	}
}

// GetResourceForUser finds the resource with each member's role. For an
// outsider, even one who owns another workspace, and for an id that does not
// exist, it finds nothing, in the same way.
func TestGetResourceForUserWithPostgres(t *testing.T) {
	tx := testTx(t)
	q := db.New(tx)
	ctx := context.Background()
	w := newRoleWorkspace(t, q)
	r := insertResource(t, q, w.ws, w.editor, "a.pdf", "1/a.pdf")

	for userID, want := range map[int64]workspace.Role{w.owner: workspace.RoleOwner, w.editor: workspace.RoleEditor, w.member: workspace.RoleMember} {
		got, err := q.GetResourceForUser(ctx, db.GetResourceForUserParams{ID: r.ID, UserID: userID})
		if err != nil || got.ID != r.ID || got.WorkspaceID != w.ws || got.Role != string(want) {
			t.Errorf("as a %s: got %+v, %v", want, got, err)
		}
	}
	for label, p := range map[string]db.GetResourceForUserParams{
		"an outsider":       {ID: r.ID, UserID: w.outsider},
		"no such resource":  {ID: r.ID + 1_000_000, UserID: w.owner},
		"no such user (-1)": {ID: r.ID, UserID: -1},
	} {
		if _, err := q.GetResourceForUser(ctx, p); !errors.Is(err, pgx.ErrNoRows) {
			t.Errorf("%s: got %v, want no rows", label, err)
		}
	}
}

// LockWorkspaceForUpload finds the workspace for its owner and editors only.
func TestLockWorkspaceForUploadWithPostgres(t *testing.T) {
	tx := testTx(t)
	q := db.New(tx)
	w := newRoleWorkspace(t, q)
	for _, tt := range []struct {
		label  string
		userID int64
		finds  bool
	}{
		{"the owner", w.owner, true},
		{"an editor", w.editor, true},
		{"a member", w.member, false},
		{"an outsider", w.outsider, false},
	} {
		id, err := q.LockWorkspaceForUpload(context.Background(), db.LockWorkspaceForUploadParams{WorkspaceID: w.ws, UserID: tt.userID})
		if tt.finds && (err != nil || id != w.ws) {
			t.Errorf("%s: got %d, %v; want the workspace", tt.label, id, err)
		}
		if !tt.finds && !errors.Is(err, pgx.ErrNoRows) {
			t.Errorf("%s: got %d, %v; want no rows", tt.label, id, err)
		}
	}
}

// DeleteResource deletes only for the owner and editors of the resource's own
// workspace, and returns the key. Its links to workbenches and groups go with
// it; the workbench and the group stay.
func TestDeleteResourceWithPostgres(t *testing.T) {
	tx := testTx(t)
	q := db.New(tx)
	ctx := context.Background()
	w := newRoleWorkspace(t, q)
	r := insertResource(t, q, w.ws, w.editor, "a.pdf", "1/a.pdf")
	var workbench, group int64
	if err := tx.QueryRow(ctx, "INSERT INTO workbenches (workspace_id, name) VALUES ($1, 'Cells') RETURNING id", w.ws).Scan(&workbench); err != nil {
		t.Fatal(err)
	}
	if err := tx.QueryRow(ctx, "INSERT INTO resource_groups (workspace_id, name) VALUES ($1, 'Week 1') RETURNING id", w.ws).Scan(&group); err != nil {
		t.Fatal(err)
	}
	link(t, tx, workbench, group, r.ID)

	for label, p := range map[string]db.DeleteResourceParams{
		"a member":             {ID: r.ID, WorkspaceID: w.ws, UserID: w.member},
		"an outsider":          {ID: r.ID, WorkspaceID: w.ws, UserID: w.outsider},
		"the wrong workspace":  {ID: r.ID, WorkspaceID: w.otherWS, UserID: w.outsider},
		"an editor, elsewhere": {ID: r.ID, WorkspaceID: w.otherWS, UserID: w.editor},
	} {
		if _, err := q.DeleteResource(ctx, p); !errors.Is(err, pgx.ErrNoRows) {
			t.Errorf("%s: got %v, want no rows", label, err)
		}
	}
	if countRows(t, tx, "resources", "id", r.ID) != 1 {
		t.Fatal("a refused delete deleted the resource")
	}

	// The delete returns the Gemini copy too, for the service to delete it.
	name, uri, expires := "files/abc-123", "https://gemini.test/files/abc-123", time.Now().Add(time.Hour).UTC().Truncate(time.Microsecond)
	if n, err := q.SaveResourceGeminiFile(ctx, db.SaveResourceGeminiFileParams{
		ID: r.ID, GeminiFileName: &name, GeminiFileUri: &uri, GeminiExpiresAt: &expires,
	}); n != 1 || err != nil {
		t.Fatalf("save a Gemini copy: %d rows, %v", n, err)
	}
	row, err := q.DeleteResource(ctx, db.DeleteResourceParams{ID: r.ID, WorkspaceID: w.ws, UserID: w.editor})
	if err != nil || row.FilePath != "1/a.pdf" || row.GeminiFileName == nil || *row.GeminiFileName != name ||
		row.GeminiExpiresAt == nil || !row.GeminiExpiresAt.Equal(expires) {
		t.Errorf("the editor's delete: got %+v, %v; want the key 1/a.pdf and the Gemini copy", row, err)
	}
	for _, c := range []struct {
		table, column string
		id            int64
		want          int64
	}{
		{"resources", "id", r.ID, 0},
		{"workbench_resources", "resource_id", r.ID, 0},
		{"resource_group_items", "resource_id", r.ID, 0},
		{"workbenches", "id", workbench, 1},
		{"resource_groups", "id", group, 1},
	} {
		if n := countRows(t, tx, c.table, c.column, c.id); n != c.want {
			t.Errorf("after the delete, %d rows of %s, want %d", n, c.table, c.want)
		}
	}
}
