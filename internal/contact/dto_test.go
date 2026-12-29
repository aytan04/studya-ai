package contact

import (
	"strings"
	"testing"
	"unicode"
	"unicode/utf8"
)

func TestClean(t *testing.T) {
	tests := []struct {
		name     string
		in, want MessageRequest
	}{
		{
			"the spaces at the ends go",
			MessageRequest{Name: "  Ana  ", Email: " ana@example.com\t", Subject: " Hi ", Message: "\n  Hello there  \n", Website: "  "},
			MessageRequest{Name: "Ana", Email: "ana@example.com", Subject: "Hi", Message: "Hello there"},
		},
		{
			// A line break in a header could start a header of the visitor's own.
			"the name and the subject go on one line",
			MessageRequest{Name: "Ana\r\nBcc: x@evil.example", Subject: "Hi\nthere\t\t friend\r", Message: "0123456789"},
			MessageRequest{Name: "Ana Bcc: x@evil.example", Subject: "Hi there friend", Message: "0123456789"},
		},
		{
			"the message keeps its line breaks and tabs, each break as \\n",
			MessageRequest{Message: "Line one\r\nLine two\rLine three\n\n\tIndented"},
			MessageRequest{Message: "Line one\nLine two\nLine three\n\n\tIndented"},
		},
		{
			// Postgres cannot store a NUL: the insert would fail with a 500.
			// In a one-line field a control character parts words, as a
			// space does: the email then fails its check. The message drops it.
			"control characters go: NUL, ESC, DEL",
			MessageRequest{Name: "A\x00na", Email: "ana\x00@example.com", Subject: "H\x1bi", Message: "Hel\x00lo\x7f there"},
			MessageRequest{Name: "A na", Email: "ana @example.com", Subject: "H i", Message: "Hello there"},
		},
		{
			"the email goes on one line too",
			MessageRequest{Email: "ana@example.com\r\nBcc: x@evil.example"},
			MessageRequest{Email: "ana@example.com Bcc: x@evil.example"},
		},
		{
			// The check after clean then says "is required".
			"spaces only become empty",
			MessageRequest{Name: " \t ", Email: " ", Subject: "\r\n", Message: "  \n  "},
			MessageRequest{},
		},
		{
			"a honeypot of spaces counts as empty",
			MessageRequest{Website: " \n "},
			MessageRequest{},
		},
		{
			"a filled honeypot stays filled",
			MessageRequest{Website: " https://spam.example "},
			MessageRequest{Website: "https://spam.example"},
		},
		{
			"letters of every kind stay",
			MessageRequest{Name: "Aytən Yunuszadə", Email: "aytən@example.com", Subject: "Sual: ə, ı, ö, ü, ç, ş, ğ", Message: "Salam! 👋 Necəsiniz?"},
			MessageRequest{Name: "Aytən Yunuszadə", Email: "aytən@example.com", Subject: "Sual: ə, ı, ö, ü, ç, ş, ğ", Message: "Salam! 👋 Necəsiniz?"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := tt.in.clean(); got != tt.want {
				t.Errorf("clean(%+q)\n got %+q\nwant %+q", tt.in, got, tt.want)
			}
		})
	}
}

// Whatever comes in, clean gives the name and the subject on one line, the
// message with \n as its only line break, no control character but those,
// valid UTF-8 and no spaces at the ends; and a second clean changes nothing.
// See question/fuzz_test.go for how the fuzz tests run.
func FuzzClean(f *testing.F) {
	for _, seed := range []string{
		"", " ", "Ana", "Ana\r\nBcc: x@evil.example", "a\x00b", "\r\r\n\n", "\t x \t", "\xff\xfe", "ə\u0085ı", strings.Repeat("ab ", 50),
	} {
		f.Add(seed, seed)
	}
	f.Fuzz(func(t *testing.T, a, b string) {
		in := MessageRequest{Name: a, Email: b, Subject: b, Message: a + "\r" + b, Website: b}
		got := in.clean()
		for field, s := range map[string]string{"name": got.Name, "email": got.Email, "subject": got.Subject} {
			if strings.ContainsFunc(s, func(r rune) bool { return unicode.IsControl(r) || (unicode.IsSpace(r) && r != ' ') }) ||
				strings.Contains(s, "  ") {
				t.Errorf("%s %q holds a control character, a line break or two spaces in a row", field, s)
			}
		}
		if strings.ContainsFunc(got.Message, func(r rune) bool { return unicode.IsControl(r) && r != '\n' && r != '\t' }) {
			t.Errorf("message %q holds a control character other than \\n and \\t", got.Message)
		}
		// The honeypot is only trimmed: it is never saved, only checked.
		for _, s := range []string{got.Name, got.Email, got.Subject, got.Message} {
			if !utf8.ValidString(s) || s != strings.TrimSpace(s) {
				t.Errorf("%q is not valid UTF-8, or has spaces at its ends", s)
			}
		}
		if got.Website != strings.TrimSpace(got.Website) {
			t.Errorf("honeypot %q has spaces at its ends", got.Website)
		}
		if again := got.clean(); again != got {
			t.Errorf("a second clean changed %+q into %+q", got, again)
		}
	})
}
