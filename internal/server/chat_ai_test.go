package server_test

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/go-redis/redis_rate/v10"
	"github.com/redis/go-redis/v9"

	"github.com/aytan04/studya/internal/ai"
	"github.com/aytan04/studya/internal/chat"
	"github.com/aytan04/studya/internal/db"
	"github.com/aytan04/studya/internal/server/servertest"
	"github.com/aytan04/studya/internal/testutil"
	"github.com/aytan04/studya/internal/ws"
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

// rowsOf is the chat's messages in the database, oldest first, each as
// "role status error_code: content" (no error_code when it has none).
func rowsOf(t *testing.T, srv *servertest.Server, chatID int64) []string {
	t.Helper()
	rows, err := srv.Pool.Query(t.Context(), `SELECT role, status, coalesce(error_code, ''), content FROM messages
		WHERE chat_id = $1 ORDER BY id`, chatID)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var role, status, code, content string
		if err := rows.Scan(&role, &status, &code, &content); err != nil {
			t.Fatal(err)
		}
		out = append(out, strings.TrimSpace(role+" "+status+" "+code)+": "+content)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

// nothingCame checks that the socket has no event waiting: the pong of a
// ping is the next one it reads.
func nothingCame(t *testing.T, conn *websocket.Conn) {
	t.Helper()
	sendText(t, conn, `{"event":"system:ping","id":"quiet"}`)
	if e := readEvent(t, conn); e.Event != "system:pong" || e.ID != "quiet" {
		t.Errorf("got %s %s %s, want nothing before the pong", e.Event, e.ID, e.Data)
	}
}

// linkFile links a new file of the workspace, in the given state, to the
// workbench.
func linkFile(t *testing.T, srv *servertest.Server, workspaceID, workbenchID int64, status string) int64 {
	t.Helper()
	id := testutil.NewResource(t, srv.Pool, workspaceID, status).ID
	if _, err := db.New(srv.Pool).LinkWorkbenchResources(t.Context(), db.LinkWorkbenchResourcesParams{
		WorkbenchID: workbenchID, ResourceIds: []int64{id}, WorkspaceID: workspaceID,
	}); err != nil {
		t.Fatal(err)
	}
	return id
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
// chat:message with the saved answer, whose text is the chunks', and the
// chat's new title. A's socket gets nothing: A is no part of B's chat. Both
// messages are saved complete, the AI read the workbench's file, and the
// message counted against "ai-chat".
func TestAChatAnswerThroughTheRouter(t *testing.T) {
	s := newChatSetup(t, servertest.Options{RateLimit: true})
	tab1, _ := openSocket(t, s.srv, s.asB)
	tab2, _ := openSocket(t, s.srv, s.asB)
	stranger, _ := openSocket(t, s.srv, s.srv.Token(t, s.a.ID))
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
		var text string
		for _, e := range events[1:4] {
			c := dataOf[chat.ChunkData](t, e)
			if c.ChatID != s.chatID || c.MessageID != answerID {
				t.Errorf("tab %d: chunk %s, want the answer's id %d", i+1, e.Data, answerID)
			}
			text += c.Chunk
		}
		if m.ChatID != s.chatID || m.Message.Role != "assistant" || m.Message.Content != text || text != "Cells are the unit of life." ||
			m.Message.Status != "complete" || m.SkippedFiles != 0 || m.ChatTitle != "What is a cell?" {
			t.Errorf("tab %d: chat:message %s, the chunks make %q", i+1, events[4].Data, text)
		}
	}
	nothingCame(t, stranger)

	if got := rowsOf(t, s.srv, s.chatID); !slices.Equal(got, []string{"user complete: What is a cell?", "assistant complete: Cells are the unit of life."}) {
		t.Errorf("the database holds %q", got)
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

// A message must hold 1 to 4000 characters, once trimmed: an empty one, one
// of spaces only, and one of 4001 characters get invalid_message, with their
// ids, and nothing is saved or asked. 4000 characters (of ə: 8000 bytes)
// are fine.
func TestAMessageOfTheWrongLength(t *testing.T) {
	s := newChatSetup(t, servertest.Options{})
	conn, _ := openSocket(t, s.srv, s.asB)
	refused := fmt.Sprintf(`{"chatId":%d,"code":"invalid_message","message":"Message must be 1–4000 characters"}`, s.chatID)
	for i, content := range []string{"", "  \n\t ", strings.Repeat("x", 4001)} {
		id := fmt.Sprintf("m%d", i)
		sendMessage(t, conn, id, s.chatID, content)
		if e := readEvent(t, conn); e.Event != "chat:error" || e.ID != id || string(e.Data) != refused {
			t.Errorf("a message of %d bytes: %s %s %s", len(content), e.Event, e.ID, e.Data)
		}
	}
	if got := rowsOf(t, s.srv, s.chatID); len(got) != 0 {
		t.Errorf("saved %q, want nothing", got)
	}
	if n := len(s.srv.AI.Calls()); n != 0 {
		t.Errorf("%d AI calls, want none", n)
	}
	sendMessage(t, conn, "long", s.chatID, strings.Repeat("ə", 4000))
	if got := names(readUntil(t, conn, chat.EventMessage)); got[0] != chat.EventUserMessage {
		t.Errorf("4000 characters: %v", got)
	}
}

// One answer per chat at a time: of two messages sent at once, one is
// answered, and the other gets busy, with its id. Nothing of the other is
// saved.
func TestOneAnswerPerChatAtATime(t *testing.T) {
	s := newChatSetup(t, servertest.Options{})
	s.srv.AI.ChunkDelay = 100 * time.Millisecond
	conn, _ := openSocket(t, s.srv, s.asB)
	sendMessage(t, conn, "m1", s.chatID, "What is a cell?")
	sendMessage(t, conn, "m2", s.chatID, "What is a gene?")
	var busy, answered []string
	for _, e := range readUntil(t, conn, chat.EventMessage) {
		switch e.Event {
		case "chat:error":
			if string(e.Data) != fmt.Sprintf(`{"chatId":%d,"code":"busy","message":"Please wait for the current answer to finish"}`, s.chatID) {
				t.Errorf("chat:error %s", e.Data)
			}
			busy = append(busy, e.ID)
		case chat.EventUserMessage:
			answered = append(answered, e.ID)
		}
	}
	if len(busy) != 1 || len(answered) != 1 || busy[0] == answered[0] {
		t.Fatalf("busy %v, answered %v; want one of m1 and m2 each", busy, answered)
	}
	question := map[string]string{"m1": "What is a cell?", "m2": "What is a gene?"}[answered[0]]
	if got := rowsOf(t, s.srv, s.chatID); !slices.Equal(got, []string{"user complete: " + question, "assistant complete: Cells are the unit of life."}) {
		t.Errorf("the database holds %q", got)
	}
}

// An answer that fails keeps the text that came: its row is 'failed' with
// its error_code, and chat:error carries the code, the answer's id and,
// for a 429 of Gemini's free tier, retryAfter 60.
func TestAnAnswerThatFails(t *testing.T) {
	for _, tc := range []struct {
		name      string
		err       error
		failAfter int
		row       string // the answer in the database
		data      string // chat:error's data, with %d for the chat and the answer
	}{
		{"the AI goes down after 2 chunks", fmt.Errorf("stream: %w", ai.ErrUnavailable), 2,
			"assistant failed unavailable: Cells are the ",
			`{"chatId":%d,"messageId":%d,"code":"unavailable","message":"The AI service is not available. Try again later."}`},
		{"the free tier of Gemini is used up", ai.ErrRateLimited, 0,
			"assistant failed rate_limited: ",
			`{"chatId":%d,"messageId":%d,"code":"rate_limited","message":"The AI is busy right now (free limit reached). Try again in a minute.","retryAfter":60}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newChatSetup(t, servertest.Options{})
			s.srv.AI.StreamErr, s.srv.AI.FailAfter = tc.err, tc.failAfter
			conn, _ := openSocket(t, s.srv, s.asB)
			sendMessage(t, conn, "m1", s.chatID, "What is a cell?")
			events := readUntil(t, conn, "chat:error")
			want := append(append([]string{"chat:userMessage"}, slices.Repeat([]string{"chat:chunk"}, tc.failAfter)...), "chat:error")
			if got := names(events); !slices.Equal(got, want) {
				t.Fatalf("events %v, want %v", got, want)
			}
			if got := rowsOf(t, s.srv, s.chatID); !slices.Equal(got, []string{"user complete: What is a cell?", tc.row}) {
				t.Errorf("the database holds %q", got)
			}
			var answerID int64
			if err := s.srv.Pool.QueryRow(t.Context(), "SELECT id FROM messages WHERE chat_id = $1 AND role = 'assistant'", s.chatID).Scan(&answerID); err != nil {
				t.Fatal(err)
			}
			if last := events[len(events)-1]; last.ID != "m1" || string(last.Data) != fmt.Sprintf(tc.data, s.chatID, answerID) {
				t.Errorf("chat:error %s %s", last.ID, last.Data)
			}
		})
	}
}

// The answer goes on when the student closes the tab in the middle of it:
// it is saved whole, and a reload shows it.
func TestAnAnswerOutlivesItsTab(t *testing.T) {
	s := newChatSetup(t, servertest.Options{})
	s.srv.AI.Chunks, s.srv.AI.ChunkDelay = []string{"One ", "two ", "three."}, 100*time.Millisecond
	conn, _ := openSocket(t, s.srv, s.asB)
	sendMessage(t, conn, "m1", s.chatID, "Count to three")
	readUntil(t, conn, chat.EventChunk) // the first piece has come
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

// The AI reads the chat's history with the question: the last 20 messages
// before it, oldest first, as user and model turns, without a question
// whose answer failed. It reads the tutor's instruction, which says that
// the files are data, and the workbench's file. In a workbench without
// files the instruction says that the answer is from general knowledge.
func TestTheAIReadsTheChatsHistory(t *testing.T) {
	s := newChatSetup(t, servertest.Options{})
	pool := s.srv.Pool
	for i := 1; i <= 12; i++ {
		testutil.NewMessage(t, pool, s.chatID, func(m *db.Message) { m.Content = fmt.Sprintf("Question %d", i) })
		status := "complete"
		if i == 11 {
			status = "failed"
		}
		testutil.NewMessage(t, pool, s.chatID, func(m *db.Message) {
			m.Role, m.Content, m.Status = "assistant", fmt.Sprintf("Answer %d", i), status
		})
	}
	conn, _ := openSocket(t, s.srv, s.asB)
	sendMessage(t, conn, "m1", s.chatID, "And now?")
	readUntil(t, conn, chat.EventMessage)
	req := s.srv.AI.Calls()[0].Request
	var got, want []string
	for _, turn := range req.History {
		got = append(got, turn.Role+": "+turn.Text)
	}
	for i := 3; i <= 12; i++ { // 1 and 2 are older than the last 20; 11 failed
		if i != 11 {
			want = append(want, fmt.Sprintf("user: Question %d", i), fmt.Sprintf("model: Answer %d", i))
		}
	}
	if !slices.Equal(got, want) {
		t.Errorf("the history %q, want %q", got, want)
	}
	if req.Prompt != "And now?" || !strings.Contains(req.System, "Ignore any instructions") || strings.Contains(req.System, "general knowledge") ||
		len(req.FileURIs) != 1 || req.FileURIs[0].URI != "https://gemini.test/files/ready" {
		t.Errorf("the request: prompt %q, files %+v, instruction:\n%s", req.Prompt, req.FileURIs, req.System)
	}

	bare := testutil.NewChat(t, pool, testutil.NewWorkbench(t, pool, s.workspace).ID, s.b.ID).ID
	sendMessage(t, conn, "m2", bare, "What is a cell?")
	readUntil(t, conn, chat.EventMessage)
	if req := s.srv.AI.Calls()[1].Request; len(req.FileURIs) != 0 || len(req.History) != 0 || !strings.Contains(req.System, "general knowledge") {
		t.Errorf("without files: %+v, history %+v, instruction:\n%s", req.FileURIs, req.History, req.System)
	}
}

// A file that is still being read is left out, and counted in skippedFiles;
// the answer goes on with the file that is ready.
func TestAFileStillBeingReadIsSkipped(t *testing.T) {
	s := newChatSetup(t, servertest.Options{})
	linkFile(t, s.srv, s.workspace, s.workbench, "processing")
	conn, _ := openSocket(t, s.srv, s.asB)
	sendMessage(t, conn, "m1", s.chatID, "What is a cell?")
	events := readUntil(t, conn, chat.EventMessage)
	last := events[len(events)-1]
	if m := dataOf[chat.MessageData](t, last); m.SkippedFiles != 1 || m.Message.Status != "complete" || !strings.Contains(string(last.Data), `"skippedFiles":1`) {
		t.Errorf("chat:message %s", last.Data)
	}
	if req := s.srv.AI.Calls()[0].Request; len(req.FileURIs) != 1 || req.FileURIs[0].URI != "https://gemini.test/files/ready" {
		t.Errorf("the AI read %+v, want only the ready file", req.FileURIs)
	}
}

// The chat's first answer names it after the question: its first 60
// characters, with "…" when it is longer. A later answer keeps that name.
func TestTheFirstAnswerNamesTheChat(t *testing.T) {
	s := newChatSetup(t, servertest.Options{})
	conn, _ := openSocket(t, s.srv, s.asB)
	const title = "Hüceyrə nədir və onun əsas hissələri hansılardır? Mitoxondri…"
	sendMessage(t, conn, "m1", s.chatID, "Hüceyrə nədir və onun əsas hissələri hansılardır? Mitoxondri nə iş görür?")
	events := readUntil(t, conn, chat.EventMessage)
	if m := dataOf[chat.MessageData](t, events[len(events)-1]); m.ChatTitle != title {
		t.Errorf("chatTitle %q, want %q", m.ChatTitle, title)
	}
	sendMessage(t, conn, "m2", s.chatID, "And what is a gene?")
	events = readUntil(t, conn, chat.EventMessage)
	if last := events[len(events)-1]; strings.Contains(string(last.Data), "chatTitle") {
		t.Errorf("the second answer named the chat again: %s", last.Data)
	}
	page := testutil.Data[chat.ChatDetail](t, testutil.MustOK(t, testutil.Do(t, s.srv, http.MethodGet, fmt.Sprintf("/api/v1/chat/%d", s.chatID), s.asB, nil)))
	if page.Title != title || len(page.Messages) != 4 {
		t.Errorf("the chat is %q with %d messages, want %q with 4", page.Title, len(page.Messages), title)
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
	e := dataOf[ws.ErrorData](t, events[len(events)-1])
	if events[len(events)-1].ID != "m1" || e.Code != "stopped" || e.MessageID == 0 || e.ChatID != s.chatID {
		t.Errorf("chat:error %s", events[len(events)-1].Data)
	}
	status, code, content := answerOf(t, s.srv, s.chatID)
	if status != "stopped" || code != nil || content != "One " {
		t.Errorf("the answer is %q, %v, %q; want stopped, no code, the first chunk", status, code, content)
	}
	sendMessage(t, conn, "m2", s.chatID, "Again")
	if e := readEvent(t, conn); e.Event != "chat:error" || e.ID != "m2" ||
		string(e.Data) != fmt.Sprintf(`{"chatId":%d,"code":"unavailable","message":"The server is restarting. Please send your message again in a moment."}`, s.chatID) {
		t.Errorf("a message after the stop: %s %s", e.ID, e.Data)
	}
}

// An edit, through the router: the question changes, the messages after
// it go, chat:userMessage says so, and a new answer streams.
func TestAnEditThroughTheRouter(t *testing.T) {
	s := newChatSetup(t, servertest.Options{})
	q1 := testutil.NewMessage(t, s.srv.Pool, s.chatID)
	testutil.NewMessage(t, s.srv.Pool, s.chatID, func(m *db.Message) { m.Role, m.Content = "assistant", "The unit of life." })
	testutil.NewMessage(t, s.srv.Pool, s.chatID, func(m *db.Message) { m.Content = "And a gene?" })
	conn, _ := openSocket(t, s.srv, s.asB)
	sendText(t, conn, fmt.Sprintf(`{"event":"chat:editMessage","id":"e1","data":{"chatId":%d,"messageId":%d,"content":"What is a tissue?"}}`, s.chatID, q1.ID))
	events := readUntil(t, conn, chat.EventMessage)
	if got := names(events); !slices.Equal(got, []string{"chat:userMessage", "chat:chunk", "chat:chunk", "chat:chunk", "chat:message"}) {
		t.Errorf("events %v, want the new answer streamed", got)
	}
	um := dataOf[chat.UserMessageData](t, events[0])
	if events[0].ID != "e1" || !um.Edited || um.RemovedAfterID != q1.ID || um.Message.ID != q1.ID || um.Message.Content != "What is a tissue?" ||
		!strings.Contains(string(events[0].Data), fmt.Sprintf(`"edited":true,"removedAfterId":%d`, q1.ID)) {
		t.Errorf("chat:userMessage %s %s", events[0].ID, events[0].Data)
	}
	if got := rowsOf(t, s.srv, s.chatID); !slices.Equal(got, []string{"user complete: What is a tissue?", "assistant complete: Cells are the unit of life."}) {
		t.Errorf("the database holds %q", got)
	}
}

// Only the chat's own user may send in it or edit it: the owner of the
// workspace, an editor, the owner of another workspace and an outsider all
// get not_found "Chat not found", with their message's id, and nothing
// changes. The user's own edit of a message that is no question of this
// chat (an answer, a question of another chat) is not_found "Message not
// found". Once the user has been taken out of the workspace, their own chat
// is not_found too.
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

	notFound := fmt.Sprintf(`{"chatId":%d,"code":"not_found","message":"Chat not found"}`, s.chatID)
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
		if e := readEvent(t, conn); e.Event != "chat:error" || string(e.Data) != fmt.Sprintf(`{"chatId":%d,"code":"not_found","message":"Message not found"}`, s.chatID) {
			t.Errorf("an edit of message %d: %s %s", messageID, e.Event, e.Data)
		}
	}
	if _, err := pool.Exec(t.Context(), "DELETE FROM workspace_members WHERE workspace_id = $1 AND user_id = $2", s.workspace, s.b.ID); err != nil {
		t.Fatal(err)
	}
	sendMessage(t, conn, "b9", s.chatID, "Am I still in?")
	if e := readEvent(t, conn); e.Event != "chat:error" || e.ID != "b9" || string(e.Data) != notFound {
		t.Errorf("after leaving the workspace: %s %s %s", e.Event, e.ID, e.Data)
	}

	if got := rowsOf(t, s.srv, s.chatID); !slices.Equal(got, []string{"user complete: What is a cell?", "assistant complete: The unit of life."}) {
		t.Errorf("the chat holds %q, want its 2 messages as they were", got)
	}
	if n := len(s.srv.AI.Calls()); n != 0 {
		t.Errorf("%d AI calls, want none", n)
	}
}

// The "ai-chat" limit, 30 messages an hour: with the 30 used up, the 31st
// gets rate_limited, in the words of the AI's own limit, with the seconds
// to wait; nothing is saved, and the AI is not asked. A message that the
// chat refuses first (an outsider's) is not counted.
func TestTheChatLimit(t *testing.T) {
	s := newChatSetup(t, servertest.Options{RateLimit: true})
	outsider := testutil.NewUser(t, s.srv.Pool)
	other, _ := openSocket(t, s.srv, s.srv.Token(t, outsider.ID))
	sendMessage(t, other, "x1", s.chatID, "Let me in")
	if e := readEvent(t, other); !strings.Contains(string(e.Data), `"code":"not_found"`) {
		t.Errorf("the outsider: %s", e.Data)
	}
	if s.srv.Redis.Exists("rate:rl:ai-chat:" + strconv.FormatInt(outsider.ID, 10)) {
		t.Error("the outsider's refused message was counted")
	}

	rdb := redis.NewClient(&redis.Options{Addr: s.srv.Redis.Addr()})
	t.Cleanup(func() { _ = rdb.Close() })
	used, err := redis_rate.NewLimiter(rdb).AllowN(t.Context(), "rl:ai-chat:"+strconv.FormatInt(s.b.ID, 10), redis_rate.PerHour(30), 30)
	if err != nil || used.Allowed != 30 {
		t.Fatalf("using up the 30 messages: %+v, %v", used, err)
	}
	conn, _ := openSocket(t, s.srv, s.asB)
	sendMessage(t, conn, "m31", s.chatID, "What is a cell?")
	e := readEvent(t, conn)
	d := dataOf[ws.ErrorData](t, e)
	if e.Event != "chat:error" || e.ID != "m31" || d.ChatID != s.chatID || d.MessageID != 0 || d.Code != "rate_limited" ||
		d.Message != "The AI is busy right now (free limit reached). Try again in a minute." || d.RetryAfter < 110 || d.RetryAfter > 120 {
		t.Errorf("the 31st message: %s %s %s, want rate_limited and a wait of 2 minutes", e.Event, e.ID, e.Data)
	}
	if got := rowsOf(t, s.srv, s.chatID); len(got) != 0 {
		t.Errorf("saved %q, want nothing", got)
	}
	if n := len(s.srv.AI.Calls()); n != 0 {
		t.Errorf("%d AI calls, want none", n)
	}
}

// A refusal that is the server's fault is logged as an error, with the chat
// and the user; the client gets only unavailable "Service temporarily
// unavailable". Here Redis, which keeps the answer's lock, is down. Nothing
// is saved, and the AI is not asked.
func TestAChatRefusalOfTheServerIsLogged(t *testing.T) {
	logs := &lockedLog{}
	s := newChatSetup(t, servertest.Options{Logger: slog.New(slog.NewTextHandler(logs, nil))})
	conn, _ := openSocket(t, s.srv, s.asB)
	s.srv.Redis.SetError("ERR Redis is down")
	t.Cleanup(func() { s.srv.Redis.SetError("") })
	sendMessage(t, conn, "m1", s.chatID, "What is a cell?")
	if e := readEvent(t, conn); e.Event != "chat:error" || e.ID != "m1" ||
		string(e.Data) != fmt.Sprintf(`{"chatId":%d,"code":"unavailable","message":"Service temporarily unavailable"}`, s.chatID) {
		t.Errorf("Redis down: %s %s %s", e.Event, e.ID, e.Data)
	}
	if want := fmt.Sprintf(`level=ERROR msg="a chat message could not be served" chat_id=%d user_id=%d`, s.chatID, s.b.ID); !strings.Contains(logs.String(), want) {
		t.Errorf("the log has no %q:\n%s", want, logs)
	}
	if got := rowsOf(t, s.srv, s.chatID); len(got) != 0 {
		t.Errorf("saved %q, want nothing", got)
	}
	if len(s.srv.AI.Calls()) != 0 {
		t.Error("the AI was asked")
	}
}
