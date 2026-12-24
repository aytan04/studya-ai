package resource

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/aytan04/studya/internal/db"
	"github.com/aytan04/studya/internal/storage"
)

// These tests send HTTP requests through the whole stack, to Postgres and the
// disk and back. Like queries_test.go, they run only when TEST_DATABASE_URL
// is set.

// What Day 10 is for, the whole way: the editor uploads a PDF, and both the
// row and the file are there. The member sees it, and no answer says where
// the file is. A PNG named .pdf leaves nothing. The member may not delete it;
// the editor deletes it, and the row, the file and its links are all gone.
func TestResourcesWithPostgres(t *testing.T) {
	tx := testTx(t)
	q := db.New(tx)
	ctx := context.Background()
	w := newRoleWorkspace(t, q)
	api := newTestAPI(t, NewRepository(tx))
	query := fmt.Sprintf("workspaceId=%d", w.ws)
	content := pdfFile + strings.Repeat("x", 5000)

	status, body := api.upload(t, w.editor, query, formPart{field: "file", filename: "Cells.pdf", content: content})
	if status != http.StatusCreated {
		t.Fatalf("the editor uploads: got %d %s, want 201", status, body)
	}
	var created success[ResourceResponse]
	decode(t, body, &created)
	r := created.Data
	if r.WorkspaceID != w.ws || r.OriginalName != "Cells.pdf" || r.SizeBytes != int64(len(content)) || r.UploadedByID == nil || *r.UploadedByID != w.editor {
		t.Errorf("the editor uploads: got %+v", r)
	}

	// The row holds the key, a path inside the storage, not one on the server;
	// the file under it holds every byte.
	var key string
	if err := tx.QueryRow(ctx, "SELECT file_path FROM resources WHERE id = $1", r.ID).Scan(&key); err != nil {
		t.Fatal(err)
	}
	if !regexp.MustCompile(fmt.Sprintf(`^%d/[0-9a-f-]{36}\.pdf$`, w.ws)).MatchString(key) || filepath.IsAbs(key) {
		t.Errorf("file_path is %q, want <workspace id>/<uuid>.pdf", key)
	}
	if stored := readFile(t, api.files, key); stored != content {
		t.Errorf("the file holds %d bytes, not the %d uploaded", len(stored), len(content))
	}

	// The member lists it. Neither answer says where the file is.
	status, listed := api.call(t, w.member, http.MethodGet, "/resources?"+query, "", nil)
	var list success[[]ResourceResponse]
	decode(t, listed, &list)
	if status != http.StatusOK || len(list.Data) != 1 || list.Data[0].ID != r.ID {
		t.Errorf("the member lists: got %d %s, want the one resource", status, listed)
	}
	for label, answer := range map[string][]byte{"the upload": body, "the list": listed} {
		for _, secret := range []string{"filePath", key, filepath.Base(key), api.files.Root()} {
			if strings.Contains(string(answer), secret) {
				t.Errorf("%s holds %q: %s", label, secret, answer)
			}
		}
	}

	// A PNG named .pdf is refused, and leaves no row and no file.
	status, body = api.upload(t, w.editor, query, formPart{field: "file", filename: "cell.pdf", content: pngFile})
	wantFailure(t, "a PNG named .pdf", status, body, http.StatusUnsupportedMediaType, "Unsupported file type. Allowed: PDF, PNG, JPG, WEBP, TXT, MD", "")
	if n := countRows(t, tx, "resources", "workspace_id", w.ws); n != 1 || len(filesOf(t, api.files, w.ws)) != 1 {
		t.Errorf("after the PNG: %d rows and the files %v, want the PDF alone", n, filesOf(t, api.files, w.ws))
	}

	// Its links to a workbench and a group go with it; the member may not
	// delete it, the editor may.
	var workbench, group int64
	if err := tx.QueryRow(ctx, "INSERT INTO workbenches (workspace_id, name) VALUES ($1, 'Cells') RETURNING id", w.ws).Scan(&workbench); err != nil {
		t.Fatal(err)
	}
	if err := tx.QueryRow(ctx, "INSERT INTO resource_groups (workspace_id, name) VALUES ($1, 'Week 1') RETURNING id", w.ws).Scan(&group); err != nil {
		t.Fatal(err)
	}
	link(t, tx, workbench, group, r.ID)
	path := fmt.Sprintf("/resources/%d", r.ID)
	status, body = api.call(t, w.member, http.MethodDelete, path, "", nil)
	wantFailure(t, "the member deletes", status, body, http.StatusForbidden, "You don't have permission to do this", "")
	if status, body = api.call(t, w.editor, http.MethodDelete, path, "", nil); status != http.StatusOK {
		t.Fatalf("the editor deletes: got %d %s, want 200", status, body)
	}
	for _, c := range []struct{ table, column string }{
		{"resources", "id"}, {"workbench_resources", "resource_id"}, {"resource_group_items", "resource_id"},
	} {
		if n := countRows(t, tx, c.table, c.column, r.ID); n != 0 {
			t.Errorf("after the delete, %d rows of %s, want 0", n, c.table)
		}
	}
	if _, err := api.files.Open(ctx, key); !errors.Is(err, storage.ErrNotFound) {
		t.Errorf("after the delete, opening the file gave %v, want storage.ErrNotFound", err)
	}
	status, body = api.call(t, w.editor, http.MethodDelete, path, "", nil)
	wantFailure(t, "deleted again", status, body, http.StatusNotFound, "Resource not found", "")
}

// When the row cannot be inserted (here the connection drops at
// CreateResource), the upload is a 500 and its file goes again: none stays on
// the disk without a row.
func TestUploadLeavesNoFileWhenTheInsertFailsWithPostgres(t *testing.T) {
	tx := testTx(t)
	w := newRoleWorkspace(t, db.New(tx))
	api := newTestAPI(t, NewRepository(failOn{tx, "CreateResource"}))

	status, body := api.upload(t, w.editor, fmt.Sprintf("workspaceId=%d", w.ws), formPart{field: "file", filename: "a.pdf", content: pdfFile})
	if status != http.StatusInternalServerError {
		t.Errorf("got %d %s, want 500", status, body)
	}
	if n := countRows(t, tx, "resources", "workspace_id", w.ws); n != 0 {
		t.Errorf("%d rows, want none", n)
	}
	if left := filesOf(t, api.files, w.ws); len(left) != 0 {
		t.Errorf("the storage holds %v, want nothing", left)
	}
}
