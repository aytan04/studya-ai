package server_test

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/go-redis/redis_rate/v10"

	"github.com/aytan04/studya/internal/chat"
	"github.com/aytan04/studya/internal/db"
	"github.com/aytan04/studya/internal/ratelimit"
	"github.com/aytan04/studya/internal/server"
	"github.com/aytan04/studya/internal/server/servertest"
	"github.com/aytan04/studya/internal/testutil"
)

// The chat's answers through the real router, the real database and real
// sockets, with the fake AI's chunks.

// readUntil reads the socket's events until one named last, and returns
// them all, in order.
func readUntil(t *testing.T, conn *websocket.Conn, last string) []socketEvent {
	t.Helper()
	var list []socketEvent
	for len(list) < 100 {
		e := readEvent(t, conn)
		list = append(list, e)
		if e.Event == last {
			return list
		}
	}
	t.Fatalf("no %s in 100 events: %+v", last, list)
	return nil
}

// names are the events' names, in order.
func names(list []socketEvent) []string {
	var out []string
	for _, e := range list {
		out = append(out, e.Event)
	}
	return out
}

// dataOf decodes an event's data.
func dataOf[T any](t *testing.T, e socketEvent) T {
	t.Helper()
	var v T
	if err := json.Unmarshal(e.Data, &v); err != nil {
		t.Fatalf("%s: %v in %s", e.Event, err, e.Data)
	}
	return v
}

// sendMessage sends chat:sendMessage with the id.
func sendMessage(t *testing.T, conn *websocket.Conn, id string, chatID int64, content string) {
	t.Helper()
	b, _ := json.Marshal(map[string]any{"event": "chat:sendMessage", "id": id, "data": map[string]any{"chatId": chatID, "content": content}})
	sendText(t, conn, string(b))
}

// answerOf is the chat's last answer in the database: its status, error
// code and text.
func answerOf(t *testing.T, srv *servertest.Server, chatID int64) (status string, code *string, content string) {
	t.Helper()
	err := srv.Pool.QueryRow(t.Context(), `SELECT status, error_code, content FROM messages
		WHERE chat_id = $1 AND role = 'assistant' ORDER BY id DESC LIMIT 1`, chatID).Scan(&status, &code, &content)
	if err != nil {
		t.Fatalf("the answer of chat %d: %v", chatID, err)
	}
	return status, code, content
}

// chatSetup is a workspace of its owner A, with B as a member, a workbench
// with a file ready for the AI, and a chat of B's in it.
type chatSetup struct {
	srv       *servertest.Server
	a, b      db.User
	workspace int64
	workbench int64
	chatID    int64
	asB       string
}

func newChatSetup(t *testing.T, opts servertest.Options) chatSetup {
	t.Helper()
	srv := servertest.New(t, opts)
	s := chatSetup{srv: srv, a: testutil.NewUser(t, srv.Pool), b: testutil.NewUser(t, srv.Pool)}
	s.workspace = testutil.NewWorkspace(t, srv.Pool, s.a.ID).ID
	testutil.AddMember(t, srv.Pool, s.workspace, s.b.ID, "member")
	s.workbench, _ = readyWorkbench(t, srv, s.workspace)
	s.asB = srv.Token(t, s.b.ID)
	s.chatID = testutil.Data[chat.ChatResponse](t, testutil.MustStatus(t, testutil.Do(t, srv, http.MethodPost, "/api/v1/chat", s.asB,
		map[string]any{"workbenchId": s.workbench}), http.StatusCreated)).ID
	srv.AI.Chunks = []string{"Cells ", "are the ", "unit of life."}
	return s
}

// A message, whole: both of B's tabs get chat:userMessage (with the id of
// the message that asked), the answer's chunks with its id, and
// chat:message with the saved answer and the chat's new title. Both
// messages are saved, the AI read the workbench's file, and the message
// counted against "ai-chat".
func TestAChatAnswerThroughTheRouter(t *testing.T) {
	s := newChatSetup(t, servertest.Options{RateLimit: true})
	tab1, _ := openSocket(t, s.srv, s.asB)
	tab2, _ := openSocket(t, s.srv, s.asB)
	sendMessage(t, tab1, "m1", s.chatID, "What is a cell?")
	var answerID int64
	for i, tab := range []*websocket.Conn{tab1, tab2} {
		events := readUntil(t, tab, chat.EventMessage)
		if got := names(events); !slices.Equal(got, []string{"chat:userMessage", "chat:chunk", "chat:chunk", "chat:chunk", "chat:message"}) {
			t.Fatalf("tab %d: events %v", i+1, got)
		}
		um := dataOf[chat.UserMessageData](t, events[0])
		if events[0].ID != "m1" || um.ChatID != s.chatID || um.Message.Role != "user" || um.Message.Content != "What is a cell?" || um.Message.Status != "complete" {
			t.Errorf("tab %d: chat:userMessage %s %s", i+1, events[0].ID, events[0].Data)
		}
		m := dataOf[chat.MessageData](t, events[4])
		answerID = m.Message.ID
		if m.ChatID != s.chatID || m.Message.Role != "assistant" || m.Message.Content != "Cells are the unit of life." ||
			m.Message.Status != "complete" || m.SkippedFiles != 0 || m.ChatTitle != "What is a cell?" {
			t.Errorf("tab %d: chat:message %s", i+1, events[4].Data)
		}
		var text string
		for _, e := range events[1:4] {
			c := dataOf[chat.ChunkData](t, e)
			if c.ChatID != s.chatID || c.MessageID != answerID {
				t.Errorf("tab %d: chunk %s, want the answer's id %d", i+1, e.Data, answerID)
			}
			text += c.Chunk
		}
		if text != "Cells are the unit of life." {
			t.Errorf("tab %d: the chunks make %q", i+1, text)
		}
	}

	page := testutil.Data[chat.ChatDetail](t, testutil.MustOK(t, testutil.Do(t, s.srv, http.MethodGet, fmt.Sprintf("/api/v1/chat/%d", s.chatID), s.asB, nil)))
	if page.Title != "What is a cell?" || len(page.Messages) != 2 || page.Messages[1].ID != answerID ||
		page.Messages[0].Status != "complete" || page.Messages[1].Status != "complete" || page.Messages[1].Content != "Cells are the unit of life." {
		t.Errorf("GET /chat/:id: %+v", page)
	}
	calls := s.srv.AI.Calls()
	if len(calls) != 1 || !calls[0].Stream || calls[0].Request.Prompt != "What is a cell?" ||
		len(calls[0].Request.FileURIs) != 1 || calls[0].Request.FileURIs[0].URI != "https://gemini.test/files/ready" {
		t.Errorf("the AI was asked %+v", calls)
	}
	if !s.srv.Redis.Exists("rate:rl:ai-chat:" + strconv.FormatInt(s.b.ID, 10)) {
		t.Error("the message was not counted against ai-chat")
	}
}

// The socket's reader does not wait for the AI: a ping sent while an
// answer is being written gets its pong before the answer's first chunk.
func TestTheSocketReadsOnWhileTheAIAnswers(t *testing.T) {
	s := newChatSetup(t, servertest.Options{})
	s.srv.AI.Chunks, s.srv.AI.ChunkDelay = []string{"Slow ", "answer."}, 300*time.Millisecond
	conn, _ := openSocket(t, s.srv, s.asB)
	sendMessage(t, conn, "m1", s.chatID, "What is a cell?")
	sendText(t, conn, `{"event":"system:ping","id":"p1"}`)
	got := names(readUntil(t, conn, chat.EventMessage))
	pong, chunk := slices.Index(got, "system:pong"), slices.Index(got, "chat:chunk")
	if pong < 0 || chunk < 0 || pong > chunk {
		t.Errorf("events %v: want the pong before the first chunk", got)
	}
}

// The answer goes on when the student closes the tab: it is saved whole,
// and a reload shows it.
func TestAnAnswerOutlivesItsTab(t *testing.T) {
	s := newChatSetup(t, servertest.Options{})
	s.srv.AI.Chunks, s.srv.AI.ChunkDelay = []string{"One ", "two ", "three."}, 100*time.Millisecond
	conn, _ := openSocket(t, s.srv, s.asB)
	sendMessage(t, conn, "m1", s.chatID, "Count to three")
	if e := readEvent(t, conn); e.Event != chat.EventUserMessage {
		t.Fatalf("got %+v, want chat:userMessage", e)
	}
	if err := conn.Close(websocket.StatusNormalClosure, "the tab is closed"); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		status, _, content := answerOf(t, s.srv, s.chatID)
		if status == "complete" {
			if content != "One two three." {
				t.Errorf("the saved answer %q", content)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the answer is %q after 5s, want complete", status)
		}
		time.Sleep(20 * time.Millisecond)
	}
	page := testutil.Data[chat.ChatDetail](t, testutil.MustOK(t, testutil.Do(t, s.srv, http.MethodGet, fmt.Sprintf("/api/v1/chat/%d", s.chatID), s.asB, nil)))
	if len(page.Messages) != 2 || page.Messages[1].Content != "One two three." {
		t.Errorf("the reload shows %+v", page.Messages)
	}
}

// The server's shutdown (Hub.StopWork, as main calls it) gives an answer
// its grace, then stops it: it is saved 'stopped' with the text that came,
// and its socket hears chat:error "stopped". A message after that is
// refused at once: the server is restarting.
func TestTheShutdownStopsAnAnswer(t *testing.T) {
	s := newChatSetup(t, servertest.Options{})
	s.srv.AI.Chunks, s.srv.AI.ChunkDelay = []string{"One ", "two ", "three ", "four."}, 200*time.Millisecond
	conn, _ := openSocket(t, s.srv, s.asB)
	sendMessage(t, conn, "m1", s.chatID, "Count to four")
	readUntil(t, conn, chat.EventChunk)
	cut, err := s.srv.Hub.StopWork(50*time.Millisecond, 5*time.Second)
	if cut != 1 || err != nil {
		t.Fatalf("StopWork = %d, %v; want the answer stopped", cut, err)
	}
	events := readUntil(t, conn, "chat:error")
	e := dataOf[chat.AnswerErrorData](t, events[len(events)-1])
	if events[len(events)-1].ID != "m1" || e.Code != "stopped" || e.MessageID == 0 || e.ChatID != s.chatID {
		t.Errorf("chat:error %s", events[len(events)-1].Data)
	}
	status, code, content := answerOf(t, s.srv, s.chatID)
	if status != "stopped" || code != nil || content != "One " {
		t.Errorf("the answer is %q, %v, %q; want stopped, no code, the first chunk", status, code, content)
	}
	sendMessage(t, conn, "m2", s.chatID, "Again")
	if e := readEvent(t, conn); e.Event != "chat:error" || e.ID != "m2" ||
		string(e.Data) != fmt.Sprintf(`{"chatId":%d,"message":"The server is restarting. Please send your message again in a moment."}`, s.chatID) {
		t.Errorf("a message after the stop: %s %s", e.ID, e.Data)
	}
}

// An edit, through the router: the question changes, the messages after
// it go, chat:userMessage says so, and a new answer comes.
func TestAnEditThroughTheRouter(t *testing.T) {
	s := newChatSetup(t, servertest.Options{})
	q1 := testutil.NewMessage(t, s.srv.Pool, s.chatID)
	a1 := testutil.NewMessage(t, s.srv.Pool, s.chatID, func(m *db.Message) { m.Role, m.Content = "assistant", "The unit of life." })
	testutil.NewMessage(t, s.srv.Pool, s.chatID, func(m *db.Message) { m.Content = "And a gene?" })
	conn, _ := openSocket(t, s.srv, s.asB)
	sendText(t, conn, fmt.Sprintf(`{"event":"chat:editMessage","id":"e1","data":{"chatId":%d,"messageId":%d,"content":"What is a tissue?"}}`, s.chatID, q1.ID))
	events := readUntil(t, conn, chat.EventMessage)
	um := dataOf[chat.UserMessageData](t, events[0])
	if events[0].ID != "e1" || !um.Edited || um.RemovedAfterID != q1.ID || um.Message.ID != q1.ID || um.Message.Content != "What is a tissue?" ||
		!strings.Contains(string(events[0].Data), fmt.Sprintf(`"edited":true,"removedAfterId":%d`, q1.ID)) {
		t.Errorf("chat:userMessage %s %s", events[0].ID, events[0].Data)
	}
	var contents []string
	rows, err := s.srv.Pool.Query(t.Context(), "SELECT id, content FROM messages WHERE chat_id = $1 ORDER BY id", s.chatID)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var id int64
		var content string
		if err := rows.Scan(&id, &content); err != nil {
			t.Fatal(err)
		}
		if id == a1.ID {
			t.Error("the old answer is still there")
		}
		contents = append(contents, content)
	}
	rows.Close()
	if !slices.Equal(contents, []string{"What is a tissue?", "Cells are the unit of life."}) {
		t.Errorf("the chat holds %q", contents)
	}
}

// Only the chat's own user may send in it or edit it: the owner of the
// workspace, an editor, the owner of another workspace and an outsider all
// get "Chat not found", with their message's id, and nothing changes. The
// user's own edit of a message that is no question of this chat is
// "Message not found".
func TestChatSocketIsolation(t *testing.T) {
	s := newChatSetup(t, servertest.Options{})
	pool := s.srv.Pool
	editor, other, outsider := testutil.NewUser(t, pool), testutil.NewUser(t, pool), testutil.NewUser(t, pool)
	testutil.AddMember(t, pool, s.workspace, editor.ID, "editor")
	testutil.NewWorkspace(t, pool, other.ID)
	q1 := testutil.NewMessage(t, pool, s.chatID)
	a1 := testutil.NewMessage(t, pool, s.chatID, func(m *db.Message) { m.Role, m.Content = "assistant", "The unit of life." })
	secondBench := testutil.NewWorkbench(t, pool, s.workspace).ID
	otherChat := testutil.NewChat(t, pool, secondBench, s.b.ID)
	q2 := testutil.NewMessage(t, pool, otherChat.ID)

	notFound := fmt.Sprintf(`{"chatId":%d,"message":"Chat not found"}`, s.chatID)
	for _, u := range []db.User{s.a, editor, other, outsider} {
		conn, _ := openSocket(t, s.srv, s.srv.Token(t, u.ID))
		sendMessage(t, conn, "x1", s.chatID, "Let me in")
		sendText(t, conn, fmt.Sprintf(`{"event":"chat:editMessage","id":"x2","data":{"chatId":%d,"messageId":%d,"content":"Mine now"}}`, s.chatID, q1.ID))
		got := map[string]string{}
		for range 2 {
			e := readEvent(t, conn)
			if e.Event != "chat:error" {
				t.Fatalf("user %d got %s %s", u.ID, e.Event, e.Data)
			}
			got[e.ID] = string(e.Data)
		}
		if got["x1"] != notFound || got["x2"] != notFound {
			t.Errorf("user %d got %v, want Chat not found twice", u.ID, got)
		}
	}
	conn, _ := openSocket(t, s.srv, s.asB)
	for i, messageID := range []int64{q2.ID, a1.ID} {
		sendText(t, conn, fmt.Sprintf(`{"event":"chat:editMessage","id":"b%d","data":{"chatId":%d,"messageId":%d,"content":"Changed"}}`, i, s.chatID, messageID))
		if e := readEvent(t, conn); e.Event != "chat:error" || string(e.Data) != fmt.Sprintf(`{"chatId":%d,"message":"Message not found"}`, s.chatID) {
			t.Errorf("an edit of message %d: %s %s", messageID, e.Event, e.Data)
		}
	}

	var n int
	var changed bool
	if err := pool.QueryRow(t.Context(), `SELECT count(*), bool_or(content <> 'What is a cell?' AND role = 'user') FROM messages WHERE chat_id = $1`,
		s.chatID).Scan(&n, &changed); err != nil || n != 2 || changed {
		t.Errorf("the chat has %d messages, changed %v (%v); want the 2, as they were", n, changed, err)
	}
	if n := len(s.srv.AI.Calls()); n != 0 {
		t.Errorf("%d AI calls, want none", n)
	}
}

// refuseAIChat is the rate limiter with "ai-chat" used up: every other
// limit counts as usual. It keeps the limits that "ai-chat" was asked with.
type refuseAIChat struct {
	ratelimit.Limiter
	mu     sync.Mutex
	limits []redis_rate.Limit
}

func (l *refuseAIChat) Allow(ctx context.Context, key string, limit redis_rate.Limit) (*redis_rate.Result, error) {
	if !strings.HasPrefix(key, "rl:ai-chat:") {
		return l.Limiter.Allow(ctx, key, limit)
	}
	l.mu.Lock()
	l.limits = append(l.limits, limit)
	l.mu.Unlock()
	return &redis_rate.Result{Limit: limit, Allowed: 0, RetryAfter: 41500 * time.Millisecond}, nil
}

// Past the "ai-chat" limit (30 messages an hour), a message gets chat:error
// "Too many requests" with the seconds to wait, nothing is saved, and the
// AI is not asked. A message that the chat refuses (an outsider's) is not
// counted at all.
func TestTheChatLimit(t *testing.T) {
	limiter := &refuseAIChat{}
	s := newChatSetup(t, servertest.Options{RateLimit: true, Change: func(d *server.Deps) {
		limiter.Limiter = d.Limiter
		d.Limiter = limiter
	}})
	conn, _ := openSocket(t, s.srv, s.asB)
	sendMessage(t, conn, "m1", s.chatID, "What is a cell?")
	if e := readEvent(t, conn); e.Event != "chat:error" || e.ID != "m1" ||
		string(e.Data) != fmt.Sprintf(`{"chatId":%d,"message":"Too many requests, try again later","retryAfter":42}`, s.chatID) {
		t.Errorf("past the limit: %s %s %s", e.Event, e.ID, e.Data)
	}
	if len(limiter.limits) != 1 || limiter.limits[0] != redis_rate.PerHour(30) {
		t.Errorf("ai-chat was counted with %v, want 30 an hour", limiter.limits)
	}
	var n int
	if err := s.srv.Pool.QueryRow(t.Context(), "SELECT count(*) FROM messages WHERE chat_id = $1", s.chatID).Scan(&n); err != nil || n != 0 {
		t.Errorf("%d messages saved (%v), want none", n, err)
	}
	if len(s.srv.AI.Calls()) != 0 {
		t.Error("the AI was asked")
	}

	outsider := testutil.NewUser(t, s.srv.Pool)
	other, _ := openSocket(t, s.srv, s.srv.Token(t, outsider.ID))
	sendMessage(t, other, "x1", s.chatID, "Let me in")
	if e := readEvent(t, other); !strings.Contains(string(e.Data), "Chat not found") {
		t.Errorf("the outsider: %s", e.Data)
	}
	if len(limiter.limits) != 1 {
		t.Errorf("the outsider's refused message was counted: %v", limiter.limits)
	}
}

// A refusal that is the server's fault is logged as an error, with the chat
// and the user; the client gets only "Service temporarily unavailable".
// Here Redis, which keeps the answer's lock, is down. Nothing is saved, and
// the AI is not asked.
func TestAChatRefusalOfTheServerIsLogged(t *testing.T) {
	logs := &lockedLog{}
	s := newChatSetup(t, servertest.Options{Logger: slog.New(slog.NewTextHandler(logs, nil))})
	conn, _ := openSocket(t, s.srv, s.asB)
	s.srv.Redis.SetError("ERR Redis is down")
	t.Cleanup(func() { s.srv.Redis.SetError("") })
	sendMessage(t, conn, "m1", s.chatID, "What is a cell?")
	if e := readEvent(t, conn); e.Event != "chat:error" || e.ID != "m1" ||
		string(e.Data) != fmt.Sprintf(`{"chatId":%d,"message":"Service temporarily unavailable"}`, s.chatID) {
		t.Errorf("Redis down: %s %s %s", e.Event, e.ID, e.Data)
	}
	if want := fmt.Sprintf(`level=ERROR msg="a chat message could not be served" chat_id=%d user_id=%d`, s.chatID, s.b.ID); !strings.Contains(logs.String(), want) {
		t.Errorf("the log has no %q:\n%s", want, logs)
	}
	var n int
	if err := s.srv.Pool.QueryRow(t.Context(), "SELECT count(*) FROM messages WHERE chat_id = $1", s.chatID).Scan(&n); err != nil || n != 0 {
		t.Errorf("%d messages saved (%v), want none", n, err)
	}
	if len(s.srv.AI.Calls()) != 0 {
		t.Error("the AI was asked")
	}
}
