package resource

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"strings"
	"testing"

	"github.com/aytan04/studya/internal/db"
	"github.com/aytan04/studya/internal/storage"
)

// The role matrix: what each role gets for each resource action. Each case
// starts from a fresh workspace, with an owner, an editor and a member in it,
// and a resource with its file; and an outsider, who owns a workspace of
// their own. The cases run on Postgres when TEST_DATABASE_URL is set, and on
// the fake otherwise.

// roleWorld is the fresh workspace of one case.
type roleWorld struct {
	api       testAPI
	users     map[string]int64 // "owner", "editor", "member", "outsider": their user ids
	workspace int64
	resource  int64
}

// newRoleWorld makes a roleWorld on Postgres when TEST_DATABASE_URL is set,
// and on the fake otherwise.
func newRoleWorld(t *testing.T) roleWorld {
	t.Helper()
	if os.Getenv("TEST_DATABASE_URL") != "" {
		return newPostgresWorld(t)
	}
	return newFakeWorld(t)
}

// newPostgresWorld makes the users and the rows in testTx, which rolls them
// back when the case ends.
func newPostgresWorld(t *testing.T) roleWorld {
	t.Helper()
	tx := testTx(t)
	q := db.New(tx)
	w := newRoleWorkspace(t, q)
	api := newTestAPI(t, NewRepository(tx))
	key := savedFile(t, api.files, w.ws)
	return roleWorld{
		api:       api,
		users:     map[string]int64{"owner": w.owner, "editor": w.editor, "member": w.member, "outsider": w.outsider},
		workspace: w.ws,
		resource:  insertResource(t, q, w.ws, w.editor, "a.pdf", key).ID,
	}
}

// newFakeWorld uses the people of newFakeRepository.
func newFakeWorld(t *testing.T) roleWorld {
	t.Helper()
	repo := newFakeRepository()
	api := newTestAPI(t, repo)
	return roleWorld{
		api:       api,
		users:     map[string]int64{"owner": owner, "editor": editor, "member": member, "outsider": outsider},
		workspace: workspaceID,
		resource:  repo.add(workspaceID, "a.pdf", savedFile(t, api.files, workspaceID)),
	}
}

// savedFile saves a small PDF of the workspace in files, and returns its key.
func savedFile(t *testing.T, files storage.Storage, workspaceID int64) string {
	t.Helper()
	key := storage.NewKey(workspaceID, ".pdf")
	if _, err := files.Save(context.Background(), key, strings.NewReader(pdfFile), testMaxBytes); err != nil {
		t.Fatal(err)
	}
	return key
}

func TestRoleMatrix(t *testing.T) {
	// What each role gets: PermView to list, PermEdit to upload and delete.
	matrix := []struct {
		action                          string
		owner, editor, member, outsider int
	}{
		{"upload", 201, 201, 403, 404},
		{"list", 200, 200, 200, 404},
		{"delete", 200, 200, 403, 404},
	}
	// The outsider's 404 names what the route names: upload and list name the
	// workspace; delete names a resource, and must not tell that it belongs to
	// some workspace.
	notFound := map[string]string{"upload": "Workspace not found", "list": "Workspace not found", "delete": "Resource not found"}

	for _, row := range matrix {
		for _, c := range []struct {
			role string
			want int
		}{{"owner", row.owner}, {"editor", row.editor}, {"member", row.member}, {"outsider", row.outsider}} {
			t.Run(row.action+" as "+c.role, func(t *testing.T) {
				w := newRoleWorld(t)
				userID := w.users[c.role]
				query := fmt.Sprintf("workspaceId=%d", w.workspace)
				var status int
				var body []byte
				switch row.action {
				case "upload":
					status, body = w.api.upload(t, userID, query, formPart{field: "file", filename: "b.pdf", content: pdfFile})
				case "list":
					status, body = w.api.call(t, userID, http.MethodGet, "/resources?"+query, "", nil)
				case "delete":
					status, body = w.api.call(t, userID, http.MethodDelete, fmt.Sprintf("/resources/%d", w.resource), "", nil)
				}
				switch c.want {
				case http.StatusNotFound:
					wantFailure(t, row.action, status, body, c.want, notFound[row.action], "")
				case http.StatusForbidden:
					wantFailure(t, row.action, status, body, c.want, "You don't have permission to do this", "")
				default:
					if status != c.want {
						t.Errorf("got %d %s, want %d", status, body, c.want)
					}
				}
			})
		}
	}
}
