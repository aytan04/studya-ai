package resource

import (
	"bytes"
	"errors"
	"image"
	"image/jpeg"
	"image/png"
	"io"
	"net/http"
	"strings"
	"testing"
	"testing/iotest"
	"unicode/utf8"
)

// The test files, made in code. pdfFile is a whole, if empty, PDF; the PNG and
// the JPEG are real 1×1 images from the standard library's encoders. The
// standard library has no WEBP or GIF encoder, so those two are only the
// first bytes of such a file, which is all that decides a type.
const (
	pdfFile = "%PDF-1.4\n1 0 obj\n<< /Type /Catalog /Pages 2 0 R >>\nendobj\n" +
		"2 0 obj\n<< /Type /Pages /Kids [] /Count 0 >>\nendobj\ntrailer\n<< /Root 1 0 R >>\n%%EOF\n"
	webpStart = "RIFF\x24\x00\x00\x00WEBPVP8 \x18\x00\x00\x00"
	gifStart  = "GIF89a\x01\x00\x01\x00\x80\x00\x00"
	exeStart  = "MZ\x90\x00\x03\x00\x00\x00\x04\x00\x00\x00\xff\xff\x00\x00" // a Windows program
	text      = "Cells are the units of life.\nÇiçəklər açır.\n"             // UTF-8, with letters of two bytes
)

var (
	pngFile  = encodeImage(png.Encode)
	jpegFile = encodeImage(func(w io.Writer, m image.Image) error { return jpeg.Encode(w, m, nil) })
)

// encodeImage is a 1×1 image, as encode writes it.
func encodeImage(encode func(io.Writer, image.Image) error) string {
	var buf bytes.Buffer
	if err := encode(&buf, image.NewRGBA(image.Rect(0, 0, 1, 1))); err != nil {
		panic(err)
	}
	return buf.String()
}

// A file is allowed when its extension is in the list and its first bytes
// say the type of that extension. Anything else is 415.
func TestDetectType(t *testing.T) {
	for _, tt := range []struct {
		name, head string
		ext        string // "" for 415
		mimeType   string
		status     string
	}{
		{"notes.pdf", pdfFile, ".pdf", "application/pdf", statusPending},
		{"Notes.PDF", pdfFile, ".pdf", "application/pdf", statusPending},
		{"cell.png", pngFile, ".png", "image/png", statusSkipped},
		{"cell.jpg", jpegFile, ".jpg", "image/jpeg", statusSkipped},
		{"cell.jpeg", jpegFile, ".jpeg", "image/jpeg", statusSkipped},
		{"CELL.JPG", jpegFile, ".jpg", "image/jpeg", statusSkipped}, // upper case
		{"cell.webp", webpStart, ".webp", "image/webp", statusSkipped},
		{"notes.txt", text, ".txt", "text/plain", statusPending},
		{"notes.md", "# Cells\n\n- the nucleus\n", ".md", "text/plain", statusPending},
		{"empty.txt", "", ".txt", "text/plain", statusPending}, // no bytes is no binary bytes
		{"program.pdf", exeStart, "", "", ""},                  // a program renamed to .pdf
		{"cell.pdf", pngFile, "", "", ""},                      // a PNG renamed to .pdf
		{"scan.txt", pdfFile, "", "", ""},                      // a PDF renamed to .txt
		{"notes.png", text, "", "", ""},
		{"empty.pdf", "", "", "", ""},
		{"page.txt", "<!DOCTYPE html><html><body>hi</body></html>", "", "", ""}, // HTML is not plain text
		{"notes.md", "<!-- toc -->\n# Cells\n", "", "", ""},                     // nor is text that starts like HTML
		{"anim.gif", gifStart, "", "", ""},                                      // a type that is not in the list
		{"notes", text, "", "", ""},                                             // no extension
		{"notes.docx", text, "", "", ""},
	} {
		ext, ft, err := detectType(tt.name, []byte(tt.head))
		if tt.ext == "" {
			wantAppError(t, tt.name, err, http.StatusUnsupportedMediaType, "Unsupported file type. Allowed: PDF, PNG, JPG, WEBP, TXT, MD")
			continue
		}
		if err != nil || ext != tt.ext || ft.mimeType != tt.mimeType || ft.status != tt.status || ft.text != (tt.mimeType == "text/plain") {
			t.Errorf("%s: got %q, %+v, %v; want %q, %s, %s", tt.name, ext, ft, err, tt.ext, tt.mimeType, tt.status)
		}
	}
}

// The name is cleaned for showing it: only what comes after the last slash
// of either kind, no control characters or direction marks, valid UTF-8,
// trimmed, and 255 characters at most, cut between two characters.
func TestCleanName(t *testing.T) {
	for _, tt := range []struct{ name, want string }{
		{"notes.pdf", "notes.pdf"},
		{`C:\Users\me\notes.pdf`, "notes.pdf"},
		{"../../etc/passwd.pdf", "passwd.pdf"},
		{"  notes.pdf \t", "notes.pdf"},
		{"no\x00tes\r\n.pdf", "notes.pdf"},
		{"notes\u202Efdp.pdf", "notesfdp.pdf"},
		{"\xffnotes.pdf", "\uFFFDnotes.pdf"},
		{"Hüceyrə.pdf", "Hüceyrə.pdf"},
		{"\x00\x01", ""},
	} {
		if got := cleanName(tt.name); got != tt.want {
			t.Errorf("cleanName(%q) = %q, want %q", tt.name, got, tt.want)
		}
	}

	if got := displayName("", ".pdf"); got != "file.pdf" {
		t.Errorf(`displayName("", ".pdf") = %q, want "file.pdf"`, got)
	}
	for _, long := range []string{strings.Repeat("a", 300) + ".pdf", strings.Repeat("ə", 300)} {
		got := displayName(long, ".pdf")
		if n := utf8.RuneCountInString(got); n != maxNameLength || !utf8.ValidString(got) || !strings.HasPrefix(long, got) {
			t.Errorf("displayName of %d characters: got %d characters (valid UTF-8: %v), want the first %d", utf8.RuneCountInString(long), n, utf8.ValidString(got), maxNameLength)
		}
	}
}

// utf8Reader lets valid UTF-8 through as it is, however the reads cut it, and
// fails with errNotUTF8 on a byte that is not UTF-8, wherever it is, and on a
// character the end of the file cuts off.
func TestUTF8Reader(t *testing.T) {
	const emoji = "a 🧬 b" // 🧬 takes 4 bytes
	readers := map[string]func(string) io.Reader{
		"in one read":    func(s string) io.Reader { return strings.NewReader(s) },
		"a byte a read":  func(s string) io.Reader { return iotest.OneByteReader(strings.NewReader(s)) },
		"half of a read": func(s string) io.Reader { return iotest.HalfReader(strings.NewReader(s)) },
	}
	for how, newReader := range readers {
		for _, valid := range []string{"", "hello", text, emoji} {
			got, err := io.ReadAll(&utf8Reader{r: newReader(valid)})
			if err != nil || string(got) != valid {
				t.Errorf("%s, %q: got %q, %v; want it back as it is", how, valid, got, err)
			}
		}
		for _, invalid := range []string{
			"caf\xe9 au lait",  // Latin-1, not UTF-8
			"abc\xff",          // a byte that is never UTF-8, at the end
			"\x80abc",          // a second byte with no first, at the start
			"a\xe2\x28\xa1b",   // a broken character of three bytes
			"ends in \xe2\x82", // the first 2 bytes of €, then the end
			"ends in \xf0\x9f", // the first 2 bytes of 🧬, then the end
		} {
			if _, err := io.ReadAll(&utf8Reader{r: newReader(invalid)}); !errors.Is(err, errNotUTF8) {
				t.Errorf("%s, %q: got %v, want errNotUTF8", how, invalid, err)
			}
		}
	}
}

// incomplete counts the bytes at the end that start a character not finished
// yet, and none for a whole character or for bytes that start nothing.
func TestIncomplete(t *testing.T) {
	for _, tt := range []struct {
		b    string
		want int
	}{
		{"", 0},
		{"abc", 0},
		{"€", 0},
		{"ab\xe2", 1},
		{"ab\xe2\x82", 2},
		{"\xf0\x9f\xa7", 3},
		{"🧬", 0},
		{"\x80\x80\x80", 0},
	} {
		if got := incomplete([]byte(tt.b)); got != tt.want {
			t.Errorf("incomplete(%q) = %d, want %d", tt.b, got, tt.want)
		}
	}
}
