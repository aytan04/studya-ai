package resource

import (
	"errors"
	"io"
	"net/http"
	"path/filepath"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/aytan04/studya/internal/response"
)

// sniffLen is how many first bytes of a file decide its type: all that
// http.DetectContentType looks at.
const sniffLen = 512

// The extraction_status a new resource starts with. Day 11 extracts the text
// of the pending ones; Gemini reads images as they are, so they skip it.
const (
	statusPending = "pending"
	statusSkipped = "skipped"
)

// fileType is a kind of file that may be uploaded.
type fileType struct {
	sniffed  string // what http.DetectContentType says for its first bytes
	mimeType string // what resources.mime_type keeps
	status   string // the extraction_status it starts with
	text     bool   // the whole file must be valid UTF-8
}

// allowedTypes are the files that may be uploaded, by extension in lower case.
// A file must have one of these extensions, and its first bytes must say the
// type that goes with it: a program renamed to .pdf, or a PNG renamed to .pdf,
// is refused. What the client says the type is (the part's Content-Type) is
// never asked.
var allowedTypes = map[string]fileType{
	".pdf":  {sniffed: "application/pdf", mimeType: "application/pdf", status: statusPending},
	".png":  {sniffed: "image/png", mimeType: "image/png", status: statusSkipped},
	".jpg":  {sniffed: "image/jpeg", mimeType: "image/jpeg", status: statusSkipped},
	".jpeg": {sniffed: "image/jpeg", mimeType: "image/jpeg", status: statusSkipped},
	".webp": {sniffed: "image/webp", mimeType: "image/webp", status: statusSkipped},
	".txt":  {sniffed: "text/plain; charset=utf-8", mimeType: "text/plain", status: statusPending, text: true},
	".md":   {sniffed: "text/plain; charset=utf-8", mimeType: "text/plain", status: statusPending, text: true},
}

// unsupportedType is the answer to a file that is not one of allowedTypes.
func unsupportedType() error {
	return response.New(http.StatusUnsupportedMediaType, "Unsupported file type. Allowed: PDF, PNG, JPG, WEBP, TXT, MD")
}

// detectType finds the type of the file called name (cleaned by cleanName)
// whose first bytes are head (up to sniffLen of them): the extension says
// which type the file claims to be, and the first bytes must agree. It
// returns the extension in lower case, for the storage key.
func detectType(name string, head []byte) (string, fileType, error) {
	ext := strings.ToLower(filepath.Ext(name))
	ft, ok := allowedTypes[ext]
	if !ok || http.DetectContentType(head) != ft.sniffed {
		return "", fileType{}, unsupportedType()
	}
	return ext, ft, nil
}

// maxNameLength is the longest name a file is shown with, in characters.
const maxNameLength = 255

// cleanName makes the client's file name fit to be shown, and it is only ever
// shown: the file is saved under a key the server makes (storage.NewKey), so
// no name gets into a path. It keeps what comes after the last "/" or "\" (a
// client may send a whole path, like C:\Users\me\notes.pdf, which
// filepath.Base on Linux would keep whole). It drops control characters and
// the invisible marks that change the direction of text (U+202E can make a
// name show its letters backwards), and trims spaces. Bytes that are not
// UTF-8, which Postgres would refuse, become "�".
func cleanName(name string) string {
	name = name[strings.LastIndexAny(name, `/\`)+1:]
	name = strings.ToValidUTF8(name, "\uFFFD")
	name = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || unicode.Is(unicode.Bidi_Control, r) {
			return -1 // drop it
		}
		return r
	}, name)
	return strings.TrimSpace(name)
}

// displayName is the cleaned name cut to maxNameLength characters (never in
// the middle of one), or "file" and the extension when nothing is left.
func displayName(cleaned, ext string) string {
	if utf8.RuneCountInString(cleaned) > maxNameLength {
		cleaned = strings.TrimSpace(string([]rune(cleaned)[:maxNameLength]))
	}
	if cleaned == "" {
		return "file" + ext
	}
	return cleaned
}

// errNotUTF8: a text file holds bytes that are not UTF-8. The service answers
// 415, as for any other type that is not allowed.
var errNotUTF8 = errors.New("the text file is not valid UTF-8")

// utf8Reader passes r on, and fails with errNotUTF8 as soon as what it has
// read is not UTF-8. So a text file is checked whole while it streams to the
// storage, and is never kept whole in memory. The end of one read can cut a
// character in two: its first bytes wait in tail, and are checked with the
// next read.
type utf8Reader struct {
	r    io.Reader
	tail []byte // the start of a character that the last read cut off
}

func (u *utf8Reader) Read(p []byte) (int, error) {
	n, err := u.r.Read(p)
	data := p[:n]
	if len(u.tail) > 0 {
		data = append(u.tail, data...)
	}
	keep := incomplete(data)
	if !utf8.Valid(data[:len(data)-keep]) {
		return 0, errNotUTF8
	}
	u.tail = append([]byte(nil), data[len(data)-keep:]...)
	if errors.Is(err, io.EOF) && len(u.tail) > 0 {
		return 0, errNotUTF8 // the file ends in the middle of a character
	}
	return n, err
}

// incomplete returns how many bytes at the end of b are the start of a
// character that is not finished yet: 0 to 3, as a character takes 4 bytes at
// most.
func incomplete(b []byte) int {
	for i := 1; i < utf8.UTFMax && i <= len(b); i++ {
		if utf8.RuneStart(b[len(b)-i]) {
			if utf8.FullRune(b[len(b)-i:]) {
				return 0
			}
			return i
		}
	}
	return 0
}
