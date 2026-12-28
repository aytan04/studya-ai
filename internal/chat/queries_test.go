package chat

import (
	"context"
	"errors"
	"math"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/aytan04/studya/internal/database"
	"github.com/aytan04/studya/internal/db"
	"github.com/aytan04/studya/internal/testutil"
	"github.com/aytan04/studya/internal/workbench"
)

// These tests check the SQL of queries/chats.sql through the repository, on
// a real, migrated database. They run only when TEST_DATABASE_URL is set
// (make test-db sets it to DATABASE_URL).

// dbWorld is a workspace with its owner, an editor and a member, an
// outsider, and a workbench, in conn.
type dbWorld struct {
	conn                            database.Conn
	repo                            Repository
	ws, bench                       int64
	owner, editor, member, outsider int64
}

func newDBWorld(t *testing.T, conn database.Conn) dbWorld {
	t.Helper()
	w := dbWorld{conn: conn, repo: NewRepository(conn)}
	w.owner = testutil.NewUser(t, conn).ID
	w.ws = testutil.NewWorkspace(t, conn, w.owner).ID
	w.editor, w.member, w.outsider = testutil.NewUser(t, conn).ID, testutil.NewUser(t, conn).ID, testutil.NewUser(t, conn).ID
	testutil.AddMember(t, conn, w.ws, w.editor, "editor")
	testutil.AddMember(t, conn, w.ws, w.member, "member")
	w.bench = testutil.NewWorkbench(t, conn, w.ws).ID
	return w
}

// chat makes a chat of the user in the workbench with n messages, a minute
// apart, from start on, and returns its id and theirs, oldest first.
func (w dbWorld) chat(t *testing.T, userID, workbenchID int64, n int, start time.Time, change ...func(*db.Chat)) (int64, []int64) {
	t.Helper()
	id := testutil.NewChat(t, w.conn, workbenchID, userID, change...).ID
	ids := make([]int64, 0, n)
	for i := range n {
		at := start.Add(time.Duration(i) * time.Minute)
		ids = append(ids, testutil.NewMessage(t, w.conn, id, func(m *db.Message) { m.CreatedAt = at }).ID)
	}
	return id, ids
}

// chats makes n chats of the user in the workbench at once.
func (w dbWorld) chats(t *testing.T, userID, workbenchID int64, n int) {
	t.Helper()
	if _, err := w.conn.Exec(context.Background(), `INSERT INTO chats (workbench_id, user_id, title)
		SELECT $1, $2, 'Chat ' || g FROM generate_series(1, $3::int) g`, workbenchID, userID, n); err != nil {
		t.Fatal(err)
	}
}

// count is the number of rows the query counts.
func (w dbWorld) count(t *testing.T, sql string, args ...any) int {
	t.Helper()
	var n int
	if err := w.conn.QueryRow(context.Background(), sql, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// leave takes the user out of the world's workspace.
func (w dbWorld) leave(t *testing.T, userID int64) {
	t.Helper()
	if _, err := w.conn.Exec(context.Background(), "DELETE FROM workspace_members WHERE workspace_id = $1 AND user_id = $2", w.ws, userID); err != nil {
		t.Fatal(err)
	}
}

// Create saves the chat of a member, of any role; for anyone else, or a
// workbench that does not exist, it is workbench.ErrNotFound.
func TestCreateChatWithPostgres(t *testing.T) {
	w := newDBWorld(t, testutil.Tx(t))
	ctx := context.Background()
	c, err := w.repo.Create(ctx, w.bench, w.member, "Hüceyrə")
	if err != nil || c.UserID != w.member || c.WorkbenchID != w.bench || c.Title != "Hüceyrə" || c.CreatedAt.IsZero() || !c.UpdatedAt.Equal(c.CreatedAt) {
		t.Errorf("Create = %+v, %v", c, err)
	}
	for _, userID := range []int64{w.owner, w.editor} {
		if _, err := w.repo.Create(ctx, w.bench, userID, "Mine"); err != nil {
			t.Errorf("Create as %d: %v", userID, err)
		}
	}
	if _, err := w.repo.Create(ctx, w.bench, w.outsider, "Mine"); !errors.Is(err, workbench.ErrNotFound) {
		t.Errorf("Create as the outsider = %v, want workbench.ErrNotFound", err)
	}
	if _, err := w.repo.Create(ctx, w.bench+1000000, w.member, "Mine"); !errors.Is(err, workbench.ErrNotFound) {
		t.Errorf("Create in no workbench = %v, want workbench.ErrNotFound", err)
	}
	w.leave(t, w.editor)
	if _, err := w.repo.Create(ctx, w.bench, w.editor, "Mine"); !errors.Is(err, workbench.ErrNotFound) {
		t.Errorf("Create after leaving = %v, want workbench.ErrNotFound", err)
	}
	if n := w.count(t, "SELECT count(*) FROM chats WHERE workbench_id = $1", w.bench); n != 3 {
		t.Errorf("%d chats, want the 3 of the members", n)
	}
}

// The limit counts the user's chats in that workbench only.
func TestTheChatLimitWithPostgres(t *testing.T) {
	w := newDBWorld(t, testutil.Tx(t))
	ctx := context.Background()
	other := testutil.NewWorkbench(t, w.conn, w.ws).ID
	w.chats(t, w.member, w.bench, maxChats-1)
	w.chats(t, w.editor, w.bench, maxChats)
	w.chats(t, w.member, other, maxChats)
	if _, err := w.repo.Create(ctx, w.bench, w.member, "The last"); err != nil {
		t.Fatalf("chat %d: %v", maxChats, err)
	}
	if _, err := w.repo.Create(ctx, w.bench, w.member, "One more"); !errors.Is(err, ErrLimitReached) {
		t.Errorf("chat %d = %v, want ErrLimitReached", maxChats+1, err)
	}
	if n := w.count(t, "SELECT count(*) FROM chats WHERE workbench_id = $1 AND user_id = $2", w.bench, w.member); n != maxChats {
		t.Errorf("%d chats of the member, want %d", n, maxChats)
	}
}

// lockMember holds the user's member row, as a Create of theirs does, until
// the transaction ends; it returns the transaction's queries.
func lockMember(t *testing.T, w dbWorld, userID int64) (*db.Queries, func() error) {
	t.Helper()
	ctx := context.Background()
	tx, err := w.conn.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tx.Rollback(ctx) })
	q := db.New(tx)
	if _, err := q.LockMemberForChat(ctx, db.LockMemberForChatParams{WorkbenchID: w.bench, UserID: userID}); err != nil {
		t.Fatal(err)
	}
	return q, func() error { return tx.Commit(ctx) }
}

// wait is what a call that runs in the background gives, once it ends.
type wait chan error

func inBackground(f func() error) wait {
	done := make(wait, 1)
	go func() { done <- f() }()
	return done
}

// waiting reports whether the call is still running after 300 ms.
func (d wait) waiting() bool {
	select {
	case err := <-d:
		d <- err // for the caller to read
		return false
	case <-time.After(300 * time.Millisecond):
		return true
	}
}

// Two Creates of one user run one after the other: the second waits for
// the first's lock, and then counts its chat. So the limit holds, though
// both saw 99 chats before. Another user does not wait.
func TestCreateWaitsForTheUsersOtherCreate(t *testing.T) {
	pool := testutil.DB(t)
	w := newDBWorld(t, pool)
	ctx := context.Background()
	w.chats(t, w.member, w.bench, maxChats-1)

	q, commit := lockMember(t, w, w.member)
	second := inBackground(func() error {
		_, err := w.repo.Create(ctx, w.bench, w.member, "The second")
		return err
	})
	if !second.waiting() {
		t.Fatalf("the second Create did not wait for the first: %v", <-second)
	}
	// Another user's Create ends while the member's lock is still held.
	other := inBackground(func() error {
		_, err := w.repo.Create(ctx, w.bench, w.editor, "The editor's")
		return err
	})
	select {
	case err := <-other:
		if err != nil {
			t.Errorf("the editor's Create: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("another user's Create waits for the member's lock")
	}
	if _, err := q.CreateChat(ctx, db.CreateChatParams{WorkbenchID: w.bench, UserID: w.member, Title: "The first"}); err != nil {
		t.Fatal(err)
	}
	if err := commit(); err != nil {
		t.Fatal(err)
	}
	if err := <-second; !errors.Is(err, ErrLimitReached) {
		t.Errorf("the second Create = %v, want ErrLimitReached", err)
	}
	if n := w.count(t, "SELECT count(*) FROM chats WHERE workbench_id = $1 AND user_id = $2", w.bench, w.member); n != maxChats {
		t.Errorf("%d chats of the member, want %d", n, maxChats)
	}
}

// The workbench cannot be deleted while a Create runs: the delete waits,
// so the insert never finds its workbench gone. Then the delete takes the
// new chat with it.
func TestCreateKeepsItsWorkbench(t *testing.T) {
	pool := testutil.DB(t)
	w := newDBWorld(t, pool)
	ctx := context.Background()
	q, commit := lockMember(t, w, w.member)
	deleted := inBackground(func() error {
		_, err := pool.Exec(ctx, "DELETE FROM workbenches WHERE id = $1", w.bench)
		return err
	})
	if !deleted.waiting() {
		t.Fatalf("the workbench was deleted during a Create: %v", <-deleted)
	}
	if _, err := q.CreateChat(ctx, db.CreateChatParams{WorkbenchID: w.bench, UserID: w.member, Title: "Cells"}); err != nil {
		t.Fatal(err)
	}
	if err := commit(); err != nil {
		t.Fatal(err)
	}
	if err := <-deleted; err != nil {
		t.Fatal(err)
	}
	if n := w.count(t, "SELECT count(*) FROM chats WHERE workbench_id = $1", w.bench); n != 0 {
		t.Errorf("%d chats of the deleted workbench, want 0", n)
	}
}

// List gives the user's own chats in the workbench, most recently updated
// first (then the newest id), each with its messages counted and the time
// of the one with the highest id.
func TestListChatsWithPostgres(t *testing.T) {
	w := newDBWorld(t, testutil.Tx(t))
	ctx := context.Background()
	start := time.Date(2026, 12, 28, 9, 0, 0, 0, time.UTC)
	hourAgo := time.Now().Add(-time.Hour).Truncate(time.Microsecond)
	old, _ := w.chat(t, w.member, w.bench, 0, start, func(c *db.Chat) { c.UpdatedAt = hourAgo })
	three, _ := w.chat(t, w.member, w.bench, 3, start) // updated at the transaction's now()
	// Two chats updated at the same time: the newer id comes first.
	at := time.Now().Truncate(time.Microsecond)
	first, _ := w.chat(t, w.member, w.bench, 2, start.Add(time.Hour), func(c *db.Chat) { c.UpdatedAt = at.Add(time.Minute) })
	second, _ := w.chat(t, w.member, w.bench, 1, start, func(c *db.Chat) { c.UpdatedAt = at.Add(time.Minute) })
	w.chat(t, w.owner, w.bench, 2, start)                                    // the owner's
	w.chat(t, w.member, testutil.NewWorkbench(t, w.conn, w.ws).ID, 2, start) // another workbench

	rows, err := w.repo.List(ctx, w.bench, w.member)
	if err != nil {
		t.Fatal(err)
	}
	var got []int64
	for _, r := range rows {
		got = append(got, r.ID)
	}
	if want := []int64{second, first, three, old}; !slices.Equal(got, want) {
		t.Fatalf("the list %v, want %v: newest updated first, then the newest id", got, want)
	}
	for _, tt := range []struct {
		row   db.ListChatsRow
		count int64
		last  *time.Time
	}{
		{rows[0], 1, &start},
		{rows[1], 2, ptr(start.Add(time.Hour + time.Minute))},
		{rows[2], 3, ptr(start.Add(2 * time.Minute))},
		{rows[3], 0, nil},
	} {
		if tt.row.MessageCount != tt.count || (tt.last == nil) != (tt.row.LastMessageAt == nil) ||
			(tt.last != nil && !tt.row.LastMessageAt.Equal(*tt.last)) || tt.row.UserID != w.member {
			t.Errorf("chat %d: %d messages, the last at %v; want %d, %v", tt.row.ID, tt.row.MessageCount, tt.row.LastMessageAt, tt.count, tt.last)
		}
	}
	if rows, err := w.repo.List(ctx, w.bench, w.editor); err != nil || len(rows) != 0 {
		t.Errorf("the editor's list = %+v, %v; want none", rows, err)
	}
}

func ptr[T any](v T) *T { return &v }

// GetForUser finds the user's own chat only, while they are in its
// workspace: someone else's chat is ErrNotFound, even for the owner of the
// workspace.
func TestGetChatForUserWithPostgres(t *testing.T) {
	w := newDBWorld(t, testutil.Tx(t))
	ctx := context.Background()
	start := time.Date(2026, 12, 28, 9, 0, 0, 0, time.UTC)
	chat, _ := w.chat(t, w.member, w.bench, 2, start)
	row, err := w.repo.GetForUser(ctx, chat, w.member)
	if err != nil || row.ID != chat || row.Role != "member" || row.MessageCount != 2 || row.LastMessageAt == nil ||
		!row.LastMessageAt.Equal(start.Add(time.Minute)) || row.WorkbenchID != w.bench {
		t.Errorf("GetForUser as the member = %+v, %v", row, err)
	}
	for _, userID := range []int64{w.owner, w.editor, w.outsider} {
		if _, err := w.repo.GetForUser(ctx, chat, userID); !errors.Is(err, ErrNotFound) {
			t.Errorf("GetForUser as %d = %v, want ErrNotFound", userID, err)
		}
	}
	if _, err := w.repo.GetForUser(ctx, chat+1000000, w.member); !errors.Is(err, ErrNotFound) {
		t.Errorf("no such chat = %v, want ErrNotFound", err)
	}
	w.leave(t, w.member)
	if _, err := w.repo.GetForUser(ctx, chat, w.member); !errors.Is(err, ErrNotFound) {
		t.Errorf("after leaving = %v, want ErrNotFound", err)
	}
	if n := w.count(t, "SELECT count(*) FROM chats WHERE id = $1", chat); n != 1 {
		t.Error("the chat of a user who left is gone, want it kept")
	}
}

// Messages gives the newest ones below before, newest first, at most
// limit, and only the chat's.
func TestMessagesWithPostgres(t *testing.T) {
	w := newDBWorld(t, testutil.Tx(t))
	ctx := context.Background()
	start := time.Date(2026, 12, 28, 9, 0, 0, 0, time.UTC)
	chat, ids := w.chat(t, w.member, w.bench, 5, start)
	w.chat(t, w.member, w.bench, 5, start) // another chat's messages, which must never come

	for _, tt := range []struct {
		before int64
		limit  int
		want   []int64
	}{
		{math.MaxInt64, 3, []int64{ids[4], ids[3], ids[2]}},
		{ids[2], 10, []int64{ids[1], ids[0]}},
		{ids[0], 10, nil},
		{math.MaxInt64, 10, []int64{ids[4], ids[3], ids[2], ids[1], ids[0]}},
	} {
		page, err := w.repo.Messages(ctx, chat, tt.before, tt.limit)
		var got []int64
		for _, m := range page {
			got = append(got, m.ID)
			if m.ChatID != chat {
				t.Errorf("a message of chat %d", m.ChatID)
			}
		}
		if err != nil || !slices.Equal(got, tt.want) {
			t.Errorf("before %d, limit %d: %v, %v; want %v", tt.before, tt.limit, got, err, tt.want)
		}
	}
}

// The service's pages, on the real order of the database.
func TestPagesWithPostgres(t *testing.T) {
	w := newDBWorld(t, testutil.Tx(t))
	ctx := context.Background()
	chat := testutil.NewChat(t, w.conn, w.bench, w.member).ID
	if _, err := w.conn.Exec(ctx, `INSERT INTO messages (chat_id, role, content)
		SELECT $1, CASE WHEN g % 2 = 1 THEN 'user' ELSE 'assistant' END, 'Message ' || g FROM generate_series(1, 120) g`, chat); err != nil {
		t.Fatal(err)
	}
	svc := NewService(w.repo)
	var seen []string
	var before int64
	for pages := 1; ; pages++ {
		got, err := svc.Get(ctx, w.member, chat, MessagesQuery{Before: before})
		if err != nil {
			t.Fatal(err)
		}
		var contents []string
		for _, m := range got.Messages {
			contents = append(contents, m.Content)
		}
		seen = append(contents, seen...)
		if !got.HasMore {
			if pages != 3 || got.MessageCount != 120 {
				t.Errorf("%d pages, %d messages; want 3 pages of 120", pages, got.MessageCount)
			}
			break
		}
		before = got.Messages[0].ID
	}
	if len(seen) != 120 || seen[0] != "Message 1" || seen[119] != "Message 120" {
		t.Errorf("the pages hold %d messages, from %q to %q; want all 120 in order", len(seen), seen[0], seen[len(seen)-1])
	}
	for i := 1; i < len(seen); i++ {
		if seen[i] == seen[i-1] {
			t.Errorf("message %q comes twice", seen[i])
		}
	}
}

// Delete deletes the user's own chat, with its messages, and nothing for
// anyone else: the owner of the workspace cannot, nor the user once they
// have left.
func TestDeleteChatWithPostgres(t *testing.T) {
	w := newDBWorld(t, testutil.Tx(t))
	ctx := context.Background()
	start := time.Date(2026, 12, 28, 9, 0, 0, 0, time.UTC)
	chat, _ := w.chat(t, w.member, w.bench, 2, start)
	kept, _ := w.chat(t, w.editor, w.bench, 1, start)
	for _, userID := range []int64{w.owner, w.editor, w.outsider} {
		if err := w.repo.Delete(ctx, chat, userID); !errors.Is(err, ErrNotFound) {
			t.Errorf("Delete as %d = %v, want ErrNotFound", userID, err)
		}
	}
	if err := w.repo.Delete(ctx, chat, w.member); err != nil {
		t.Fatal(err)
	}
	if n := w.count(t, "SELECT count(*) FROM chats WHERE id = $1", chat) + w.count(t, "SELECT count(*) FROM messages WHERE chat_id = $1", chat); n != 0 {
		t.Errorf("%d rows of the chat are left, want 0", n)
	}
	if err := w.repo.Delete(ctx, chat, w.member); !errors.Is(err, ErrNotFound) {
		t.Errorf("Delete again = %v, want ErrNotFound", err)
	}
	w.leave(t, w.editor)
	if err := w.repo.Delete(ctx, kept, w.editor); !errors.Is(err, ErrNotFound) {
		t.Errorf("Delete after leaving = %v, want ErrNotFound", err)
	}
	if n := w.count(t, "SELECT count(*) FROM messages WHERE chat_id = $1", kept); n != 1 {
		t.Error("a refused Delete deleted messages")
	}
}

// MarkInterruptedMessages marks only the answers that are still
// 'streaming' and older than the age it gets: 'failed', "interrupted". A
// younger one, which the old server of a deploy may still be writing, and
// every message that is not streaming keep their state. ListMessages gives
// each message's state back.
func TestMarkInterruptedWithPostgres(t *testing.T) {
	tx := testutil.Tx(t)
	w := newDBWorld(t, tx)
	ctx := context.Background()
	chat := testutil.NewChat(t, tx, w.bench, w.member).ID
	rateLimited := "rate_limited"
	// The times come from the database's clock, which MarkInterrupted's now()
	// reads: this machine's clock can be a minute off Docker's.
	var now time.Time
	if err := tx.QueryRow(ctx, "SELECT now()").Scan(&now); err != nil {
		t.Fatal(err)
	}
	old, young := now.Add(-3*time.Minute), now.Add(-30*time.Second)
	add := func(status string, code *string, at time.Time) int64 {
		return testutil.NewMessage(t, tx, chat, func(m *db.Message) {
			m.Role, m.Content, m.Status, m.ErrorCode, m.CreatedAt = "assistant", "", status, code, at
		}).ID
	}
	want := map[int64]string{
		add("streaming", nil, old):                 "failed/interrupted",
		add("streaming", nil, young):               "streaming/",
		add("complete", nil, old):                  "complete/",
		add("failed", &rateLimited, old):           "failed/rate_limited",
		add("stopped", nil, old):                   "stopped/",
		add("streaming", nil, old.Add(-time.Hour)): "failed/interrupted",
	}
	n, err := w.repo.MarkInterrupted(ctx, 2*time.Minute)
	if err != nil || n < 2 {
		// Other tests' rows count too, but only old streaming ones: never fewer than ours.
		t.Fatalf("MarkInterrupted = %d, %v; want at least the 2 old streaming answers", n, err)
	}
	page, err := w.repo.Messages(ctx, chat, math.MaxInt64, 10)
	if err != nil || len(page) != len(want) {
		t.Fatalf("Messages = %d messages, %v", len(page), err)
	}
	for _, m := range page {
		code := ""
		if m.ErrorCode != nil {
			code = *m.ErrorCode
		}
		if got := m.Status + "/" + code; got != want[m.ID] {
			t.Errorf("message %d: %s, want %s", m.ID, got, want[m.ID])
		}
	}
}

// A new message is 'complete', without an error code; a status or an error
// code outside their lists is refused (23514, check_violation).
func TestMessageStatusColumnsWithPostgres(t *testing.T) {
	tx := testutil.Tx(t)
	w := newDBWorld(t, tx)
	ctx := context.Background()
	chat := testutil.NewChat(t, tx, w.bench, w.member).ID
	var status string
	var code *string
	if err := tx.QueryRow(ctx, `INSERT INTO messages (chat_id, role, content) VALUES ($1, 'user', 'Hi')
		RETURNING status, error_code`, chat).Scan(&status, &code); err != nil || status != "complete" || code != nil {
		t.Errorf("a new message: %q, %v, %v; want complete, no error code", status, code, err)
	}
	for _, bad := range []struct{ name, status, code string }{
		{"an unknown status", "thinking", ""},
		{"an unknown error code", "failed", "oops"},
		{"a status in capitals", "COMPLETE", ""},
	} {
		t.Run(bad.name, func(t *testing.T) {
			sp, err := tx.Begin(ctx) // a savepoint: the error must not end the test's transaction
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = sp.Rollback(ctx) }()
			_, err = sp.Exec(ctx, `INSERT INTO messages (chat_id, role, content, status, error_code)
				VALUES ($1, 'assistant', '', $2, NULLIF($3, ''))`, chat, bad.status, bad.code)
			var pgErr *pgconn.PgError
			if !errors.As(err, &pgErr) || pgErr.Code != "23514" {
				t.Errorf("got %v, want a check_violation", err)
			}
		})
	}
	for _, good := range []string{"rate_limited", "unavailable", "timeout", "invalid_output", "truncated", "not_configured", "interrupted", "internal"} {
		sp, err := tx.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := sp.Exec(ctx, `INSERT INTO messages (chat_id, role, content, status, error_code)
			VALUES ($1, 'assistant', '', 'failed', $2)`, chat, good); err != nil {
			t.Errorf("error code %s: %v", good, err)
		}
		_ = sp.Rollback(ctx)
	}
}
