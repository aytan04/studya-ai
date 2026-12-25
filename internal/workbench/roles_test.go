package workbench

import (
	"fmt"
	"net/http"
	"os"
	"testing"

	"github.com/aytan04/studya/internal/testutil"
)

// The role matrix: what each role gets for each workbench action. Each case
// starts from a fresh workspace, with an owner, an editor and a member in it,
// a workbench and a resource; and an outsider, who owns a workspace of their
// own. The cases run on Postgres when TEST_DATABASE_URL is set, and on the
// fake otherwise.

// roleWorld is the fresh workspace of one case.
type roleWorld struct {
	api       testAPI
	users     map[string]int64 // "owner", "editor", "member", "outsider": their user ids
	workspace int64
	workbench int64
	resource  int64 // a resource of the workspace, to link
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

// newPostgresWorld makes the users and the rows in testutil.Tx, which rolls
// them back when the case ends.
func newPostgresWorld(t *testing.T) roleWorld {
	t.Helper()
	tx := testutil.Tx(t)
	w := newRoleWorkspace(t, tx)
	return roleWorld{
		api:       newTestAPI(t, NewRepository(tx)),
		users:     map[string]int64{"owner": w.owner, "editor": w.editor, "member": w.member, "outsider": w.outsider},
		workspace: w.ws,
		workbench: w.workbench,
		resource:  newResource(t, tx, w.ws, "a.pdf"),
	}
}

// newFakeWorld uses the people and rows of newFakeRepository.
func newFakeWorld(t *testing.T) roleWorld {
	t.Helper()
	return roleWorld{
		api:       newTestAPI(t, newFakeRepository()),
		users:     map[string]int64{"owner": owner, "editor": editor, "member": member, "outsider": outsider},
		workspace: workspaceID,
		workbench: workbenchID,
		resource:  resourceA,
	}
}

func TestRoleMatrix(t *testing.T) {
	// What each role gets: PermView to list, PermEdit to change.
	matrix := []struct {
		action                          string
		owner, editor, member, outsider int
	}{
		{"create", 201, 201, 403, 404},
		{"list", 200, 200, 200, 404},
		{"rename", 200, 200, 403, 404},
		{"delete", 200, 200, 403, 404},
		{"list resources", 200, 200, 200, 404},
		{"set resources", 200, 200, 403, 404},
	}
	// request says how an action is sent: its method, path and body.
	request := func(w roleWorld, action string) (method, path, body string) {
		workbench := fmt.Sprintf("/workbenches/%d", w.workbench)
		switch action {
		case "create":
			return http.MethodPost, "/workbenches", fmt.Sprintf(`{"workspaceId":%d,"name":"Genetics"}`, w.workspace)
		case "list":
			return http.MethodGet, fmt.Sprintf("/workbenches?workspaceId=%d", w.workspace), ""
		case "rename":
			return http.MethodPatch, workbench, `{"name":"Genetics"}`
		case "delete":
			return http.MethodDelete, workbench, ""
		case "list resources":
			return http.MethodGet, workbench + "/resources", ""
		case "set resources":
			return http.MethodPut, workbench + "/resources", fmt.Sprintf(`{"resourceIds":[%d]}`, w.resource)
		}
		panic("no request for the action " + action)
	}
	// The outsider's 404 names what the route names: create and list name the
	// workspace; the others name a workbench, and must not tell that it
	// belongs to some workspace.
	notFound := func(action string) string {
		if action == "create" || action == "list" {
			return "Workspace not found"
		}
		return "Workbench not found"
	}

	for _, row := range matrix {
		for _, c := range []struct {
			role string
			want int
		}{{"owner", row.owner}, {"editor", row.editor}, {"member", row.member}, {"outsider", row.outsider}} {
			t.Run(row.action+" as "+c.role, func(t *testing.T) {
				w := newRoleWorld(t)
				method, path, body := request(w, row.action)
				status, got := w.api.call(t, w.users[c.role], method, path, body)
				if status != c.want {
					t.Fatalf("%s %s: got %d %s, want %d", method, path, status, got, c.want)
				}
				switch status {
				case http.StatusNotFound:
					wantFailure(t, row.action, got, notFound(row.action), "")
				case http.StatusForbidden:
					wantFailure(t, row.action, got, "You don't have permission to do this", "")
				}
			})
		}
	}
}
