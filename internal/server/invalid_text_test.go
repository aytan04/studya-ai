package server_test

import (
	"context"
	"net/http"
	"strconv"
	"testing"

	"github.com/aytan04/studya/internal/observability/sentrytest"
	"github.com/aytan04/studya/internal/server/servertest"
	"github.com/aytan04/studya/internal/testutil"
)

// A NUL byte is valid JSON (written \u0000), but Postgres stores none: not in
// a text column (SQLSTATE 22021), nor in a jsonb one (22P05). The client
// gets 400 Invalid data, as for any other value that the database refuses,
// and nothing changes. Sentry gets nothing: a 400 is the client's. It used
// to be a 500, on every route that saves text.
func TestANULByteIsInvalidData(t *testing.T) {
	events := sentrytest.Start(t)
	srv := servertest.New(t, servertest.Options{})
	owner, token := srv.User(t)
	ws := testutil.NewWorkspace(t, srv.Pool, owner.ID)
	wb := testutil.NewWorkbench(t, srv.Pool, ws.ID)
	q := testutil.NewQuestion(t, srv.Pool, wb.ID, "multiple_choice")
	nul := string(rune(0))

	// Text: the name of a new workspace.
	res := testutil.Do(t, srv, http.MethodPost, "/api/v1/workspaces", token, map[string]any{"name": "Chemistry" + nul})
	testutil.MustFail(t, res, http.StatusBadRequest, "Invalid data")

	// jsonb: the options of a question. The correct answer stays one of
	// them, so only the NUL is wrong.
	res = testutil.Do(t, srv, http.MethodPatch, "/api/v1/questions/"+strconv.FormatInt(q.ID, 10), token,
		map[string]any{"options": []string{"Mitosis", "Meiosis" + nul, "Osmosis", "Fission"}})
	testutil.MustFail(t, res, http.StatusBadRequest, "Invalid data")

	ctx := context.Background()
	var workspaces int
	if err := srv.Pool.QueryRow(ctx, `SELECT count(*) FROM workspace_members WHERE user_id = $1`, owner.ID).Scan(&workspaces); err != nil {
		t.Fatal(err)
	}
	var options string
	if err := srv.Pool.QueryRow(ctx, `SELECT options::text FROM questions WHERE id = $1`, q.ID).Scan(&options); err != nil {
		t.Fatal(err)
	}
	if workspaces != 1 || options != `["Mitosis", "Meiosis", "Osmosis", "Fission"]` {
		t.Errorf("%d workspaces, options %s: want the one workspace and the options as they were", workspaces, options)
	}
	events.None(t)
}
