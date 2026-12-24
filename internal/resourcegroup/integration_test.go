package resourcegroup

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"testing"

	"github.com/aytan04/studya/internal/db"
)

// These tests send HTTP requests through the whole stack, to Postgres and
// back. Like queries_test.go, they run only when TEST_DATABASE_URL is set.

// The group routes, from the first group to the last delete, in one
// workspace with resources put in straight with SQL.
func TestGroupsWithPostgres(t *testing.T) {
	tx := testTx(t)
	q := db.New(tx)
	ctx := context.Background()
	api := newTestAPI(t, NewRepository(tx))
	w := newRoleWorkspace(t, q)
	a, b := newResource(t, tx, w.ws, "a.pdf"), newResource(t, tx, w.ws, "b.pdf")
	foreign := newResource(t, tx, w.otherWS, "foreign.pdf")

	// The editor makes a group: the name is trimmed, and it holds nothing.
	var created success[GroupResponse]
	decode(t, api.expect(t, "the editor creates", w.editor, http.MethodPost, "/resource-groups",
		fmt.Sprintf(`{"workspaceId":%d,"name":"  Week 2  "}`, w.ws), http.StatusCreated), &created)
	if g := created.Data; g.Name != "Week 2" || g.WorkspaceID != w.ws || g.ResourceIDs == nil || len(g.ResourceIDs) != 0 {
		t.Fatalf("the editor creates: got %+v, want Week 2, with resourceIds []", g)
	}
	week2 := fmt.Sprintf("/resource-groups/%d", created.Data.ID)

	// b, a, then a again: each answer is the group, a and b once each,
	// smallest first.
	for _, step := range []struct {
		label    string
		resource int64
		want     []int64
	}{
		{"b", b, []int64{b}},
		{"a", a, []int64{a, b}},
		{"a again", a, []int64{a, b}},
	} {
		var got success[GroupResponse]
		decode(t, api.expect(t, "add "+step.label, w.editor, http.MethodPost, fmt.Sprintf("%s/resources/%d", week2, step.resource), "", http.StatusOK), &got)
		if !slices.Equal(got.Data.ResourceIDs, step.want) {
			t.Errorf("add %s: got %v, want %v", step.label, got.Data.ResourceIDs, step.want)
		}
	}

	// Another workspace's resource and no resource at all get the same 404,
	// and nothing is added.
	for label, resource := range map[string]int64{"another workspace's": foreign, "no such resource": foreign + 1_000_000} {
		got := api.expect(t, label, w.editor, http.MethodPost, fmt.Sprintf("%s/resources/%d", week2, resource), "", http.StatusNotFound)
		wantFailure(t, label, got, "Resource not found", "")
	}
	if items := itemsOf(t, tx, created.Data.ID); !slices.Equal(items, []int64{a, b}) {
		t.Errorf("the group holds %v, want [a b]", items)
	}

	// The member sees both groups, oldest first.
	var list success[[]GroupResponse]
	decode(t, api.expect(t, "the member lists", w.member, http.MethodGet, fmt.Sprintf("/resource-groups?workspaceId=%d", w.ws), "", http.StatusOK), &list)
	if len(list.Data) != 2 || list.Data[0].ID != w.group || !slices.Equal(list.Data[1].ResourceIDs, []int64{a, b}) {
		t.Errorf("the member lists: got %+v, want Week 1, then Week 2 with [a b]", list.Data)
	}

	// Rename; take a out twice; then deleting b takes it out of the group too.
	var renamed success[GroupResponse]
	decode(t, api.expect(t, "rename", w.owner, http.MethodPatch, week2, `{"name":"Week two"}`, http.StatusOK), &renamed)
	if renamed.Data.Name != "Week two" || !slices.Equal(renamed.Data.ResourceIDs, []int64{a, b}) {
		t.Errorf("rename: got %+v, want Week two, still with [a b]", renamed.Data)
	}
	for i := 1; i <= 2; i++ {
		var got success[GroupResponse]
		decode(t, api.expect(t, "remove a", w.editor, http.MethodDelete, fmt.Sprintf("%s/resources/%d", week2, a), "", http.StatusOK), &got)
		if !slices.Equal(got.Data.ResourceIDs, []int64{b}) {
			t.Errorf("remove a, number %d: got %v, want [b]", i, got.Data.ResourceIDs)
		}
	}
	if _, err := tx.Exec(ctx, "DELETE FROM resources WHERE id = $1", b); err != nil {
		t.Fatal(err)
	}
	decode(t, api.expect(t, "list after b is deleted", w.member, http.MethodGet, fmt.Sprintf("/resource-groups?workspaceId=%d", w.ws), "", http.StatusOK), &list)
	if len(list.Data) != 2 || list.Data[1].ResourceIDs == nil || len(list.Data[1].ResourceIDs) != 0 {
		t.Errorf("after b is deleted: got %+v, want Week two with resourceIds []", list.Data)
	}

	// To the outsider the group does not exist; the member may not delete it;
	// the editor deletes it, and its resource a stays.
	wantFailure(t, "the outsider deletes", api.expect(t, "the outsider deletes", w.outsider, http.MethodDelete, week2, "", http.StatusNotFound), "Resource group not found", "")
	api.expect(t, "the member deletes", w.member, http.MethodDelete, week2, "", http.StatusForbidden)
	api.expect(t, "the editor deletes", w.editor, http.MethodDelete, week2, "", http.StatusOK)
	if countRows(t, tx, "resource_groups", "id", created.Data.ID) != 0 || countRows(t, tx, "resources", "id", a) != 1 {
		t.Error("after the delete: the group is still there, or its resource a is gone")
	}
}
