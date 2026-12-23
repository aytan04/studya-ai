package workbench

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/aytan04/studya/internal/db"
)

// These tests send HTTP requests through the whole stack, to Postgres and
// back. Like queries_test.go, they run only when TEST_DATABASE_URL is set.

// idsBody is the body of a PUT that links the resources with these ids.
func idsBody(ids ...int64) string {
	body, err := json.Marshal(SetResourcesRequest{ResourceIDs: append([]int64{}, ids...)})
	if err != nil {
		panic(err)
	}
	return string(body)
}

// The workbench routes, from the first workbench to the last delete: in one
// workspace, with resources put in straight with SQL.
func TestWorkbenchesWithPostgres(t *testing.T) {
	tx := testTx(t)
	q := db.New(tx)
	api := newTestAPI(t, NewRepository(tx))
	w := newRoleWorkspace(t, q) // with the workbench "Cells", made by the owner
	a, b, c := newResource(t, tx, w.ws, "a.pdf"), newResource(t, tx, w.ws, "b.pdf"), newResource(t, tx, w.ws, "c.pdf")
	foreign := newResource(t, tx, w.otherWS, "foreign.pdf")
	cells := fmt.Sprintf("/workbenches/%d", w.workbench)

	// The editor makes a workbench: the name is trimmed, the editor is its
	// creator.
	var created success[WorkbenchResponse]
	decode(t, api.expect(t, "the editor creates", w.editor, http.MethodPost, "/workbenches",
		fmt.Sprintf(`{"workspaceId":%d,"name":"  Genetics  "}`, w.ws), http.StatusCreated), &created)
	if g := created.Data; g.Name != "Genetics" || g.WorkspaceID != w.ws || g.CreatedByID == nil || *g.CreatedByID != w.editor || g.ResourceCount != 0 {
		t.Fatalf("the editor creates: got %+v, want Genetics, made by the editor, with no resources", g)
	}
	genetics := fmt.Sprintf("/workbenches/%d", created.Data.ID)

	// a and b, then b and c: exactly b and c are left, a is gone. Then a twice
	// and b: each is linked once. Each answer is the new list, by name.
	var lastPut []byte
	for _, step := range []struct {
		label     string
		ids, want []int64
	}{
		{"a and b", []int64{a, b}, []int64{a, b}},
		{"b and c", []int64{b, c}, []int64{b, c}},
		{"a twice and b", []int64{a, a, b}, []int64{a, b}},
	} {
		lastPut = api.expect(t, step.label, w.editor, http.MethodPut, cells+"/resources", idsBody(step.ids...), http.StatusOK)
		var got success[[]ResourceSummary]
		decode(t, lastPut, &got)
		var answered []int64
		for _, r := range got.Data {
			answered = append(answered, r.ID)
		}
		if stored := linked(t, tx, w.workbench); !slices.Equal(answered, step.want) || !slices.Equal(stored, step.want) {
			t.Errorf("%s: answered %v, stored %v; want %v", step.label, answered, stored, step.want)
		}
	}

	// No answer holds a resource's internal columns: not their names, and not
	// their values.
	listed := api.expect(t, "the member lists the resources", w.member, http.MethodGet, cells+"/resources", "", http.StatusOK)
	for label, body := range map[string][]byte{"the PUT": lastPut, "the GET": listed} {
		for _, secret := range []string{"filePath", "geminiFileUri", "geminiFileName", "geminiExpiresAt", "contentHtml", secretPath, secretGemini, secretURI, secretHTML} {
			if strings.Contains(string(body), secret) {
				t.Errorf("%s holds %q: %s", label, secret, body)
			}
		}
	}

	// A wrong id changes nothing: 400, the same for both kinds, and the old
	// list stays.
	for label, wrong := range map[string]int64{"another workspace's": foreign, "no such resource": foreign + 1_000_000} {
		got := api.expect(t, label, w.owner, http.MethodPut, cells+"/resources", idsBody(c, wrong), http.StatusBadRequest)
		wantFailure(t, label, got, "Some resources do not exist in this workspace", "")
		if ids := linked(t, tx, w.workbench); !slices.Equal(ids, []int64{a, b}) {
			t.Errorf("%s: linked %v, want the old list", label, ids)
		}
	}

	// Every member sees both workbenches, with their resource counts. A
	// workspace without workbenches lists none: [], not null.
	var list success[[]WorkbenchResponse]
	decode(t, api.expect(t, "the member lists", w.member, http.MethodGet, fmt.Sprintf("/workbenches?workspaceId=%d", w.ws), "", http.StatusOK), &list)
	counts := map[int64]int64{}
	for _, wb := range list.Data {
		counts[wb.ID] = wb.ResourceCount
	}
	if len(list.Data) != 2 || counts[w.workbench] != 2 || counts[created.Data.ID] != 0 {
		t.Errorf("the member lists: got %+v, want Cells with 2 resources and Genetics with none", list.Data)
	}
	empty := api.expect(t, "the outsider lists their own workspace", w.outsider, http.MethodGet, fmt.Sprintf("/workbenches?workspaceId=%d", w.otherWS), "", http.StatusOK)
	if !strings.Contains(string(empty), `"data":[]`) {
		t.Errorf("a workspace without workbenches: got %s, want data []", empty)
	}

	// The owner renames Cells. The answer has the resource count too.
	var renamed success[WorkbenchResponse]
	decode(t, api.expect(t, "the owner renames", w.owner, http.MethodPatch, cells, `{"name":"Cell biology"}`, http.StatusOK), &renamed)
	if renamed.Data.Name != "Cell biology" || renamed.Data.ResourceCount != 2 {
		t.Errorf("the owner renames: got %+v, want Cell biology, with 2 resources", renamed.Data)
	}

	// The outsider gets the same 404 body for Cells as for a workbench id that
	// does not exist at all, on every route that takes a workbench id: nothing
	// tells them that Cells exists. And nothing changes.
	missing := fmt.Sprintf("/workbenches/%d", created.Data.ID+1_000_000)
	for _, r := range []struct{ method, suffix, body string }{
		{http.MethodPatch, "", `{"name":"Hacked"}`},
		{http.MethodDelete, "", ""},
		{http.MethodGet, "/resources", ""},
		{http.MethodPut, "/resources", `{"resourceIds":[]}`},
	} {
		label := r.method + " /workbenches/:id" + r.suffix
		hidden := api.expect(t, label+", the outsider", w.outsider, r.method, cells+r.suffix, r.body, http.StatusNotFound)
		wantFailure(t, label, hidden, "Workbench not found", "")
		gone := api.expect(t, label+", no such workbench", w.outsider, r.method, missing+r.suffix, r.body, http.StatusNotFound)
		sameFailure(t, label+", the outsider and no such workbench", hidden, gone)
	}
	if ids := linked(t, tx, w.workbench); !slices.Equal(ids, []int64{a, b}) {
		t.Errorf("after the outsider: linked %v, want a and b", ids)
	}

	// An empty list unlinks everything.
	var cleared success[[]ResourceSummary]
	decode(t, api.expect(t, "the owner clears", w.owner, http.MethodPut, cells+"/resources", `{"resourceIds":[]}`, http.StatusOK), &cleared)
	if cleared.Data == nil || len(cleared.Data) != 0 || len(linked(t, tx, w.workbench)) != 0 {
		t.Errorf("the owner clears: got %+v, want no resources", cleared.Data)
	}

	// The editor deletes Genetics: then it is gone for everyone.
	api.expect(t, "the editor deletes", w.editor, http.MethodDelete, genetics, "", http.StatusOK)
	wantFailure(t, "gone", api.expect(t, "Genetics, gone", w.owner, http.MethodGet, genetics+"/resources", "", http.StatusNotFound), "Workbench not found", "")
}

// Deleting a workbench deletes its links, questions and chats, and takes its
// questions out of the quiz, which stays. The resources stay, and so does
// everything of the other workbench.
func TestDeleteTakesQuestionsAndChatsWithPostgres(t *testing.T) {
	tx := testTx(t)
	q := db.New(tx)
	ctx := context.Background()
	api := newTestAPI(t, NewRepository(tx))
	w := newRoleWorkspace(t, q)
	kept := newWorkbench(t, q, w.ws, w.owner, "Kept")
	a := newResource(t, tx, w.ws, "a.pdf")
	quiz := insertID(t, tx, "INSERT INTO quizzes (workspace_id, title) VALUES ($1, 'Mixed') RETURNING id", w.ws)
	for i, wb := range []int64{w.workbench, kept} {
		if _, err := q.LinkWorkbenchResources(ctx, db.LinkWorkbenchResourcesParams{WorkbenchID: wb, ResourceIds: []int64{a}, WorkspaceID: w.ws}); err != nil {
			t.Fatal(err)
		}
		question := insertID(t, tx, "INSERT INTO questions (workbench_id, type, text, correct_answer) VALUES ($1, 'true_false', 'Cells have walls?', 'false') RETURNING id", wb)
		if _, err := tx.Exec(ctx, "INSERT INTO quiz_questions (quiz_id, question_id, position) VALUES ($1, $2, $3)", quiz, question, i); err != nil {
			t.Fatal(err)
		}
		insertID(t, tx, "INSERT INTO chats (workbench_id, user_id) VALUES ($1, $2) RETURNING id", wb, w.member)
	}

	api.expect(t, "the editor deletes", w.editor, http.MethodDelete, fmt.Sprintf("/workbenches/%d", w.workbench), "", http.StatusOK)

	for _, c := range []struct {
		label, sql string
		arg        int64
		want       int64
	}{
		{"its links", "SELECT count(*) FROM workbench_resources WHERE workbench_id = $1", w.workbench, 0},
		{"its questions", "SELECT count(*) FROM questions WHERE workbench_id = $1", w.workbench, 0},
		{"its chats", "SELECT count(*) FROM chats WHERE workbench_id = $1", w.workbench, 0},
		{"the quiz's questions", "SELECT count(*) FROM quiz_questions WHERE quiz_id = $1", quiz, 1},
		{"the quiz", "SELECT count(*) FROM quizzes WHERE id = $1", quiz, 1},
		{"the resource", "SELECT count(*) FROM resources WHERE id = $1", a, 1},
		{"the other workbench's links", "SELECT count(*) FROM workbench_resources WHERE workbench_id = $1", kept, 1},
		{"the other workbench's questions", "SELECT count(*) FROM questions WHERE workbench_id = $1", kept, 1},
		{"the other workbench's chats", "SELECT count(*) FROM chats WHERE workbench_id = $1", kept, 1},
	} {
		var n int64
		if err := tx.QueryRow(ctx, c.sql, c.arg).Scan(&n); err != nil {
			t.Fatal(err)
		}
		if n != c.want {
			t.Errorf("%s: %d left, want %d", c.label, n, c.want)
		}
	}
}

// insertID runs an INSERT … RETURNING id, and returns the id.
func insertID(t *testing.T, conn db.DBTX, sql string, args ...any) int64 {
	t.Helper()
	var id int64
	if err := conn.QueryRow(context.Background(), sql, args...).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

// Once the user who made a workbench deletes their account, the workbench
// stays, with createdById null.
func TestCreatedByIsNullOnceTheCreatorIsGoneWithPostgres(t *testing.T) {
	tx := testTx(t)
	q := db.New(tx)
	api := newTestAPI(t, NewRepository(tx))
	w := newRoleWorkspace(t, q)
	byEditor := newWorkbench(t, q, w.ws, w.editor, "By the editor")
	if _, err := tx.Exec(context.Background(), "DELETE FROM users WHERE id = $1", w.editor); err != nil {
		t.Fatal(err)
	}

	var list success[[]map[string]any]
	decode(t, api.expect(t, "the owner lists", w.owner, http.MethodGet, fmt.Sprintf("/workbenches?workspaceId=%d", w.ws), "", http.StatusOK), &list)
	for _, wb := range list.Data {
		if wb["id"] != float64(byEditor) {
			continue
		}
		if createdBy, ok := wb["createdById"]; !ok || createdBy != nil {
			t.Errorf("got %+v, want createdById null", wb)
		}
		return
	}
	t.Errorf("got %+v, want the editor's workbench listed", list.Data)
}

// A PUT that works marks the workbench as changed: its updatedAt moves, and it
// comes first in the list, which shows the most recently updated first. On
// the pool: within testTx, now() would be the same moment all along.
func TestPutMovesTheWorkbenchToTheTopWithPostgres(t *testing.T) {
	pool := testPool(t)
	q := db.New(pool)
	owner := committedUser(t, pool)
	ws := newWorkspace(t, q, owner)
	older := newWorkbench(t, q, ws, owner, "Older")
	newer := newWorkbench(t, q, ws, owner, "Newer")
	a := newResource(t, pool, ws, "a.pdf")
	api := newTestAPI(t, NewRepository(pool))
	// list returns the workbenches of the workspace, and their ids, in order.
	list := func(label string) ([]WorkbenchResponse, []int64) {
		t.Helper()
		var got success[[]WorkbenchResponse]
		decode(t, api.expect(t, label, owner, http.MethodGet, fmt.Sprintf("/workbenches?workspaceId=%d", ws), "", http.StatusOK), &got)
		var ids []int64
		for _, wb := range got.Data {
			ids = append(ids, wb.ID)
		}
		return got.Data, ids
	}

	before, ids := list("before the PUT")
	if !slices.Equal(ids, []int64{newer, older}) {
		t.Fatalf("before the PUT: got %v, want Newer, then Older", ids)
	}
	api.expect(t, "the PUT", owner, http.MethodPut, fmt.Sprintf("/workbenches/%d/resources", older), idsBody(a), http.StatusOK)
	after, ids := list("after the PUT")
	if !slices.Equal(ids, []int64{older, newer}) {
		t.Fatalf("after the PUT: got %v, want Older first now", ids)
	}
	if !after[0].UpdatedAt.After(before[1].UpdatedAt) || after[0].ResourceCount != 1 {
		t.Errorf("after the PUT: Older has updatedAt %v (it was %v) and %d resources; want a later time, and 1",
			after[0].UpdatedAt, before[1].UpdatedAt, after[0].ResourceCount)
	}
}

// Ten requests that replace the list of one workbench at the same moment,
// through the whole stack, each with two resources: neighbours share one.
// All of them get 200, and what is left is the list of exactly one of them,
// never a mix. On the pool, so that each request has a session of its own.
// TestTwoSetResourcesAtOnceWithPostgres shows that they really wait for the
// lock.
func TestManySetResourcesAtOnceWithPostgres(t *testing.T) {
	pool := testPool(t)
	q := db.New(pool)
	owner := committedUser(t, pool)
	ws := newWorkspace(t, q, owner)
	wb := newWorkbench(t, q, ws, owner, "Cells")
	const requests = 10
	ids := make([]int64, requests+1)
	for i := range ids {
		ids[i] = newResource(t, pool, ws, fmt.Sprintf("%02d.pdf", i))
	}
	api := newTestAPI(t, NewRepository(pool))
	pair, err := api.tokens.Issue(owner)
	if err != nil {
		t.Fatal(err)
	}

	start := make(chan struct{})
	codes := make(chan int, requests)
	var wg sync.WaitGroup
	for i := range requests {
		wg.Go(func() {
			req := httptest.NewRequest(http.MethodPut, fmt.Sprintf("/workbenches/%d/resources", wb), strings.NewReader(idsBody(ids[i], ids[i+1])))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Authorization", "Bearer "+pair.AccessToken)
			rec := httptest.NewRecorder()
			<-start // every request waits here, and then they all go at once
			api.r.ServeHTTP(rec, req)
			codes <- rec.Code
		})
	}
	close(start)
	wg.Wait()
	close(codes)

	got := map[int]int{} // status → how many requests got it
	for code := range codes {
		got[code]++
	}
	if got[http.StatusOK] != requests {
		t.Errorf("got the statuses %v, want %d times 200", got, requests)
	}
	left := linked(t, pool, wb)
	for i := range requests {
		if slices.Equal(left, sorted(ids[i], ids[i+1])) {
			return
		}
	}
	t.Errorf("linked %v, want the two resources of one request: the requests mixed", left)
}
