package chat

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/aytan04/studya/internal/db"
	"github.com/aytan04/studya/internal/testutil"
)

// The tutor's queries (queries/chats.sql) through the repository, on a
// real, migrated database: only with TEST_DATABASE_URL.

// touched reports whether the chat's updated_at was set in this test's
// transaction: then it is the transaction's now(). It asks the database's
// clock, not this machine's, which can be a minute off Docker's.
func (w dbWorld) touched(t *testing.T, chatID int64) bool {
	t.Helper()
	var now bool
	if err := w.conn.QueryRow(context.Background(), "SELECT updated_at = now() FROM chats WHERE id = $1", chatID).Scan(&now); err != nil {
		t.Fatal(err)
	}
	return now
}

// hourAgo is an hour ago: a chat made with it was not touched in the test.
func hourAgo() time.Time {
	return time.Now().Add(-time.Hour).Truncate(time.Microsecond)
}

// messagesOf are the chat's messages, oldest first.
func (w dbWorld) messagesOf(t *testing.T, chatID int64) []db.Message {
	t.Helper()
	page, err := w.repo.Messages(context.Background(), chatID, 1<<62, 100)
	if err != nil {
		t.Fatal(err)
	}
	slices.Reverse(page)
	return page
}

// AddMessage adds to the user's own chat while they are in its workspace,
// and marks the chat as just used; for anyone else, a chat that does not
// exist, or after the user left, it is ErrNotFound, and nothing is added.
func TestAddMessageWithPostgres(t *testing.T) {
	w := newDBWorld(t, testutil.Tx(t))
	ctx := context.Background()
	chatID := testutil.NewChat(t, w.conn, w.bench, w.member, func(c *db.Chat) { c.UpdatedAt = hourAgo() }).ID
	q, err := w.repo.AddMessage(ctx, chatID, w.member, "user", "What is a cell?", "complete")
	if err != nil || q.ChatID != chatID || q.Role != "user" || q.Content != "What is a cell?" || q.Status != "complete" || q.ErrorCode != nil {
		t.Fatalf("AddMessage = %+v, %v", q, err)
	}
	if !w.touched(t, chatID) {
		t.Error("the chat's updated_at was not set to now")
	}
	a, err := w.repo.AddMessage(ctx, chatID, w.member, "assistant", "", "streaming")
	if err != nil || a.Role != "assistant" || a.Content != "" || a.Status != "streaming" || a.ID <= q.ID {
		t.Fatalf("the answer's row = %+v, %v", a, err)
	}
	for _, userID := range []int64{w.owner, w.editor, w.outsider} {
		if _, err := w.repo.AddMessage(ctx, chatID, userID, "user", "Mine now", "complete"); !errors.Is(err, ErrNotFound) {
			t.Errorf("user %d: %v, want ErrNotFound", userID, err)
		}
	}
	if _, err := w.repo.AddMessage(ctx, 1<<62, w.member, "user", "Hi", "complete"); !errors.Is(err, ErrNotFound) {
		t.Errorf("a chat that does not exist: %v", err)
	}
	w.leave(t, w.member)
	if _, err := w.repo.AddMessage(ctx, chatID, w.member, "user", "Still here?", "complete"); !errors.Is(err, ErrNotFound) {
		t.Errorf("after leaving: %v", err)
	}
	if n := len(w.messagesOf(t, chatID)); n != 2 {
		t.Errorf("%d messages, want the 2 of the member", n)
	}
}

// FindQuestion finds only a question of the user in that chat.
func TestFindQuestionWithPostgres(t *testing.T) {
	w := newDBWorld(t, testutil.Tx(t))
	ctx := context.Background()
	chatID := testutil.NewChat(t, w.conn, w.bench, w.member).ID
	q := testutil.NewMessage(t, w.conn, chatID)
	a := testutil.NewMessage(t, w.conn, chatID, func(m *db.Message) { m.Role = "assistant" })
	other := testutil.NewMessage(t, w.conn, testutil.NewChat(t, w.conn, w.bench, w.member).ID)
	if got, err := w.repo.FindQuestion(ctx, chatID, q.ID); err != nil || got.ID != q.ID {
		t.Errorf("the question: %+v, %v", got, err)
	}
	for _, id := range []int64{a.ID, other.ID, 1 << 62} {
		if _, err := w.repo.FindQuestion(ctx, chatID, id); !errors.Is(err, ErrMessageNotFound) {
			t.Errorf("message %d: %v, want ErrMessageNotFound", id, err)
		}
	}
}

// EditMessage changes the question and deletes every message after it, in
// that chat only, and marks the chat as just used. Another user's edit, an
// edit of an answer, and one after the user left change nothing.
func TestEditMessageWithPostgres(t *testing.T) {
	w := newDBWorld(t, testutil.Tx(t))
	ctx := context.Background()
	chatID, ids := w.chat(t, w.member, w.bench, 4, time.Now().Add(-time.Hour), func(c *db.Chat) { c.UpdatedAt = hourAgo() })
	a1 := ids[1]
	if _, err := w.conn.Exec(ctx, "UPDATE messages SET role = 'assistant' WHERE id = ANY($1)", []int64{ids[1], ids[3]}); err != nil {
		t.Fatal(err)
	}
	otherChat, otherIDs := w.chat(t, w.member, w.bench, 2, time.Now())

	for _, tc := range []struct {
		name      string
		userID    int64
		messageID int64
	}{
		{"the owner", w.owner, ids[0]},
		{"an answer", w.member, a1},
		{"a question of another chat", w.member, otherIDs[0]},
	} {
		if _, err := w.repo.EditMessage(ctx, chatID, tc.messageID, tc.userID, "Changed"); !errors.Is(err, ErrMessageNotFound) {
			t.Errorf("%s: %v, want ErrMessageNotFound", tc.name, err)
		}
	}
	if n := len(w.messagesOf(t, chatID)); n != 4 {
		t.Fatalf("a refused edit left %d messages, want the 4", n)
	}

	edited, err := w.repo.EditMessage(ctx, chatID, ids[0], w.member, "What is a gene?")
	if err != nil || edited.ID != ids[0] || edited.Content != "What is a gene?" {
		t.Fatalf("EditMessage = %+v, %v", edited, err)
	}
	if got := w.messagesOf(t, chatID); len(got) != 1 || got[0].ID != ids[0] || got[0].Content != "What is a gene?" {
		t.Errorf("the chat holds %+v, want only the edited question", got)
	}
	if n := len(w.messagesOf(t, otherChat)); n != 2 {
		t.Errorf("the other chat has %d messages, want its 2", n)
	}
	if !w.touched(t, chatID) {
		t.Error("the chat's updated_at was not set to now")
	}
	w.leave(t, w.member)
	if _, err := w.repo.EditMessage(ctx, chatID, ids[0], w.member, "Still mine?"); !errors.Is(err, ErrMessageNotFound) {
		t.Errorf("after leaving: %v", err)
	}
}

// CompleteAnswer finishes only a 'streaming' answer of the user's, names
// the chat only while it is "New chat", and marks the chat as just used.
func TestCompleteAnswerWithPostgres(t *testing.T) {
	w := newDBWorld(t, testutil.Tx(t))
	ctx := context.Background()
	streaming := func(chatID int64) db.Message {
		return testutil.NewMessage(t, w.conn, chatID, func(m *db.Message) { m.Role, m.Content, m.Status = "assistant", "", "streaming" })
	}

	fresh := testutil.NewChat(t, w.conn, w.bench, w.member, func(c *db.Chat) { c.UpdatedAt = hourAgo() }).ID
	a := streaming(fresh)
	done, titled, err := w.repo.CompleteAnswer(ctx, a.ID, w.member, "Cells are the unit of life.", "What is a cell?")
	if err != nil || !titled || done.Status != "complete" || done.Content != "Cells are the unit of life." || done.ErrorCode != nil {
		t.Fatalf("CompleteAnswer = %+v, %v, %v", done, titled, err)
	}
	var title string
	if err := w.conn.QueryRow(ctx, "SELECT title FROM chats WHERE id = $1", fresh).Scan(&title); err != nil || title != "What is a cell?" {
		t.Errorf("the title %q (%v)", title, err)
	}
	if !w.touched(t, fresh) {
		t.Error("the chat's updated_at was not set to now")
	}
	if _, _, err := w.repo.CompleteAnswer(ctx, a.ID, w.member, "Again", ""); !errors.Is(err, ErrNotFound) {
		t.Errorf("an answer that is complete already: %v, want ErrNotFound", err)
	}

	// A chat that keeps its name is marked as used too. (Its name does not
	// change, so the trigger of that UPDATE cannot be what touches it.)
	named := testutil.NewChat(t, w.conn, w.bench, w.member, func(c *db.Chat) { c.Title, c.UpdatedAt = "Biology", hourAgo() }).ID
	if _, titled, err := w.repo.CompleteAnswer(ctx, streaming(named).ID, w.member, "Text", "What is a cell?"); err != nil || titled {
		t.Errorf("a named chat: titled %v, %v", titled, err)
	}
	if !w.touched(t, named) {
		t.Error("the named chat's updated_at was not set to now")
	}
	untitled := testutil.NewChat(t, w.conn, w.bench, w.member).ID
	if _, titled, err := w.repo.CompleteAnswer(ctx, streaming(untitled).ID, w.member, "Text", ""); err != nil || titled {
		t.Errorf("no title asked: titled %v, %v", titled, err)
	}
	for _, name := range []string{"Biology", "New chat"} {
		var n int
		if err := w.conn.QueryRow(ctx, "SELECT count(*) FROM chats WHERE id = ANY($1) AND title = $2", []int64{named, untitled}, name).Scan(&n); err != nil || n != 1 {
			t.Errorf("%d chats called %q (%v), want 1", n, name, err)
		}
	}

	b := streaming(fresh)
	// A question is never 'streaming'. This one is, so that only its role
	// keeps CompleteAnswer from it.
	question := testutil.NewMessage(t, w.conn, fresh, func(m *db.Message) { m.Status = "streaming" })
	for _, tc := range []struct {
		name     string
		answerID int64
		userID   int64
	}{
		{"another user", b.ID, w.owner},
		{"a question", question.ID, w.member},
	} {
		if _, _, err := w.repo.CompleteAnswer(ctx, tc.answerID, tc.userID, "Text", ""); !errors.Is(err, ErrNotFound) {
			t.Errorf("%s: %v, want ErrNotFound", tc.name, err)
		}
	}
	w.leave(t, w.member)
	if _, _, err := w.repo.CompleteAnswer(ctx, b.ID, w.member, "Text", ""); !errors.Is(err, ErrNotFound) {
		t.Errorf("after leaving: %v", err)
	}
	if got := w.messagesOf(t, fresh); got[1].ID != b.ID || got[1].Status != "streaming" || got[2].Content != "What is a cell?" || got[2].Status != "streaming" {
		t.Errorf("the refused answers changed: %+v", got)
	}
}

// FailAnswer saves the text, the status and the code of a 'streaming'
// answer, and only of one.
func TestFailAnswerWithPostgres(t *testing.T) {
	w := newDBWorld(t, testutil.Tx(t))
	ctx := context.Background()
	chatID := testutil.NewChat(t, w.conn, w.bench, w.member).ID
	streaming := func() db.Message {
		return testutil.NewMessage(t, w.conn, chatID, func(m *db.Message) { m.Role, m.Content, m.Status = "assistant", "", "streaming" })
	}
	code := "rate_limited"
	failed, err := w.repo.FailAnswer(ctx, streaming().ID, w.member, "Cells are ", "failed", &code)
	if err != nil || failed.Status != "failed" || failed.Content != "Cells are " || failed.ErrorCode == nil || *failed.ErrorCode != "rate_limited" {
		t.Errorf("failed: %+v, %v", failed, err)
	}
	stopped, err := w.repo.FailAnswer(ctx, streaming().ID, w.member, "One ", "stopped", nil)
	if err != nil || stopped.Status != "stopped" || stopped.ErrorCode != nil {
		t.Errorf("stopped: %+v, %v", stopped, err)
	}
	if _, err := w.repo.FailAnswer(ctx, failed.ID, w.member, "Again", "stopped", nil); !errors.Is(err, ErrNotFound) {
		t.Errorf("an answer that is not streaming: %v, want ErrNotFound", err)
	}
	if _, err := w.repo.FailAnswer(ctx, streaming().ID, w.outsider, "", "failed", &code); !errors.Is(err, ErrNotFound) {
		t.Errorf("another user: %v, want ErrNotFound", err)
	}
}

// ListWorkbenchFiles lists the workbench's own files, lowest id first, with
// their extraction status.
func TestListWorkbenchFilesWithPostgres(t *testing.T) {
	w := newDBWorld(t, testutil.Tx(t))
	ctx := context.Background()
	q := db.New(w.conn)
	done := testutil.NewResource(t, w.conn, w.ws, "done").ID
	pending := testutil.NewResource(t, w.conn, w.ws, "pending").ID
	other := testutil.NewResource(t, w.conn, w.ws, "done").ID
	if _, err := q.LinkWorkbenchResources(ctx, db.LinkWorkbenchResourcesParams{WorkbenchID: w.bench, ResourceIds: []int64{pending, done}, WorkspaceID: w.ws}); err != nil {
		t.Fatal(err)
	}
	otherBench := testutil.NewWorkbench(t, w.conn, w.ws).ID
	if _, err := q.LinkWorkbenchResources(ctx, db.LinkWorkbenchResourcesParams{WorkbenchID: otherBench, ResourceIds: []int64{other}, WorkspaceID: w.ws}); err != nil {
		t.Fatal(err)
	}
	files, err := w.repo.ListWorkbenchFiles(ctx, w.bench)
	if err != nil || len(files) != 2 || files[0].ID != done || files[0].ExtractionStatus != "done" || files[1].ID != pending || files[1].ExtractionStatus != "pending" {
		t.Errorf("ListWorkbenchFiles = %+v, %v; want done, then pending", files, err)
	}
}
