package chat

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"math"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aytan04/studya/internal/response"
	"github.com/aytan04/studya/internal/testutil"
	"github.com/aytan04/studya/internal/workbench"
	"github.com/aytan04/studya/internal/workspace"
)

const msgLimit = "You can have at most 100 chats in a workbench. Delete some first."

// Any member may make a chat: its title trimmed, "New chat" when it is
// empty, with no messages yet. A workbench the user cannot reach is 404
// before anything is written.
func TestCreate(t *testing.T) {
	ctx := context.Background()
	repo := newFakeRepo()
	svc := NewService(repo)

	got, err := svc.Create(ctx, member, CreateRequest{WorkbenchID: bench, Title: "  Hüceyrə bölünməsi  "})
	if err != nil || got.Title != "Hüceyrə bölünməsi" || got.WorkbenchID != bench || got.MessageCount != 0 || got.LastMessageAt != nil {
		t.Errorf("Create = %+v, %v; want the trimmed title, no messages", got, err)
	}
	if c := repo.chats[got.ID]; c.UserID != member || c.Title != "Hüceyrə bölünməsi" {
		t.Errorf("saved %+v, want the member's chat", c)
	}
	for _, title := range []string{"", "   ", "\t\n"} {
		got, err := svc.Create(ctx, member, CreateRequest{WorkbenchID: bench, Title: title})
		if err != nil || got.Title != "New chat" {
			t.Errorf("title %q: %+v, %v; want New chat", title, got, err)
		}
	}
	for _, userID := range []int64{owner, editor} {
		if _, err := svc.Create(ctx, userID, CreateRequest{WorkbenchID: bench}); err != nil {
			t.Errorf("Create as %d: %v; want every role to chat", userID, err)
		}
	}

	before := repo.count()
	for _, tt := range []struct {
		name                string
		userID, workbenchID int64
	}{
		{"an outsider", outsider, bench},
		{"a workbench of another workspace", member, otherBench},
		{"no such workbench", member, 99},
	} {
		repo.calls = nil
		_, err := svc.Create(ctx, tt.userID, CreateRequest{WorkbenchID: tt.workbenchID, Title: "Mine"})
		wantError(t, err, http.StatusNotFound, "Workbench not found")
		if repo.calledAny("Create") {
			t.Errorf("%s: Create was called, want the 404 first", tt.name)
		}
	}
	if repo.count() != before {
		t.Errorf("%d chats, want %d: a refused Create made one", repo.count(), before)
	}
}

// A user may have maxChats chats in one workbench: the next one is 409. The
// limit is the user's in that workbench: another user, or another
// workbench, has its own.
func TestCreateKeepsTheLimit(t *testing.T) {
	ctx := context.Background()
	repo := newFakeRepo()
	svc := NewService(repo)
	for range maxChats - 1 {
		repo.add(member, bench, 0)
	}
	if _, err := svc.Create(ctx, member, CreateRequest{WorkbenchID: bench}); err != nil {
		t.Fatalf("chat %d: %v", maxChats, err)
	}
	_, err := svc.Create(ctx, member, CreateRequest{WorkbenchID: bench})
	wantError(t, err, http.StatusConflict, msgLimit)
	if _, err := svc.Create(ctx, editor, CreateRequest{WorkbenchID: bench}); err != nil {
		t.Errorf("another user: %v", err)
	}
	if _, err := svc.Create(ctx, member, CreateRequest{WorkbenchID: secondBench}); err != nil {
		t.Errorf("another workbench: %v", err)
	}
}

// The list holds the user's own chats only, most recently updated first,
// each with its messages counted; [] when there are none.
func TestListShowsOnlyMyChats(t *testing.T) {
	ctx := context.Background()
	repo := newFakeRepo()
	svc := NewService(repo)
	older, _ := repo.add(member, bench, 3)
	newer, _ := repo.add(member, bench, 0)
	c := repo.chats[newer]
	c.UpdatedAt = c.UpdatedAt.Add(time.Hour)
	repo.chats[newer] = c
	mine, _ := repo.add(owner, bench, 1)
	repo.add(member, secondBench, 1)

	list, err := svc.List(ctx, member, bench)
	if err != nil || len(list) != 2 || list[0].ID != newer || list[1].ID != older {
		t.Fatalf("the member's list = %+v, %v; want %d then %d", list, err, newer, older)
	}
	if list[0].MessageCount != 0 || list[0].LastMessageAt != nil {
		t.Errorf("a chat without messages: %+v; want 0 and null", list[0])
	}
	want := time.Date(2026, 12, 28, 9, 0, 2, 0, time.UTC) // the third message
	if list[1].MessageCount != 3 || list[1].LastMessageAt == nil || !list[1].LastMessageAt.Equal(want) {
		t.Errorf("a chat with 3 messages: %+v; want 3, the last at %v", list[1], want)
	}
	if list, err := svc.List(ctx, owner, bench); err != nil || len(list) != 1 || list[0].ID != mine {
		t.Errorf("the owner's list = %+v, %v; want only their own chat %d", list, err, mine)
	}
	if list, err := svc.List(ctx, editor, bench); err != nil || list == nil || len(list) != 0 {
		t.Errorf("the editor's list = %#v, %v; want [], not nil", list, err)
	}
	repo.calls = nil
	_, err = svc.List(ctx, outsider, bench)
	wantError(t, err, http.StatusNotFound, "Workbench not found")
	if repo.calledAny("List") {
		t.Error("List was called for the outsider, want the 404 first")
	}
}

// Only the chat's own user may read it or delete it: for anyone else, the
// owner of its workspace too, it is 404, as for a chat that does not exist,
// and so it is once its user has left the workspace.
func TestGetAndDeleteAreForTheChatsUserOnly(t *testing.T) {
	ctx := context.Background()
	repo := newFakeRepo()
	svc := NewService(repo)
	chat, msgs := repo.add(member, bench, 2)

	got, err := svc.Get(ctx, member, chat, MessagesQuery{})
	if err != nil || got.ID != chat || got.MessageCount != 2 || !slices.Equal(ids(got.Messages), msgs) || got.HasMore {
		t.Errorf("Get as the member = %+v, %v; want the chat with its 2 messages", got, err)
	}
	for _, tt := range []struct {
		name       string
		userID, id int64
	}{
		{"the owner", owner, chat},
		{"the editor", editor, chat},
		{"an outsider", outsider, chat},
		{"no such chat", member, 99},
	} {
		_, err := svc.Get(ctx, tt.userID, tt.id, MessagesQuery{})
		wantError(t, err, http.StatusNotFound, "Chat not found")
		wantError(t, svc.Delete(ctx, tt.userID, tt.id), http.StatusNotFound, "Chat not found")
	}
	if _, ok := repo.chats[chat]; !ok {
		t.Fatal("a refused Delete deleted the chat")
	}

	delete(repo.roles[wsID], member) // the member leaves the workspace
	_, err = svc.Get(ctx, member, chat, MessagesQuery{})
	wantError(t, err, http.StatusNotFound, "Chat not found")
	wantError(t, svc.Delete(ctx, member, chat), http.StatusNotFound, "Chat not found")

	repo.roles[wsID][member] = workspace.RoleMember // and comes back
	if err := svc.Delete(ctx, member, chat); err != nil {
		t.Fatal(err)
	}
	if _, ok := repo.chats[chat]; ok || len(repo.messages[chat]) != 0 {
		t.Error("the chat or its messages are left")
	}
	wantError(t, svc.Delete(ctx, member, chat), http.StatusNotFound, "Chat not found")
}

// A page is the newest Limit messages (50 by default) older than Before,
// oldest first; HasMore tells whether older ones are left, also when the
// last page is exactly full.
func TestGetPagesThroughTheMessages(t *testing.T) {
	ctx := context.Background()
	repo := newFakeRepo()
	svc := NewService(repo)
	chat, msgs := repo.add(member, bench, 120)

	page := func(q MessagesQuery) ChatDetail {
		t.Helper()
		got, err := svc.Get(ctx, member, chat, q)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	got := page(MessagesQuery{})
	if !slices.Equal(ids(got.Messages), msgs[70:]) || !got.HasMore || got.MessageCount != 120 {
		t.Errorf("the first page: %v, more %v; want the newest 50, oldest first, and more", ids(got.Messages), got.HasMore)
	}
	if repo.before != math.MaxInt64 || repo.limit != defaultPageSize+1 {
		t.Errorf("asked for before %d, limit %d; want every message, and one more than a page", repo.before, repo.limit)
	}
	got = page(MessagesQuery{Before: got.Messages[0].ID})
	if !slices.Equal(ids(got.Messages), msgs[20:70]) || !got.HasMore {
		t.Errorf("the second page: %v, more %v; want the 50 before", ids(got.Messages), got.HasMore)
	}
	got = page(MessagesQuery{Before: got.Messages[0].ID})
	if !slices.Equal(ids(got.Messages), msgs[:20]) || got.HasMore {
		t.Errorf("the last page: %v, more %v; want the first 20, and no more", ids(got.Messages), got.HasMore)
	}
	got = page(MessagesQuery{Before: msgs[50], Limit: 50})
	if !slices.Equal(ids(got.Messages), msgs[:50]) || got.HasMore {
		t.Errorf("exactly a page left: %v, more %v; want all 50, and no more", ids(got.Messages), got.HasMore)
	}
	got = page(MessagesQuery{Limit: 100})
	if !slices.Equal(ids(got.Messages), msgs[20:]) || !got.HasMore || repo.limit != 101 {
		t.Errorf("a page of 100: %v, more %v, asked for %d", ids(got.Messages), got.HasMore, repo.limit)
	}
	got = page(MessagesQuery{Before: msgs[0]})
	if got.Messages == nil || len(got.Messages) != 0 || got.HasMore {
		t.Errorf("before the first message: %#v, more %v; want [], not nil", got.Messages, got.HasMore)
	}

	empty, _ := repo.add(member, bench, 0)
	if got, err := svc.Get(ctx, member, empty, MessagesQuery{}); err != nil || got.Messages == nil || got.HasMore || got.LastMessageAt != nil {
		t.Errorf("a chat without messages: %+v, %v; want [], no more, null", got, err)
	}
}

// Every time goes out in UTC.
func TestTimesGoOutInUTC(t *testing.T) {
	ctx := context.Background()
	repo := newFakeRepo()
	svc := NewService(repo)
	chat, _ := repo.add(member, bench, 1)
	baku := time.FixedZone("Baku", 4*60*60)
	c := repo.chats[chat]
	c.CreatedAt, c.UpdatedAt = c.CreatedAt.In(baku), c.UpdatedAt.Add(time.Hour).In(baku)
	repo.chats[chat] = c
	repo.messages[chat][0].CreatedAt = repo.messages[chat][0].CreatedAt.In(baku)

	got, err := svc.Get(ctx, member, chat, MessagesQuery{})
	if err != nil {
		t.Fatal(err)
	}
	list, err := svc.List(ctx, member, bench)
	if err != nil {
		t.Fatal(err)
	}
	for _, at := range []time.Time{got.CreatedAt, got.UpdatedAt, *got.LastMessageAt, got.Messages[0].CreatedAt,
		list[0].CreatedAt, list[0].UpdatedAt, *list[0].LastMessageAt} {
		if at.Location() != time.UTC {
			t.Errorf("%v is not in UTC", at)
		}
	}
	if !got.UpdatedAt.Equal(c.UpdatedAt) || got.UpdatedAt.Equal(got.CreatedAt) {
		t.Errorf("updatedAt %v, want the chat's own %v", got.UpdatedAt, c.UpdatedAt)
	}
	if !list[0].UpdatedAt.Equal(c.UpdatedAt) || !list[0].CreatedAt.Equal(c.CreatedAt) {
		t.Errorf("the list: created %v, updated %v; want the chat's own %v and %v", list[0].CreatedAt, list[0].UpdatedAt, c.CreatedAt, c.UpdatedAt)
	}
}

// A role that the app does not know may do nothing: CheckRole runs on the
// role that the child-row query found.
func TestAnUnknownRoleMayNotChat(t *testing.T) {
	ctx := context.Background()
	repo := newFakeRepo()
	svc := NewService(repo)
	const guest int64 = 9
	repo.roles[wsID][guest] = "guest"
	chat, _ := repo.add(guest, bench, 1)
	const msg = "You don't have permission to do this"
	_, err := svc.Create(ctx, guest, CreateRequest{WorkbenchID: bench})
	wantError(t, err, http.StatusForbidden, msg)
	_, err = svc.List(ctx, guest, bench)
	wantError(t, err, http.StatusForbidden, msg)
	_, err = svc.Get(ctx, guest, chat, MessagesQuery{})
	wantError(t, err, http.StatusForbidden, msg)
	wantError(t, svc.Delete(ctx, guest, chat), http.StatusForbidden, msg)
	if _, ok := repo.chats[chat]; !ok || repo.calledAny("Create", "List", "Messages", "Delete") {
		t.Errorf("calls %v; want none past the role check", repo.calls)
	}
}

// Each sentinel of the repository becomes its answer; anything else stays
// a plain error, for a 500.
func TestServiceMapsRepositoryErrors(t *testing.T) {
	ctx := context.Background()
	for _, tt := range []struct {
		err     error
		status  int
		message string
	}{
		{ErrLimitReached, http.StatusConflict, msgLimit},
		{workbench.ErrNotFound, http.StatusNotFound, "Workbench not found"}, // the workbench went, or the user left, meanwhile
	} {
		repo := newFakeRepo()
		repo.fail["Create"] = tt.err
		_, err := NewService(repo).Create(ctx, member, CreateRequest{WorkbenchID: bench})
		wantError(t, err, tt.status, tt.message)
	}

	repo := newFakeRepo()
	svc := NewService(repo)
	chat, _ := repo.add(member, bench, 1)
	repo.fail["GetForUser"] = ErrNotFound
	_, err := svc.Get(ctx, member, chat, MessagesQuery{})
	wantError(t, err, http.StatusNotFound, "Chat not found")
	wantError(t, svc.Delete(ctx, member, chat), http.StatusNotFound, "Chat not found")
	delete(repo.fail, "GetForUser")
	repo.fail["Delete"] = ErrNotFound // deleted by another request meanwhile
	wantError(t, svc.Delete(ctx, member, chat), http.StatusNotFound, "Chat not found")

	plain := errors.New("connection reset")
	for _, method := range []string{"GetWorkbenchForUser", "Create", "List", "GetForUser", "Messages", "Delete"} {
		repo := newFakeRepo()
		svc := NewService(repo)
		chat, _ := repo.add(member, bench, 1)
		repo.fail[method] = plain
		var errs []error
		_, err := svc.Create(ctx, member, CreateRequest{WorkbenchID: bench})
		errs = append(errs, err)
		_, err = svc.List(ctx, member, bench)
		errs = append(errs, err)
		_, err = svc.Get(ctx, member, chat, MessagesQuery{})
		errs = append(errs, err)
		errs = append(errs, svc.Delete(ctx, member, chat))
		failed := 0
		for _, err := range errs {
			var appErr *response.AppError
			if err == nil {
				continue
			}
			failed++
			if !errors.Is(err, plain) || errors.As(err, &appErr) {
				t.Errorf("%s fails: %v; want the plain error, for a 500", method, err)
			}
		}
		if failed == 0 {
			t.Errorf("%s fails, and no call failed", method)
		}
	}
}

// lockedBuffer is a log that the sweep's goroutine and the test may use at
// the same time.
type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

// SweepInterrupted marks the interrupted answers at once, with the age of
// interruptedAfter, 2 minutes, then once more after that age, and no more.
// It logs what it marked; a failure is only logged. When ctx ends first,
// the second run never comes, and no goroutine is left.
func TestSweepInterrupted(t *testing.T) {
	check := testutil.GoroutineCheck(t, "github.com/aytan04/studya/internal/chat.(*Service)")
	logs := &lockedBuffer{}
	logger := slog.New(slog.NewTextHandler(logs, nil))

	repo := newFakeRepo()
	repo.interrupted = 2
	ctx, cancel := context.WithCancel(context.Background())
	start := time.Now()
	NewService(repo).sweepInterrupted(ctx, logger, 50*time.Millisecond)
	if got := repo.sweeps(); len(got) != 1 || got[0] != 50*time.Millisecond {
		t.Fatalf("right after: %v, want one run with the age, before it returns", got)
	}
	deadline := time.Now().Add(5 * time.Second)
	for len(repo.sweeps()) < 2 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	// The second run comes once the age has passed, so the answers that were
	// too young for the first run are old enough then: not before, and not
	// much later.
	if d := time.Since(start); d < 50*time.Millisecond || d > time.Second {
		t.Errorf("the second run came after %v, want about 50ms", d)
	}
	time.Sleep(150 * time.Millisecond) // no third run comes
	if got := repo.sweeps(); len(got) != 2 || got[1] != 50*time.Millisecond {
		t.Errorf("runs %v, want two with the age", got)
	}
	if n := strings.Count(logs.String(), `msg="marked the interrupted AI answers as failed" count=2`); n != 2 {
		t.Errorf("%d log lines of the sweep, want 2:\n%s", n, logs)
	}
	cancel()

	early := newFakeRepo()
	ctx, cancel = context.WithCancel(context.Background())
	NewService(early).sweepInterrupted(ctx, logger, 100*time.Millisecond)
	cancel()
	time.Sleep(250 * time.Millisecond)
	if got := early.sweeps(); len(got) != 1 {
		t.Errorf("ctx ended before the second run: %d runs, want 1", len(got))
	}

	real := newFakeRepo()
	ctx, cancel = context.WithCancel(context.Background())
	NewService(real).SweepInterrupted(ctx, logger)
	cancel()
	if got := real.sweeps(); len(got) != 1 || got[0] != 2*time.Minute {
		t.Errorf("SweepInterrupted asked %v, want answers older than 2 minutes", got)
	}

	failing := newFakeRepo()
	failing.fail["MarkInterrupted"] = errors.New("connection refused")
	ctx, cancel = context.WithCancel(context.Background())
	NewService(failing).sweepInterrupted(ctx, logger, time.Hour)
	cancel()
	if !strings.Contains(logs.String(), `level=ERROR msg="could not mark the interrupted AI answers" error="connection refused"`) {
		t.Errorf("a failing sweep is not logged:\n%s", logs)
	}
	nothing := newFakeRepo() // 0 marked: no line
	before := logs.String()
	ctx, cancel = context.WithCancel(context.Background())
	NewService(nothing).sweepInterrupted(ctx, logger, time.Hour)
	cancel()
	if logs.String() != before {
		t.Errorf("a sweep that marked nothing logged: %s", strings.TrimPrefix(logs.String(), before))
	}
	check()
}
