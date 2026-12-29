package chat

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/aytan04/studya/internal/ai"
	"github.com/aytan04/studya/internal/aigen"
	"github.com/aytan04/studya/internal/db"
	"github.com/aytan04/studya/internal/observability/sentrytest"
	"github.com/aytan04/studya/internal/resource"
	"github.com/aytan04/studya/internal/response"
	"github.com/aytan04/studya/internal/ws"
)

// panicky is a Generator whose stream panics.
type panicky struct{ aigen.NoModel }

func (panicky) StreamText(context.Context, ai.Request, func(string) error) (ai.StreamResult, error) {
	panic("a bug in the stream")
}

// tooMany is the 429 of the "ai-chat" limit, as ratelimit.Builder.ForUser
// gives it.
func tooMany(wait time.Duration) error {
	e := response.TooManyRequests()
	e.RetryAfter = wait
	return e
}

// The whole of a message: chat:userMessage with the request's id, the
// chunks in order with the answer's id, then chat:message with the saved
// answer; both messages saved; the chat named after its first question; the
// lock taken for 3 minutes and given back; the limit counted once; what the
// AI read; and a log line without a word of the texts.
func TestSendMessage(t *testing.T) {
	tt := newTutorTest(t)
	if err := tt.send("  What is a cell?  "); err != nil {
		t.Fatal(err)
	}
	all := tt.out.all()
	if got := tt.out.names(); !slices.Equal(got, []string{EventUserMessage, EventChunk, EventChunk, EventChunk, EventMessage}) {
		t.Fatalf("events %v", got)
	}
	for _, e := range all {
		if e.userID != member {
			t.Errorf("%s went to user %d, want the member", e.event.Event, e.userID)
		}
	}
	msgs := tt.repo.chatMessages(tt.chatID)
	if len(msgs) != 2 {
		t.Fatalf("%d messages saved, want the question and the answer", len(msgs))
	}
	question, answer := msgs[0], msgs[1]
	if question.Role != "user" || question.Content != "What is a cell?" || question.Status != "complete" || question.ErrorCode != nil {
		t.Errorf("the question: %+v", question)
	}
	if answer.Role != "assistant" || answer.Content != "Cells are the unit of life." || answer.Status != "complete" || answer.ErrorCode != nil {
		t.Errorf("the answer: %+v", answer)
	}

	um, _ := all[0].event.Data.(UserMessageData)
	if all[0].event.ID != "r1" || um.ChatID != tt.chatID || um.Message.ID != question.ID || um.Message.Content != "What is a cell?" ||
		um.Message.Role != "user" || um.Message.Status != "complete" || um.Edited || um.RemovedAfterID != 0 {
		t.Errorf("chat:userMessage %+v", all[0].event)
	}
	for i, want := range []string{"Cells ", "are the ", "unit of life."} {
		if e := all[1+i].event; e.ID != "" || e.Data != (ChunkData{ChatID: tt.chatID, MessageID: answer.ID, Chunk: want}) {
			t.Errorf("chunk %d: %+v", i, e)
		}
	}
	m, _ := all[4].event.Data.(MessageData)
	if all[4].event.ID != "" || m.ChatID != tt.chatID || m.Message.ID != answer.ID || m.Message.Content != "Cells are the unit of life." ||
		m.Message.Status != "complete" || m.SkippedFiles != 0 || m.ChatTitle != "What is a cell?" {
		t.Errorf("chat:message %+v", all[4].event)
	}
	if c := tt.repo.chat(tt.chatID); c.Title != "What is a cell?" {
		t.Errorf("the chat's title is %q", c.Title)
	}

	if !slices.Equal(tt.locks.taken, []string{fmt.Sprintf("ai:chat:%d", tt.chatID)}) || tt.locks.ttls[0] != 3*time.Minute || tt.locks.unlocks != 1 {
		t.Errorf("locks %v %v, %d unlocks; want ai:chat:<id> for 3m, given back", tt.locks.taken, tt.locks.ttls, tt.locks.unlocks)
	}
	if !slices.Equal(tt.limit.counted, []int64{member}) {
		t.Errorf("the limit counted %v, want the member once", tt.limit.counted)
	}

	calls := tt.gen.Calls()
	if len(calls) != 1 || !calls[0].Stream {
		t.Fatalf("AI calls %+v, want one stream", calls)
	}
	req := calls[0].Request
	if req.System != tutorInstruction || len(req.History) != 0 || req.Prompt != "What is a cell?" ||
		!slices.Equal(req.FileURIs, []ai.FileRef{{URI: "gemini://501", MIMEType: "application/pdf"}, {URI: "gemini://502", MIMEType: "application/pdf"}}) ||
		req.Temperature == nil || *req.Temperature != 0.7 || req.MaxOutputTokens != 2048 {
		t.Errorf("the AI was asked %+v", req)
	}

	logs := tt.logs.String()
	for _, want := range []string{
		fmt.Sprintf(`level=INFO msg="chat answer done" chat_id=%d message_id=%d user_id=3 `, tt.chatID, answer.ID),
		" files_used=2 files_skipped=0 history=0 duration=",
		" input_tokens=120 output_tokens=30 thinking_tokens=5 finish_reason=STOP status=complete\n",
	} {
		if !strings.Contains(logs, want) {
			t.Errorf("the log has no %q:\n%s", want, logs)
		}
	}
	for _, text := range []string{"What is a cell", "Cells are", "unit of life"} {
		if strings.Contains(logs, text) {
			t.Errorf("the log holds %q:\n%s", text, logs)
		}
	}
}

// A message that is refused gets its error, for the chat:error of its
// socket. Nothing is saved, nothing is sent, the AI is not asked, and the
// limit counts it only when the limit itself refuses it.
func TestSendMessageRefusals(t *testing.T) {
	own := func(tt *tutorTest) int64 { return tt.chatID }
	tests := []struct {
		name    string
		setup   func(tt *tutorTest)
		userID  int64
		chatID  func(tt *tutorTest) int64
		content string
		status  int
		message string
		counted int
	}{
		{"empty", nil, member, own, "", 400, "Message must be 1–4000 characters", 0},
		{"only spaces", nil, member, own, " \n\t ", 400, "Message must be 1–4000 characters", 0},
		{"only NUL characters", nil, member, own, strings.Repeat(string(rune(0)), 3), 400, "Message must be 1–4000 characters", 0},
		{"4001 characters", nil, member, own, strings.Repeat("ə", 4001), 400, "Message must be 1–4000 characters", 0},
		{"the owner of the workspace", nil, owner, own, "Hi", 404, "Chat not found", 0},
		{"an editor", nil, editor, own, "Hi", 404, "Chat not found", 0},
		{"an outsider", nil, outsider, own, "Hi", 404, "Chat not found", 0},
		{"a chat that does not exist", nil, member, func(*tutorTest) int64 { return 999999 }, "Hi", 404, "Chat not found", 0},
		{"the member left the workspace", func(tt *tutorTest) { tt.repo.leave(wsID, member) }, member, own, "Hi", 404, "Chat not found", 0},
		{"an answer is being written", func(tt *tutorTest) { tt.locks.held[answerLockKey(tt.chatID)] = true }, member, own, "Hi",
			409, "Please wait for the current answer to finish", 0},
		{"Redis does not answer", func(tt *tutorTest) { tt.locks.err = errors.New("connection refused") }, member, own, "Hi",
			503, "Service temporarily unavailable", 0},
		{"too many messages", func(tt *tutorTest) { tt.limit.err = tooMany(42 * time.Second) }, member, own, "Hi",
			429, "Too many requests, try again later", 1},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			tt := newTutorTest(t)
			if tc.setup != nil {
				tc.setup(tt)
			}
			chatID := tc.chatID(tt)
			err := tt.tutor.SendMessage(context.Background(), tc.userID, chatID, tc.content, "r1")
			wantError(t, err, tc.status, tc.message)
			if tc.status == 429 && response.FromError(err).RetryAfter != 42*time.Second {
				t.Errorf("the 429 waits %v, want the limit's 42s", response.FromError(err).RetryAfter)
			}
			if tt.repo.calledAny("AddMessage") || len(tt.repo.chatMessages(tt.chatID)) != 0 {
				t.Error("something was saved")
			}
			if got := tt.out.all(); len(got) != 0 {
				t.Errorf("events went out: %v", tt.out.names())
			}
			if len(tt.gen.Calls()) != 0 {
				t.Error("the AI was asked")
			}
			if n := tt.limit.times(); n != tc.counted {
				t.Errorf("the limit counted %d times, want %d", n, tc.counted)
			}
			if tc.status != 409 && tt.locks.isHeld(answerLockKey(chatID)) {
				t.Error("the lock is still held")
			}
		})
	}
}

// The text: trimmed, without NUL characters, 4000 characters at most, and
// a character is a character, not a byte.
func TestCheckText(t *testing.T) {
	nul := string(rune(0))
	for _, tc := range []struct{ in, want string }{
		{"  What is a cell?\n", "What is a cell?"},
		{"Wh" + nul + "at" + nul, "What"},
		{strings.Repeat("ə", 4000), strings.Repeat("ə", 4000)},
		{" " + strings.Repeat("x", 4000) + " ", strings.Repeat("x", 4000)},
	} {
		got, err := checkText(tc.in)
		if err != nil || got != tc.want {
			t.Errorf("checkText(%.20q) = %.20q, %v; want %.20q", tc.in, got, err, tc.want)
		}
	}
	tt := newTutorTest(t)
	if err := tt.send(strings.Repeat("ə", 4000)); err != nil {
		t.Fatalf("4000 characters: %v", err)
	}
	if q := tt.repo.chatMessages(tt.chatID)[0]; utf8.RuneCountInString(q.Content) != 4000 {
		t.Errorf("the question has %d characters, want 4000", utf8.RuneCountInString(q.Content))
	}
}

// The workbench's files: those ready go to the AI, at most ten, the lowest
// ids first. The rest are counted in skippedFiles: still being read,
// failed, past the ten, or without a copy. No file is no error: the AI is
// told that it answers from general knowledge.
func TestMaterials(t *testing.T) {
	ready := func(id int64) resource.Resource { return resource.Resource{ID: id, ExtractionStatus: "done"} }
	var twelve []resource.Resource
	for id := int64(1); id <= 12; id++ {
		twelve = append(twelve, ready(id))
	}
	uris := func(ids ...int64) []string {
		var list []string
		for _, id := range ids {
			list = append(list, fmt.Sprintf("gemini://%d", id))
		}
		return list
	}
	tests := []struct {
		name    string
		files   []resource.Resource
		fail    map[int64]error
		want    []string
		skipped int
	}{
		{"none linked", nil, nil, nil, 0},
		{"some not ready", []resource.Resource{ready(1), {ID: 2, ExtractionStatus: "pending"}, {ID: 3, ExtractionStatus: "processing"},
			{ID: 4, ExtractionStatus: "failed"}, {ID: 5, ExtractionStatus: "skipped"}}, nil, uris(1, 5), 3},
		{"none ready", []resource.Resource{{ID: 2, ExtractionStatus: "pending"}}, nil, nil, 1},
		{"eleven ready", twelve[:11], nil, uris(1, 2, 3, 4, 5, 6, 7, 8, 9, 10), 1},
		{"twelve ready", twelve, nil, uris(1, 2, 3, 4, 5, 6, 7, 8, 9, 10), 2},
		{"a copy fails", []resource.Resource{ready(1), ready(2)}, map[int64]error{1: errors.New("Gemini cannot read the file")}, uris(2), 1},
		{"every copy fails", []resource.Resource{ready(1), ready(2)}, map[int64]error{1: ai.ErrUnavailable, 2: ai.ErrRateLimited}, nil, 2},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			tt := newTutorTest(t)
			tt.repo.files[bench] = tc.files
			tt.files.fail = tc.fail
			if err := tt.send("What is a cell?"); err != nil {
				t.Fatal(err)
			}
			req := tt.gen.Calls()[0].Request
			var got []string
			for _, f := range req.FileURIs {
				got = append(got, f.URI)
			}
			if !slices.Equal(got, tc.want) {
				t.Errorf("the AI read %v, want %v", got, tc.want)
			}
			if wantSystem := systemInstruction(len(tc.want) > 0); req.System != wantSystem {
				t.Errorf("the instruction:\n%s\nwant:\n%s", req.System, wantSystem)
			}
			if len(tc.want) == 0 && !strings.HasSuffix(req.System, "say that you are answering from general knowledge.") {
				t.Errorf("without files the instruction does not say so:\n%s", req.System)
			}
			e, ok := tt.out.last(EventMessage)
			if !ok || e.Data.(MessageData).SkippedFiles != tc.skipped {
				t.Errorf("chat:message %+v, want skippedFiles %d", e, tc.skipped)
			}
			if want := fmt.Sprintf(" files_used=%d files_skipped=%d ", len(tc.want), tc.skipped); !strings.Contains(tt.logs.String(), want) {
				t.Errorf("the log has no %q:\n%s", want, tt.logs)
			}
		})
	}
}

// The copies have materialsBudget: one that is not ready then is left out,
// and the answer goes on without it.
func TestMaterialsBudget(t *testing.T) {
	tt := newTutorTest(t)
	tt.tutor.materialsBudget = 50 * time.Millisecond
	tt.files.block = make(chan struct{}) // never ready
	done := make(chan error, 1)
	go func() { done <- tt.send("What is a cell?") }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(3 * time.Second):
		close(tt.files.block)
		t.Fatalf("the answer waited for the copies past their budget of 50ms (it ended with %v)", <-done)
	}
	if a := tt.answerOf(t); a.Status != "complete" || len(tt.gen.Calls()[0].Request.FileURIs) != 0 {
		t.Errorf("the answer %+v with files %v, want complete, without them", a, tt.gen.Calls()[0].Request.FileURIs)
	}
	if e, _ := tt.out.last(EventMessage); e.Data.(MessageData).SkippedFiles != 2 {
		t.Errorf("chat:message %+v, want 2 skipped", e)
	}
}

// The AI reads the chat's earlier questions with their complete answers,
// oldest first, as user and model turns; a question whose answer failed is
// left out with it. The tutor asks for the 20 messages before the question.
func TestHistory(t *testing.T) {
	tt := newTutorTest(t)
	chatID, ids := tt.repo.add(member, bench, 6) // A user, B assistant, C, D, E, F
	failed := tt.repo.chatMessages(chatID)[3]
	failed.Status = statusFailed
	tt.repo.setMessage(failed)
	if err := tt.tutor.SendMessage(context.Background(), member, chatID, "And a gene?", "r1"); err != nil {
		t.Fatal(err)
	}
	want := []ai.Turn{{Role: "user", Text: "Message A"}, {Role: "model", Text: "Message B"},
		{Role: "user", Text: "Message E"}, {Role: "model", Text: "Message F"}}
	if got := tt.gen.Calls()[0].Request.History; !slices.Equal(got, want) {
		t.Errorf("history %+v, want %+v", got, want)
	}
	question := tt.repo.chatMessages(chatID)[6]
	if tt.repo.before != question.ID || tt.repo.limit != 20 || question.ID <= ids[5] {
		t.Errorf("Messages was asked for %d before %d, want 20 before the question %d", tt.repo.limit, tt.repo.before, question.ID)
	}
	if !strings.Contains(tt.logs.String(), " history=4 ") {
		t.Errorf("the log has no history=4:\n%s", tt.logs)
	}
}

// turnsOf takes the pairs of a question and its complete answer, from the
// newest back, until they pass 12,000 characters; it gives them oldest
// first.
func TestTurnsOf(t *testing.T) {
	msg := func(id int64, role, status, content string) db.Message {
		return db.Message{ID: id, Role: role, Status: status, Content: content}
	}
	newestFirst := func(list ...db.Message) []db.Message {
		slices.Reverse(list)
		return list
	}
	q := func(id int64, text string) db.Message { return msg(id, "user", "complete", text) }
	a := func(id int64, status, text string) db.Message { return msg(id, "assistant", status, text) }
	six := strings.Repeat("x", 3000)
	tests := []struct {
		name string
		msgs []db.Message
		want []string // "user:text" or "model:text"
	}{
		{"none", nil, nil},
		{"one pair", newestFirst(q(1, "Q1"), a(2, "complete", "A1")), []string{"user:Q1", "model:A1"}},
		{"a question without an answer", newestFirst(q(1, "Q1"), a(2, "complete", "A1"), q(3, "Q2")), []string{"user:Q1", "model:A1"}},
		{"stopped and streaming answers", newestFirst(q(1, "Q1"), a(2, "stopped", "A1"), q(3, "Q2"), a(4, "streaming", ""), q(5, "Q3"), a(6, "complete", "A3")),
			[]string{"user:Q3", "model:A3"}},
		{"two questions in a row", newestFirst(q(1, "Q1"), q(2, "Q2"), a(3, "complete", "A2")), []string{"user:Q2", "model:A2"}},
		{"the last two questions got no answer", newestFirst(q(1, "Q1"), a(2, "complete", "A1"), q(3, "Q2"), q(4, "Q3")),
			[]string{"user:Q1", "model:A1"}},
		{"two answers in a row", newestFirst(q(1, "Q1"), a(2, "complete", "A1"), a(3, "complete", "A2")), []string{"user:Q1", "model:A1"}},
		{"an empty answer", newestFirst(q(1, "Q1"), a(2, "complete", " "), q(3, "Q2"), a(4, "complete", "A2")), []string{"user:Q2", "model:A2"}},
		{"12,000 characters fit", newestFirst(q(1, six), a(2, "complete", six), q(3, six), a(4, "complete", six)),
			[]string{"user:" + six, "model:" + six, "user:" + six, "model:" + six}},
		{"one more does not", newestFirst(q(1, "Q"), a(2, "complete", "A"), q(3, six), a(4, "complete", six), q(5, six), a(6, "complete", six)),
			[]string{"user:" + six, "model:" + six, "user:" + six, "model:" + six}},
		{"past the limit, older pairs stay out too", newestFirst(q(1, "Q"), a(2, "complete", "A"), q(3, six+six), a(4, "complete", "B"),
			q(5, six), a(6, "complete", six)), []string{"user:" + six, "model:" + six}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var got []string
			for _, turn := range turnsOf(tc.msgs) {
				got = append(got, turn.Role+":"+turn.Text)
			}
			if !slices.Equal(got, tc.want) {
				t.Errorf("turns %.80q, want %.80q", got, tc.want)
			}
		})
	}
}

// An answer that fails keeps the text that came, and is saved 'failed'
// with its error code (one that the server's stop cut: 'stopped', without
// one). chat:error goes to the user's sockets with the request's id: the
// code, the message, and for a 429 the seconds to wait. No chat:message
// comes, the chat keeps its title, and the lock is given back.
func TestAnswerFailures(t *testing.T) {
	tests := []struct {
		name, status, code, event, message string
		err                                error
		retry                              int
	}{
		{"rate limited", "failed", "rate_limited", "rate_limited", "The AI is busy right now (free limit reached). Try again in a minute.",
			ai.RateLimitError(17 * time.Second), 60},
		{"unavailable", "failed", "unavailable", "unavailable", "The AI service is not available. Try again later.",
			fmt.Errorf("%w: 503", ai.ErrUnavailable), 0},
		{"timeout", "failed", "timeout", "timeout", "The AI took too long. Try a shorter question.",
			fmt.Errorf("%w: %w", ai.ErrUnavailable, context.DeadlineExceeded), 0},
		{"unusable", "failed", "invalid_output", "invalid_output", "The AI could not answer this. Try asking in another way.",
			fmt.Errorf("%w: finish reason SAFETY", ai.ErrInvalidOutput), 0},
		{"cut", "failed", "truncated", "truncated", "The answer was too long, so it was cut off.",
			fmt.Errorf("%w (finish reason MAX_TOKENS)", ai.ErrTruncated), 0},
		{"no key", "failed", "not_configured", "not_configured", "AI is not configured on this server.", ai.ErrNotConfigured, 0},
		{"a key that Gemini refuses", "failed", "unavailable", "unavailable", "The AI service is not available. Try again later.", ai.ErrBadAPIKey, 0},
		{"a model that Gemini does not know", "failed", "unavailable", "unavailable", "The AI service is not available. Try again later.", ai.ErrBadModel, 0},
		{"refused by Gemini", "failed", "internal", "internal", "Something went wrong with this answer. Please try again.",
			errors.New("Error 400, Message: Request contains an invalid argument."), 0},
		{"the server stops", "stopped", "", "stopped", "The server is restarting, so the answer was stopped. Please send your message again.",
			context.Canceled, 0},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			events := sentrytest.Start(t)
			tt := newTutorTest(t)
			tt.gen.StreamErr, tt.gen.FailAfter = tc.err, 2
			if err := tt.send("What is a cell?"); err != nil {
				t.Fatal(err)
			}
			a := tt.answerOf(t)
			if a.Role != "assistant" || a.Content != "Cells are the " || a.Status != tc.status || a.ErrorCode != tc.code {
				t.Errorf("the answer %+v, want %q, %q, the text that came", a, tc.status, tc.code)
			}
			e, ok := tt.out.last(ws.EventError)
			if want := (ws.ErrorData{ChatID: tt.chatID, MessageID: a.ID, Code: tc.event, Message: tc.message, RetryAfter: tc.retry}); !ok ||
				e.ID != "r1" || e.Data != want {
				t.Errorf("chat:error %+v, want id r1 and %+v", e, want)
			}
			if !slices.Equal(tt.out.chunks(), []string{"Cells ", "are the "}) {
				t.Errorf("chunks %q", tt.out.chunks())
			}
			if _, ok := tt.out.last(EventMessage); ok {
				t.Error("chat:message came")
			}
			if c := tt.repo.chat(tt.chatID); c.Title != defaultTitle {
				t.Errorf("a failed answer named the chat %q", c.Title)
			}
			if tt.locks.unlocks != 1 {
				t.Errorf("%d unlocks, want 1", tt.locks.unlocks)
			}
			// Only AI settings that Gemini refuses go to Sentry: someone
			// must fix the server. The rest is the AI's, or the user's.
			if errors.Is(tc.err, ai.ErrBadAPIKey) || errors.Is(tc.err, ai.ErrBadModel) {
				if e := events.One(t); e.Tags["component"] != "chat" {
					t.Errorf("the event's tags %v, want component chat", e.Tags)
				}
			} else {
				events.None(t)
			}
		})
	}
}

// The log of an answer that did not end well: its status and codes, at
// INFO for a stop of the server, WARN for the AI's failures, ERROR for an
// "internal" one. Never a text.
func TestAnswerFailureLogs(t *testing.T) {
	for _, tc := range []struct {
		err  error
		want string
	}{
		{context.Canceled, `level=INFO msg="chat answer stopped"`},
		{ai.ErrUnavailable, `level=WARN msg="chat answer failed"`},
		{errors.New("Error 400"), `level=ERROR msg="chat answer failed"`},
	} {
		tt := newTutorTest(t)
		tt.gen.StreamErr = tc.err
		if err := tt.send("What is a cell?"); err != nil {
			t.Fatal(err)
		}
		logs := tt.logs.String()
		if !strings.Contains(logs, tc.want) || !strings.Contains(logs, " error_code=") || !strings.Contains(logs, " error_class=") {
			t.Errorf("%v: the log has no %s with its codes:\n%s", tc.err, tc.want, logs)
		}
		if strings.Contains(logs, "What is a cell") {
			t.Errorf("the log holds the question:\n%s", logs)
		}
	}
}

// An answer that passes 20,000 characters is cut there: the stream stops,
// the sockets got exactly 20,000 characters, and those are saved,
// 'failed', "truncated". One of exactly 20,000 is complete.
func TestAnswerTooLong(t *testing.T) {
	tt := newTutorTest(t)
	tt.gen.Chunks = []string{strings.Repeat("ə", 15000), strings.Repeat("x", 6000), "never sent"}
	if err := tt.send("Tell me everything."); err != nil {
		t.Fatal(err)
	}
	a := tt.answerOf(t)
	if utf8.RuneCountInString(a.Content) != 20000 || a.Status != "failed" || a.ErrorCode != "truncated" {
		t.Errorf("the answer has %d characters, %q, %q; want 20000, failed, truncated", utf8.RuneCountInString(a.Content), a.Status, a.ErrorCode)
	}
	if chunks := tt.out.chunks(); len(chunks) != 2 || strings.Join(chunks, "") != a.Content {
		t.Errorf("%d chunks went out, want 2 that make the saved text", len(chunks))
	}

	tt = newTutorTest(t)
	tt.gen.Chunks = []string{strings.Repeat("ə", 15000), strings.Repeat("x", 5000)}
	if err := tt.send("Tell me everything."); err != nil {
		t.Fatal(err)
	}
	if a := tt.answerOf(t); utf8.RuneCountInString(a.Content) != 20000 || a.Status != "complete" {
		t.Errorf("an answer of 20000 characters is %q", a.Status)
	}

	// 20,000 characters, and then more: cut, without an empty chunk.
	tt = newTutorTest(t)
	tt.gen.Chunks = []string{strings.Repeat("ə", 15000), strings.Repeat("x", 5000), "more"}
	if err := tt.send("Tell me everything."); err != nil {
		t.Fatal(err)
	}
	if a := tt.answerOf(t); utf8.RuneCountInString(a.Content) != 20000 || a.ErrorCode != "truncated" {
		t.Errorf("an answer that goes on past 20000 characters is %q, %q", a.Status, a.ErrorCode)
	}
	if chunks := tt.out.chunks(); len(chunks) != 2 {
		t.Errorf("%d chunks went out, want 2: no empty one", len(chunks))
	}
}

// The stream has answerBudget, which the wait for a free AI place shares:
// past it, the answer fails "timeout", with what came.
func TestAnswerBudget(t *testing.T) {
	tt := newTutorTest(t)
	tt.tutor.answerBudget = 100 * time.Millisecond
	tt.gen.ChunkDelay = 60 * time.Millisecond // the second chunk would come after 120ms
	if err := tt.send("What is a cell?"); err != nil {
		t.Fatal(err)
	}
	if a := tt.answerOf(t); a.Content != "Cells " || a.Status != "failed" || a.ErrorCode != "timeout" {
		t.Errorf("the answer %+v, want the first chunk, failed, timeout", a)
	}
}

// The times of an answer fit together: an answer that is still being
// written is never older than the startup sweep's age, and the lock lasts
// for the whole job.
func TestTheTimesFitTogether(t *testing.T) {
	tutor := NewTutor(nil, nil, nil, nil, nil, nil, nil)
	if tutor.materialsBudget != 45*time.Second || tutor.answerBudget != 110*time.Second {
		t.Errorf("budgets %v and %v, want 45s and 110s", tutor.materialsBudget, tutor.answerBudget)
	}
	if answerBudget+saveTimeout >= interruptedAfter {
		t.Errorf("an answer may be 'streaming' for %v, the sweep takes %v for interrupted", answerBudget+saveTimeout, interruptedAfter)
	}
	if materialsBudget+answerBudget+2*saveTimeout >= answerLockTTL {
		t.Errorf("a job takes up to %v, its lock lasts %v", materialsBudget+answerBudget+2*saveTimeout, answerLockTTL)
	}
}

// A tutor made without a model answers every message "not_configured", as
// a server without GEMINI_API_KEY does; one without a limit counts none.
func TestTutorWithoutAModelOrALimit(t *testing.T) {
	tt := newTutorTest(t)
	tt.tutor = NewTutor(tt.repo, tt.files, nil, tt.locks, nil, tt.out, tt.tutor.logger)
	if err := tt.send("What is a cell?"); err != nil {
		t.Fatal(err)
	}
	if a := tt.answerOf(t); a.Status != "failed" || a.ErrorCode != "not_configured" {
		t.Errorf("the answer %+v, want failed, not_configured", a)
	}
}

// When the server stops, the work's ctx ends: the answer stops, and is
// saved 'stopped', without an error code, with the text that came.
func TestAnswerStoppedByTheServer(t *testing.T) {
	tt := newTutorTest(t)
	tt.gen.ChunkDelay = 50 * time.Millisecond
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		for len(tt.out.chunks()) == 0 {
			time.Sleep(5 * time.Millisecond)
		}
		cancel()
	}()
	if err := tt.tutor.SendMessage(ctx, member, tt.chatID, "What is a cell?", "r1"); err != nil {
		t.Fatal(err)
	}
	a := tt.answerOf(t)
	if a.Content != "Cells " || a.Status != "stopped" || a.ErrorCode != "" {
		t.Errorf("the answer %+v, want the first chunk, stopped, no error code", a)
	}
	if e, _ := tt.out.last(ws.EventError); e.Data.(ws.ErrorData).Code != "stopped" {
		t.Errorf("chat:error %+v, want code stopped", e)
	}
}

// When the server stops before the answer begins (the copies are still
// being made), no answer row is made: chat:error "stopped" goes out without
// a messageId, and the question stays.
func TestStoppedBeforeTheAnswer(t *testing.T) {
	tt := newTutorTest(t)
	tt.files.block = make(chan struct{})
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		for !tt.repo.calledAny("ListWorkbenchFiles") {
			time.Sleep(5 * time.Millisecond)
		}
		time.Sleep(20 * time.Millisecond)
		cancel()
	}()
	if err := tt.tutor.SendMessage(ctx, member, tt.chatID, "What is a cell?", "r1"); err != nil {
		t.Fatal(err)
	}
	msgs := tt.repo.chatMessages(tt.chatID)
	if len(msgs) != 1 || msgs[0].Role != "user" {
		t.Fatalf("messages %+v, want only the question", msgs)
	}
	e, _ := tt.out.last(ws.EventError)
	if d := e.Data.(ws.ErrorData); e.ID != "r1" || d.Code != "stopped" || d.MessageID != 0 || d.ChatID != tt.chatID {
		t.Errorf("chat:error %+v, want stopped, without a messageId", e)
	}
	if len(tt.gen.Calls()) != 0 {
		t.Error("the AI was asked")
	}
}

// An answer whose row cannot be made (the chat was deleted meanwhile) gets
// a chat:error without a messageId, "internal".
func TestAnswerWithoutARow(t *testing.T) {
	tt := newTutorTest(t)
	tt.repo.fail["ListWorkbenchFiles"] = errors.New("connection refused")
	if err := tt.send("What is a cell?"); err != nil {
		t.Fatal(err)
	}
	e, _ := tt.out.last(ws.EventError)
	if d := e.Data.(ws.ErrorData); d.Code != "internal" || d.MessageID != 0 {
		t.Errorf("chat:error %+v, want internal, without a messageId", e)
	}
	if !strings.Contains(tt.logs.String(), `level=ERROR msg="chat answer failed"`) || !strings.Contains(tt.logs.String(), "connection refused") {
		t.Errorf("the log:\n%s", tt.logs)
	}
}

// A panic in the answer's work is logged with its stack, saves the answer
// 'failed', "internal", tells the sockets, and gives the lock back.
func TestAnswerPanics(t *testing.T) {
	events := sentrytest.Start(t)
	tt := newTutorTest(t)
	tt.tutor.gen = panicky{}
	if err := tt.send("What is a cell?"); err != nil {
		t.Fatal(err)
	}
	if a := tt.answerOf(t); a.Status != "failed" || a.ErrorCode != "internal" {
		t.Errorf("the answer %+v, want failed, internal", a)
	}
	if e, _ := tt.out.last(ws.EventError); e.Data.(ws.ErrorData).Code != "internal" {
		t.Errorf("chat:error %+v", e)
	}
	if !strings.Contains(tt.logs.String(), `msg="chat answer panicked"`) || !strings.Contains(tt.logs.String(), `panic="a bug in the stream" stack="goroutine `) {
		t.Errorf("the log has no panic with its stack:\n%s", tt.logs)
	}
	if tt.locks.unlocks != 1 || tt.locks.isHeld(answerLockKey(tt.chatID)) {
		t.Errorf("%d unlocks, want the lock given back", tt.locks.unlocks)
	}
	if e := events.One(t); e.Level != "fatal" || e.Tags["component"] != "chat" || e.Message != "a bug in the stream" {
		t.Errorf("the event: level %q, tags %v, message %q", e.Level, e.Tags, e.Message)
	}
}

// An edit changes the question, deletes its old answer and every message
// after it, tells the sockets so (edited, removedAfterId), and answers
// anew, with the history before the question.
func TestEditMessage(t *testing.T) {
	tt := newTutorTest(t)
	chatID, ids := tt.repo.add(member, bench, 4) // A user, B assistant, C user, D assistant
	if err := tt.tutor.EditMessage(context.Background(), member, chatID, ids[2], "  What is a gene?  ", "e1"); err != nil {
		t.Fatal(err)
	}
	msgs := tt.repo.chatMessages(chatID)
	if len(msgs) != 4 || msgs[0].ID != ids[0] || msgs[1].ID != ids[1] || msgs[2].ID != ids[2] || msgs[2].Content != "What is a gene?" ||
		msgs[3].ID <= ids[3] || msgs[3].Status != "complete" || msgs[3].Content != "Cells are the unit of life." {
		t.Fatalf("messages %+v, want A, B, the edited C, a new answer", msgs)
	}
	e, _ := tt.out.last(EventUserMessage)
	um := e.Data.(UserMessageData)
	if e.ID != "e1" || !um.Edited || um.RemovedAfterID != ids[2] || um.Message.ID != ids[2] || um.Message.Content != "What is a gene?" {
		t.Errorf("chat:userMessage %+v", e)
	}
	if got, want := tt.gen.Calls()[0].Request.History, []ai.Turn{{Role: "user", Text: "Message A"}, {Role: "model", Text: "Message B"}}; !slices.Equal(got, want) {
		t.Errorf("history %+v, want %+v", got, want)
	}
	if tt.gen.Calls()[0].Request.Prompt != "What is a gene?" {
		t.Errorf("the prompt %q", tt.gen.Calls()[0].Request.Prompt)
	}
	if tt.limit.times() != 1 || tt.locks.unlocks != 1 {
		t.Errorf("the limit counted %d, %d unlocks", tt.limit.times(), tt.locks.unlocks)
	}
}

// An edit of a message that is no question of the user in this chat is
// "Message not found", before the limit counts it: an answer of the AI, a
// question of the user's other chat, an id that does not exist. Nothing
// changes.
func TestEditMessageRefusals(t *testing.T) {
	tt := newTutorTest(t)
	chatID, ids := tt.repo.add(member, bench, 2)
	_, otherIDs := tt.repo.add(member, secondBench, 2)
	before := tt.repo.chatMessages(chatID)
	for _, tc := range []struct {
		name      string
		userID    int64
		messageID int64
		content   string
		status    int
		message   string
	}{
		{"an answer of the AI", member, ids[1], "Hi", 404, "Message not found"},
		{"a question of another chat", member, otherIDs[0], "Hi", 404, "Message not found"},
		{"an id that does not exist", member, 999999, "Hi", 404, "Message not found"},
		{"someone else's chat", owner, ids[0], "Hi", 404, "Chat not found"},
		{"an empty text", member, ids[0], " ", 400, "Message must be 1–4000 characters"},
	} {
		err := tt.tutor.EditMessage(context.Background(), tc.userID, chatID, tc.messageID, tc.content, "e1")
		wantError(t, err, tc.status, tc.message)
	}
	if after := tt.repo.chatMessages(chatID); !slices.EqualFunc(after, before, func(a, b db.Message) bool { return a.ID == b.ID && a.Content == b.Content }) {
		t.Errorf("the chat changed: %+v", after)
	}
	if tt.limit.times() != 0 || len(tt.out.all()) != 0 || len(tt.gen.Calls()) != 0 || tt.locks.isHeld(answerLockKey(chatID)) {
		t.Errorf("limit %d, events %v, AI calls %d: want nothing", tt.limit.times(), tt.out.names(), len(tt.gen.Calls()))
	}
}

// The title from a first question: on one line, cut after 60 characters
// with "…", never inside a character.
func TestTitleOf(t *testing.T) {
	sixty := strings.Repeat("a", 60)
	for _, tc := range []struct{ in, want string }{
		{"What is a cell?", "What is a cell?"},
		{sixty, sixty},
		{sixty + "b", sixty + "…"},
		{"Line one\n\n  line   two", "Line one line two"},
		{strings.Repeat("ə", 70), strings.Repeat("ə", 60) + "…"},
		{strings.Repeat("a", 59) + " bcd", strings.Repeat("a", 59) + "…"},
	} {
		if got := titleOf(tc.in); got != tc.want {
			t.Errorf("titleOf(%.30q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

// A chat that has a title of its own keeps it. One that is still "New
// chat" takes the question of its first answer that ends well, once.
func TestChatTitle(t *testing.T) {
	tt := newTutorTest(t)
	tt.repo.setTitle(tt.chatID, "Biology")
	if err := tt.send("What is a cell?"); err != nil {
		t.Fatal(err)
	}
	e, _ := tt.out.last(EventMessage)
	if tt.repo.chat(tt.chatID).Title != "Biology" || e.Data.(MessageData).ChatTitle != "" {
		t.Errorf("a named chat: %q, chatTitle %q", tt.repo.chat(tt.chatID).Title, e.Data.(MessageData).ChatTitle)
	}

	tt = newTutorTest(t)
	tt.gen.StreamErr = ai.ErrUnavailable
	if err := tt.send("First question"); err != nil {
		t.Fatal(err)
	}
	if title := tt.repo.chat(tt.chatID).Title; title != defaultTitle {
		t.Fatalf("a failed answer named the chat %q", title)
	}
	tt.gen.StreamErr = nil
	if err := tt.send("Second question"); err != nil {
		t.Fatal(err)
	}
	if title := tt.repo.chat(tt.chatID).Title; title != "Second question" {
		t.Errorf("the title %q, want the question of the first answer that ended well", title)
	}
	if err := tt.send("Third question"); err != nil {
		t.Fatal(err)
	}
	e, _ = tt.out.last(EventMessage)
	if title := tt.repo.chat(tt.chatID).Title; title != "Second question" || e.Data.(MessageData).ChatTitle != "" {
		t.Errorf("the title %q, chatTitle %q: want it named once", title, e.Data.(MessageData).ChatTitle)
	}
}

// An answer that the database cannot save at its end (the chat was deleted
// meanwhile) still reached the sockets; chat:error "internal" says it is
// not saved.
func TestAnswerNotSaved(t *testing.T) {
	tt := newTutorTest(t)
	tt.repo.fail["CompleteAnswer"] = ErrNotFound
	if err := tt.send("What is a cell?"); err != nil {
		t.Fatal(err)
	}
	if got := tt.out.names(); !slices.Equal(got, []string{EventUserMessage, EventChunk, EventChunk, EventChunk, ws.EventError}) {
		t.Errorf("events %v", got)
	}
	if e, _ := tt.out.last(ws.EventError); e.Data.(ws.ErrorData).Code != "internal" {
		t.Errorf("chat:error %+v", e)
	}
}
