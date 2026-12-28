package server_test

import (
	"fmt"
	"net/http"
	"slices"
	"testing"

	"github.com/aytan04/studya/internal/chat"
	"github.com/aytan04/studya/internal/server/servertest"
	"github.com/aytan04/studya/internal/testutil"
	"github.com/aytan04/studya/internal/workspace"
)

// The chat routes through the real router on the real database: B (a
// member) makes chats and pages through one; A (the owner of the
// workspace) never reaches them, nor counts them in the overview; C (an
// outsider) finds no workbench. The messages are made by the factory: the
// WebSocket that saves them comes later.
func TestChatsThroughTheRouter(t *testing.T) {
	srv := servertest.New(t, servertest.Options{})
	pool := srv.Pool
	a, b, c := testutil.NewUser(t, pool), testutil.NewUser(t, pool), testutil.NewUser(t, pool)
	ws := testutil.NewWorkspace(t, pool, a.ID).ID
	testutil.AddMember(t, pool, ws, b.ID, "member")
	wb := testutil.NewWorkbench(t, pool, ws).ID
	asA, asB, asC := srv.Token(t, a.ID), srv.Token(t, b.ID), srv.Token(t, c.ID)
	list := fmt.Sprintf("/api/v1/chat?workbenchId=%d", wb)
	overview := fmt.Sprintf("/api/v1/workspaces/%d/overview", ws)

	first := testutil.Data[chat.ChatResponse](t, testutil.MustStatus(t, testutil.Do(t, srv, http.MethodPost, "/api/v1/chat", asB,
		map[string]any{"workbenchId": wb, "title": "  Hüceyrə bölünməsi  "}), http.StatusCreated))
	if first.Title != "Hüceyrə bölünməsi" || first.WorkbenchID != wb || first.MessageCount != 0 || first.LastMessageAt != nil {
		t.Errorf("the first chat: %+v", first)
	}
	second := testutil.Data[chat.ChatResponse](t, testutil.MustStatus(t, testutil.Do(t, srv, http.MethodPost, "/api/v1/chat", asB,
		map[string]any{"workbenchId": wb}), http.StatusCreated))
	if second.Title != "New chat" {
		t.Errorf("the second chat's title %q, want New chat", second.Title)
	}
	if _, err := pool.Exec(t.Context(), `INSERT INTO messages (chat_id, role, content)
		SELECT $1, CASE WHEN g % 2 = 1 THEN 'user' ELSE 'assistant' END, 'Message ' || g FROM generate_series(1, 120) g`, first.ID); err != nil {
		t.Fatal(err)
	}

	got := testutil.Data[[]chat.ChatResponse](t, testutil.MustOK(t, testutil.Do(t, srv, http.MethodGet, list, asB, nil)))
	if len(got) != 2 || got[0].ID != second.ID || got[1].ID != first.ID || got[1].MessageCount != 120 || got[1].LastMessageAt == nil {
		t.Errorf("B's list: %+v; want the second chat, then the first with 120 messages", got)
	}

	// The pages of the first chat: 50, 50 and 20, each oldest first.
	path := fmt.Sprintf("/api/v1/chat/%d", first.ID)
	var contents []string
	query := ""
	for _, want := range []struct {
		n       int
		hasMore bool
	}{{50, true}, {50, true}, {20, false}} {
		page := testutil.Data[chat.ChatDetail](t, testutil.MustOK(t, testutil.Do(t, srv, http.MethodGet, path+query, asB, nil)))
		if len(page.Messages) != want.n || page.HasMore != want.hasMore || page.MessageCount != 120 {
			t.Fatalf("GET %s: %d messages, more %v; want %d, %v", path+query, len(page.Messages), page.HasMore, want.n, want.hasMore)
		}
		var these []string
		for _, m := range page.Messages {
			these = append(these, m.Content)
		}
		contents = append(these, contents...)
		query = fmt.Sprintf("?before=%d", page.Messages[0].ID)
	}
	if len(contents) != 120 || contents[0] != "Message 1" || contents[119] != "Message 120" || contents[1] != "Message 2" {
		t.Errorf("the pages hold %d messages, %v … %v; want 1 to 120 in order", len(contents), contents[:2], contents[len(contents)-1])
	}
	page := testutil.Data[chat.ChatDetail](t, testutil.MustOK(t, testutil.Do(t, srv, http.MethodGet, path+"?limit=3", asB, nil)))
	if len(page.Messages) != 3 || page.Messages[2].Content != "Message 120" || page.Messages[1].Role != "user" || !page.HasMore {
		t.Errorf("?limit=3: %+v; want the 3 newest", page.Messages)
	}

	// A, the owner, finds none of it: their list is their own (empty), and
	// B's chat is 404, for reading and for deleting.
	if got := testutil.Data[[]chat.ChatResponse](t, testutil.MustOK(t, testutil.Do(t, srv, http.MethodGet, list, asA, nil))); len(got) != 0 {
		t.Errorf("A's list: %+v; want none", got)
	}
	testutil.MustFail(t, testutil.Do(t, srv, http.MethodGet, path, asA, nil), http.StatusNotFound, "Chat not found")
	testutil.MustFail(t, testutil.Do(t, srv, http.MethodDelete, path, asA, nil), http.StatusNotFound, "Chat not found")
	testutil.MustFail(t, testutil.Do(t, srv, http.MethodPost, "/api/v1/chat", asC, map[string]any{"workbenchId": wb}),
		http.StatusNotFound, "Workbench not found")

	// The overview counts each user's own chats only.
	counts := func(token string) int64 {
		t.Helper()
		return testutil.Data[workspace.OverviewResponse](t, testutil.MustOK(t, testutil.Do(t, srv, http.MethodGet, overview, token, nil))).Counts.Chats
	}
	testutil.MustStatus(t, testutil.Do(t, srv, http.MethodPost, "/api/v1/chat", asA, map[string]any{"workbenchId": wb}), http.StatusCreated)
	if na, nb := counts(asA), counts(asB); na != 1 || nb != 2 {
		t.Errorf("the overview counts %d chats for A and %d for B, want 1 and 2", na, nb)
	}

	// B deletes the first chat, and its 120 messages go with it.
	testutil.MustOK(t, testutil.Do(t, srv, http.MethodDelete, path, asB, nil))
	testutil.MustFail(t, testutil.Do(t, srv, http.MethodGet, path, asB, nil), http.StatusNotFound, "Chat not found")
	var left int
	if err := pool.QueryRow(t.Context(), "SELECT count(*) FROM messages WHERE chat_id = $1", first.ID).Scan(&left); err != nil || left != 0 {
		t.Errorf("%d messages of the deleted chat are left (%v), want 0", left, err)
	}

	// B may have 100 chats in the workbench: the 101st is refused.
	if _, err := pool.Exec(t.Context(), `INSERT INTO chats (workbench_id, user_id) SELECT $1, $2 FROM generate_series(1, 99)`, wb, b.ID); err != nil {
		t.Fatal(err)
	}
	testutil.MustFail(t, testutil.Do(t, srv, http.MethodPost, "/api/v1/chat", asB, map[string]any{"workbenchId": wb}),
		http.StatusConflict, "You can have at most 100 chats in a workbench. Delete some first.")
	var ids []int64
	for _, c := range testutil.Data[[]chat.ChatResponse](t, testutil.MustOK(t, testutil.Do(t, srv, http.MethodGet, list, asB, nil))) {
		ids = append(ids, c.ID)
	}
	if len(ids) != 100 || !slices.Contains(ids, second.ID) {
		t.Errorf("B lists %d chats, want 100, the second chat among them", len(ids))
	}
}
