package resource

import (
	"net/http"
	"strings"
	"testing"
)

// detectType never panics, whatever the name and the bytes; a file it
// takes has an allowed extension, in lower case, and first bytes of that
// type. See question/fuzz_test.go for how the fuzz tests run.
func FuzzDetectType(f *testing.F) {
	for _, seed := range []struct {
		name string
		head string
	}{
		{"cells.pdf", pdfFile},
		{"cell.PNG", pngFile},
		{"notes.txt", "The cell is the unit of life."},
		{"notes.md", "# Cells\n"},
		{"program.pdf", exeStart}, // a program renamed to .pdf
		{"photo.jpg", "\xff\xd8\xff\xe0"},
		{"", ""},
		{"../../etc/passwd", "root:x:0:0"},
	} {
		f.Add(seed.name, []byte(seed.head))
	}
	f.Fuzz(func(t *testing.T, name string, head []byte) {
		ext, ft, err := detectType(name, head)
		if err != nil {
			if ext != "" || ft != (fileType{}) {
				t.Fatalf("detectType(%q) refused the file, and still gave %q, %+v", name, ext, ft)
			}
			return
		}
		want, ok := allowedTypes[ext]
		if !ok || ext != strings.ToLower(ext) || !strings.HasSuffix(strings.ToLower(name), ext) || ft != want ||
			http.DetectContentType(head) != ft.sniffed {
			t.Fatalf("detectType(%q, %q) = %q, %+v: not an allowed type that the bytes agree with", name, head, ext, ft)
		}
	})
}
