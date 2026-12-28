package chat

import (
	"encoding/json"
	"flag"
	"os"
	"path/filepath"
	"testing"
	"time"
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
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("%v (run the test with -update to write it)", err)
	}
	if got != string(want) {
		t.Errorf("the instruction is not the one in %s (run with -update if the change is meant):\n--- got\n%s\n--- want\n%s", path, got, want)
	}
}
