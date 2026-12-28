package chat

import (
	"encoding/json"
	"errors"
	"flag"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aytan04/studya/internal/ai/aierr"
	"github.com/aytan04/studya/internal/aigen"
	"github.com/aytan04/studya/internal/response"
	"github.com/aytan04/studya/internal/ws"
)

// decode takes one JSON object of the right types, and nothing after it. A
// field that it does not know is left alone.
func TestDecode(t *testing.T) {
	for _, tc := range []struct {
		data    string
		ok      bool
		chatID  int64
		content string // "<nil>" when there is none
	}{
		{`{"chatId":5,"content":"Hi"}`, true, 5, "Hi"},
		{` {"chatId":5,"content":""} `, true, 5, ""},
		{`{"chatId":5,"content":"Hi","attachments":[]}`, true, 5, "Hi"},
		{`{"chatId":5}`, true, 5, "<nil>"},
		{`{"chatId":5,"content":null}`, true, 5, "<nil>"},
		{`null`, true, 0, "<nil>"},
		{`{"chatId":"5","content":"Hi"}`, false, 0, ""},
		{`{"chatId":5.5,"content":"Hi"}`, false, 0, ""},
		{`{"chatId":5,"content":7}`, false, 0, ""},
		{`{"chatId":5,"content":"Hi"} {}`, false, 0, ""},
		{`{"chatId":5,"content":"Hi"}x`, false, 0, ""},
		{`[5]`, false, 0, ""},
		{`"Hi"`, false, 0, ""},
		{``, false, 0, ""},
	} {
		var d sendData
		ok := decode(json.RawMessage(tc.data), &d)
		content := "<nil>"
		if d.Content != nil {
			content = *d.Content
		}
		if ok != tc.ok || (ok && (d.ChatID != tc.chatID || content != tc.content)) {
			t.Errorf("decode(%s) = %v, %+v (content %q); want %v, %d, %q", tc.data, ok, d, content, tc.ok, tc.chatID, tc.content)
		}
	}
}

// seconds rounds up: a wait is never shorter than the limit's.
func TestSeconds(t *testing.T) {
	for d, want := range map[time.Duration]int{0: 0, time.Millisecond: 1, time.Second: 1, 1200 * time.Millisecond: 2, 41500 * time.Millisecond: 42, time.Minute: 60} {
		if got := seconds(d); got != want {
			t.Errorf("seconds(%v) = %d, want %d", d, got, want)
		}
	}
}

// update rewrites the golden file: go test ./internal/chat/ -run Golden -update
var update = flag.Bool("update", false, "rewrite the golden file in testdata")

// The tutor's instruction, with files and without, word for word: a change
// to it shows in the diff of testdata/instruction.golden. -update writes it
// anew.
func TestTutorInstructionGolden(t *testing.T) {
	got := "WITH FILES\n\n" + systemInstruction(true) + "\n\nWITHOUT FILES\n\n" + systemInstruction(false) + "\n"
	path := filepath.Join("testdata", "instruction.golden")
	if *update {
		if err := os.MkdirAll("testdata", 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(got), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("%v (run the test with -update to write it)", err)
	}
	// Git on Windows may check the file out with CRLF line ends.
	if want := strings.ReplaceAll(string(b), "\r\n", "\n"); got != want {
		t.Errorf("the instruction is not the one in %s (run with -update if the change is meant):\n--- got\n%s\n--- want\n%s", path, got, want)
	}
}

// Every refusal of a message has its code, by the status of its error: the
// chat:error table of the README. A 429 of the "ai-chat" limit reads as the
// AI's own limit, with the seconds to wait rounded up. A 5xx says nothing
// of its cause.
func TestRefusalOf(t *testing.T) {
	limited := response.TooManyRequests()
	limited.RetryAfter = 119200 * time.Millisecond
	for _, tc := range []struct {
		name string
		err  error
		want ws.ErrorData
	}{
		{"a text of the wrong length", response.BadRequest(msgBadLength),
			ws.ErrorData{ChatID: 12, Code: "invalid_message", Message: "Message must be 1–4000 characters"}},
		{"no such chat", notFound(ErrNotFound), ws.ErrorData{ChatID: 12, Code: "not_found", Message: "Chat not found"}},
		{"no such question", questionNotFound(ErrMessageNotFound), ws.ErrorData{ChatID: 12, Code: "not_found", Message: "Message not found"}},
		{"an answer is being written", response.Conflict(msgBusy),
			ws.ErrorData{ChatID: 12, Code: "busy", Message: "Please wait for the current answer to finish"}},
		{"the ai-chat limit", limited, ws.ErrorData{ChatID: 12, Code: "rate_limited",
			Message: "The AI is busy right now (free limit reached). Try again in a minute.", RetryAfter: 120}},
		{"Redis is down", aigen.LockUnavailable(errors.New("dial tcp: connection refused")),
			ws.ErrorData{ChatID: 12, Code: "unavailable", Message: "Service temporarily unavailable"}},
		{"the database failed", errors.New("get chat 12: connection reset by peer"),
			ws.ErrorData{ChatID: 12, Code: "internal", Message: "Internal server error"}},
		{"a bug's 500", &response.AppError{Status: http.StatusInternalServerError, Message: "Internal server error"},
			ws.ErrorData{ChatID: 12, Code: "internal", Message: "Internal server error"}},
	} {
		if got := refusalOf(12, response.FromError(tc.err)); got != tc.want {
			t.Errorf("%s: %+v, want %+v", tc.name, got, tc.want)
		}
	}
}

// The codes are the ones the README and the frontend know, letter for
// letter; the ones that two packages share are one and the same.
func TestTheCodes(t *testing.T) {
	for _, c := range []struct{ got, want string }{
		{ws.CodeInvalidMessage, "invalid_message"}, {codeNotFound, "not_found"}, {codeBusy, "busy"},
		{aierr.CodeRateLimited, "rate_limited"}, {aierr.CodeUnavailable, "unavailable"}, {aierr.CodeNotConfigured, "not_configured"},
		{aierr.CodeInvalidOutput, "invalid_output"}, {aierr.CodeTimeout, "timeout"},
		{codeTruncated, "truncated"}, {codeStopped, "stopped"}, {codeInternal, "internal"},
	} {
		if c.got != c.want {
			t.Errorf("code %q, want %q", c.got, c.want)
		}
	}
	if ws.CodeRateLimited != aierr.CodeRateLimited {
		t.Errorf("ws says %q, aierr %q: one code for every rate limit", ws.CodeRateLimited, aierr.CodeRateLimited)
	}
}
