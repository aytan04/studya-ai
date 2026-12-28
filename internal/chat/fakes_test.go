package chat

import (
	"cmp"
	"context"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/aytan04/studya/internal/db"
	"github.com/aytan04/studya/internal/resource"
	"github.com/aytan04/studya/internal/response"
	"github.com/aytan04/studya/internal/workbench"
	"github.com/aytan04/studya/internal/workspace"
)

// The fakes of the service tests: workspace 7 with its owner, editor and
// member, and workspace 8, which only its own owner is in, in memory.

const (
	owner    int64 = 1 // the owner of workspace 7
	editor   int64 = 2 // an editor of workspace 7
	member   int64 = 3 // a member of workspace 7
	outsider int64 = 4 // the owner of workspace 8, and in no other

	wsID    int64 = 7 // not ws: that is the name of package ws
	otherWS int64 = 8

	bench       int64 = 10 // a workbench of workspace 7
	secondBench int64 = 12 // another workbench of workspace 7
	otherBench  int64 = 11 // a workbench of workspace 8
)

// fakeRepo is the Repository in memory. Its methods keep the rules of the
// queries: a chat is found only for its own user, while they are in its
// workspace.
type fakeRepo struct {
	mu       sync.Mutex
	roles    map[int64]map[int64]workspace.Role // the members of each workspace, by user id
	benches  map[int64]int64                    // the workspace of each workbench
	chats    map[int64]db.Chat
	messages map[int64][]db.Message // the messages of each chat, oldest first
	nextID   int64
	fail     map[string]error // a method that fails, and its error
	calls    []string         // the methods called, in order

	before int64 // what Messages was last asked for
	limit  int

	swept       []time.Duration // the ages MarkInterrupted was asked for, in order
	interrupted int64           // how many answers MarkInterrupted says it marked

	files map[int64][]resource.Resource // the files linked to each workbench, lowest id first
}

func newFakeRepo() *fakeRepo {
	return &fakeRepo{
		roles: map[int64]map[int64]workspace.Role{
			wsID:    {owner: workspace.RoleOwner, editor: workspace.RoleEditor, member: workspace.RoleMember},
			otherWS: {outsider: workspace.RoleOwner},
		},
		benches:  map[int64]int64{bench: wsID, secondBench: wsID, otherBench: otherWS},
		chats:    map[int64]db.Chat{},
		messages: map[int64][]db.Message{},
		nextID:   1000,
		fail:     map[string]error{},
		files:    map[int64][]resource.Resource{},
	}
}

// called records a call of the method name, and returns its error, if any.
func (f *fakeRepo) called(name string) error {
	f.calls = append(f.calls, name)
	return f.fail[name]
}

// roleLocked is the user's role in the workspace of the workbench, and
// whether they are in it.
func (f *fakeRepo) roleLocked(workbenchID, userID int64) (workspace.Role, bool) {
	workspaceID, ok := f.benches[workbenchID]
	if !ok {
		return "", false
	}
	role, ok := f.roles[workspaceID][userID]
	return role, ok
}

// ownLocked finds the user's own chat in a workspace they are in, as
// GetChatForUser and DeleteChat do.
func (f *fakeRepo) ownLocked(id, userID int64) (db.Chat, workspace.Role, bool) {
	c, ok := f.chats[id]
	if !ok || c.UserID != userID {
		return db.Chat{}, "", false
	}
	role, ok := f.roleLocked(c.WorkbenchID, userID)
	return c, role, ok
}

// lastAtLocked is when the chat's newest message came, nil without one.
func (f *fakeRepo) lastAtLocked(chatID int64) *time.Time {
	list := f.messages[chatID]
	if len(list) == 0 {
		return nil
	}
	at := list[len(list)-1].CreatedAt
	return &at
}

func (f *fakeRepo) GetWorkbenchForUser(_ context.Context, workbenchID, userID int64) (db.GetWorkbenchForUserRow, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.called("GetWorkbenchForUser"); err != nil {
		return db.GetWorkbenchForUserRow{}, err
	}
	role, ok := f.roleLocked(workbenchID, userID)
	if !ok {
		return db.GetWorkbenchForUserRow{}, workbench.ErrNotFound
	}
	return db.GetWorkbenchForUserRow{ID: workbenchID, WorkspaceID: f.benches[workbenchID], Name: "Cells", Role: string(role)}, nil
}

// Create keeps the rules of its transaction: the user must be in the
// workbench's workspace, and below maxChats there.
func (f *fakeRepo) Create(_ context.Context, workbenchID, userID int64, title string) (db.Chat, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.called("Create"); err != nil {
		return db.Chat{}, err
	}
	if _, ok := f.roleLocked(workbenchID, userID); !ok {
		return db.Chat{}, workbench.ErrNotFound
	}
	n := 0
	for _, c := range f.chats {
		if c.WorkbenchID == workbenchID && c.UserID == userID {
			n++
		}
	}
	if n >= maxChats {
		return db.Chat{}, ErrLimitReached
	}
	f.nextID++
	now := time.Now()
	c := db.Chat{ID: f.nextID, WorkbenchID: workbenchID, UserID: userID, Title: title, CreatedAt: now, UpdatedAt: now}
	f.chats[c.ID] = c
	return c, nil
}

// List gives the user's chats in the workbench, most recently updated
// first, then by id, newest first.
func (f *fakeRepo) List(_ context.Context, workbenchID, userID int64) ([]db.ListChatsRow, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.called("List"); err != nil {
		return nil, err
	}
	var rows []db.ListChatsRow
	for _, c := range f.chats {
		if c.WorkbenchID == workbenchID && c.UserID == userID {
			rows = append(rows, db.ListChatsRow{ID: c.ID, WorkbenchID: c.WorkbenchID, UserID: c.UserID, Title: c.Title,
				CreatedAt: c.CreatedAt, UpdatedAt: c.UpdatedAt,
				MessageCount: int64(len(f.messages[c.ID])), LastMessageAt: f.lastAtLocked(c.ID)})
		}
	}
	slices.SortFunc(rows, func(a, b db.ListChatsRow) int {
		return cmp.Or(b.UpdatedAt.Compare(a.UpdatedAt), cmp.Compare(b.ID, a.ID))
	})
	return rows, nil
}

func (f *fakeRepo) GetForUser(_ context.Context, id, userID int64) (db.GetChatForUserRow, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.called("GetForUser"); err != nil {
		return db.GetChatForUserRow{}, err
	}
	c, role, ok := f.ownLocked(id, userID)
	if !ok {
		return db.GetChatForUserRow{}, ErrNotFound
	}
	return db.GetChatForUserRow{ID: c.ID, WorkbenchID: c.WorkbenchID, UserID: c.UserID, Title: c.Title,
		CreatedAt: c.CreatedAt, UpdatedAt: c.UpdatedAt, Role: string(role),
		MessageCount: int64(len(f.messages[c.ID])), LastMessageAt: f.lastAtLocked(c.ID)}, nil
}

// Messages gives at most limit of the chat's messages with an id below
// before, newest first, as ListMessages does.
func (f *fakeRepo) Messages(_ context.Context, chatID, before int64, limit int) ([]db.Message, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.before, f.limit = before, limit
	if err := f.called("Messages"); err != nil {
		return nil, err
	}
	var page []db.Message
	list := f.messages[chatID]
	for i := len(list) - 1; i >= 0 && len(page) < limit; i-- {
		if list[i].ID < before {
			page = append(page, list[i])
		}
	}
	return page, nil
}

// Delete deletes the user's own chat, with its messages, as DeleteChat does.
func (f *fakeRepo) Delete(_ context.Context, id, userID int64) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.called("Delete"); err != nil {
		return err
	}
	if _, _, ok := f.ownLocked(id, userID); !ok {
		return ErrNotFound
	}
	delete(f.chats, id)
	delete(f.messages, id)
	return nil
}

// MarkInterrupted records the age it is asked for, and answers
// f.interrupted. Which rows the query marks, queries_test checks.
func (f *fakeRepo) MarkInterrupted(_ context.Context, olderThan time.Duration) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.swept = append(f.swept, olderThan)
	if err := f.called("MarkInterrupted"); err != nil {
		return 0, err
	}
	return f.interrupted, nil
}

// sweeps is a copy of the ages MarkInterrupted was asked for.
func (f *fakeRepo) sweeps() []time.Duration {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.swept)
}

// add makes a chat of the user in the workbench, with n messages, the
// user's and the AI's in turn, one second apart, and returns the chat's id
// and the ids of its messages, oldest first.
func (f *fakeRepo) add(userID, workbenchID int64, n int) (int64, []int64) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.nextID++
	start := time.Date(2026, 12, 28, 9, 0, 0, 0, time.UTC)
	c := db.Chat{ID: f.nextID, WorkbenchID: workbenchID, UserID: userID, Title: "Cells", CreatedAt: start, UpdatedAt: start}
	f.chats[c.ID] = c
	ids := make([]int64, 0, n)
	for i := range n {
		f.nextID++
		role := "user"
		if i%2 == 1 {
			role = "assistant"
		}
		f.messages[c.ID] = append(f.messages[c.ID], db.Message{ID: f.nextID, ChatID: c.ID, Role: role,
			Content: "Message " + string(rune('A'+i%26)), Status: "complete", CreatedAt: start.Add(time.Duration(i) * time.Second)})
		ids = append(ids, f.nextID)
	}
	return c.ID, ids
}

// count is how many chats there are.
func (f *fakeRepo) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.chats)
}

// calledAny reports whether one of the methods was called.
func (f *fakeRepo) calledAny(names ...string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.ContainsFunc(f.calls, func(c string) bool { return slices.Contains(names, c) })
}

// wantError fails the test unless err becomes an answer with this status
// and message.
func wantError(t *testing.T, err error, status int, message string) {
	t.Helper()
	e := response.FromError(err)
	if err == nil || e.Status != status || e.Message != message {
		t.Errorf("err = %v (%d %q), want %d %q", err, e.Status, e.Message, status, message)
	}
}

// ids are the ids of the messages of a page, in its order.
func ids(page []MessageResponse) []int64 {
	list := make([]int64, 0, len(page))
	for _, m := range page {
		list = append(list, m.ID)
	}
	return list
}

// The tutor's part of the fake. It keeps the rules of its queries: a
// message goes only into the user's own chat while they are in its
// workspace, an edit only changes a question of the user, and an answer is
// finished only while it is 'streaming'.

func (f *fakeRepo) ListWorkbenchFiles(_ context.Context, workbenchID int64) ([]resource.Resource, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.called("ListWorkbenchFiles"); err != nil {
		return nil, err
	}
	return slices.Clone(f.files[workbenchID]), nil
}

// AddMessage adds the message, and marks the chat as just used, as
// AddMessage does.
func (f *fakeRepo) AddMessage(_ context.Context, chatID, userID int64, role, content, status string) (db.Message, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.called("AddMessage"); err != nil {
		return db.Message{}, err
	}
	c, _, ok := f.ownLocked(chatID, userID)
	if !ok {
		return db.Message{}, ErrNotFound
	}
	f.nextID++
	now := time.Now()
	m := db.Message{ID: f.nextID, ChatID: chatID, Role: role, Content: content, Status: status, CreatedAt: now}
	f.messages[chatID] = append(f.messages[chatID], m)
	c.UpdatedAt = now
	f.chats[chatID] = c
	return m, nil
}

// FindQuestion finds a 'user' message of the chat, as GetUserMessage does.
func (f *fakeRepo) FindQuestion(_ context.Context, chatID, messageID int64) (db.Message, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.called("FindQuestion"); err != nil {
		return db.Message{}, err
	}
	for _, m := range f.messages[chatID] {
		if m.ID == messageID && m.Role == roleUser {
			return m, nil
		}
	}
	return db.Message{}, ErrMessageNotFound
}

// EditMessage changes the user's question, and deletes the messages after
// it, as its transaction does.
func (f *fakeRepo) EditMessage(_ context.Context, chatID, messageID, userID int64, content string) (db.Message, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.called("EditMessage"); err != nil {
		return db.Message{}, err
	}
	if _, _, ok := f.ownLocked(chatID, userID); !ok {
		return db.Message{}, ErrMessageNotFound
	}
	list := f.messages[chatID]
	for i, m := range list {
		if m.ID == messageID && m.Role == roleUser {
			m.Content = content
			f.messages[chatID] = append(list[:i:i], m)
			return m, nil
		}
	}
	return db.Message{}, ErrMessageNotFound
}

// CompleteAnswer finishes a 'streaming' answer as complete, and names its
// chat while it has the default title, as its transaction does.
func (f *fakeRepo) CompleteAnswer(_ context.Context, answerID, userID int64, content, title string) (db.Message, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.called("CompleteAnswer"); err != nil {
		return db.Message{}, false, err
	}
	m, err := f.finishLocked(answerID, userID, content, statusComplete, nil)
	if err != nil {
		return db.Message{}, false, err
	}
	c := f.chats[m.ChatID]
	c.UpdatedAt = time.Now()
	titled := title != "" && c.Title == defaultTitle
	if titled {
		c.Title = title
	}
	f.chats[m.ChatID] = c
	return m, titled, nil
}

func (f *fakeRepo) FailAnswer(_ context.Context, answerID, userID int64, content, status string, errorCode *string) (db.Message, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.called("FailAnswer"); err != nil {
		return db.Message{}, err
	}
	return f.finishLocked(answerID, userID, content, status, errorCode)
}

// finishLocked is FinishAnswer: only a 'streaming' answer, in the user's
// own chat, while they are in its workspace.
func (f *fakeRepo) finishLocked(answerID, userID int64, content, status string, errorCode *string) (db.Message, error) {
	for chatID, list := range f.messages {
		for i, m := range list {
			if m.ID != answerID {
				continue
			}
			if _, _, ok := f.ownLocked(chatID, userID); !ok || m.Role != roleAssistant || m.Status != statusStreaming {
				return db.Message{}, ErrNotFound
			}
			m.Content, m.Status, m.ErrorCode = content, status, errorCode
			list[i] = m
			return m, nil
		}
	}
	return db.Message{}, ErrNotFound
}

// chatMessages is a copy of the chat's messages, oldest first.
func (f *fakeRepo) chatMessages(chatID int64) []db.Message {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.messages[chatID])
}

// chat is the chat as it is now.
func (f *fakeRepo) chat(chatID int64) db.Chat {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.chats[chatID]
}

// setTitle gives the chat a title.
func (f *fakeRepo) setTitle(chatID int64, title string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	c := f.chats[chatID]
	c.Title = title
	f.chats[chatID] = c
}

// setMessage puts m in its chat, in the place of the message with its id.
func (f *fakeRepo) setMessage(m db.Message) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for i, old := range f.messages[m.ChatID] {
		if old.ID == m.ID {
			f.messages[m.ChatID][i] = m
		}
	}
}

// leave takes the user out of the workspace.
func (f *fakeRepo) leave(workspaceID, userID int64) {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.roles[workspaceID], userID)
}
