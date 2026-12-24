package extract

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"
	"testing/iotest"
	"time"

	"github.com/aytan04/studya/internal/extract/extracttest"
)

// pdfReader is a PDF with pages, ready for FromPDF.
func pdfReader(pages ...string) (*bytes.Reader, int64) {
	data := extracttest.PDF(pages...)
	return bytes.NewReader(data), int64(len(data))
}

func TestFromPDF(t *testing.T) {
	r, size := pdfReader("Line one\nLine two\n\nThe second paragraph", "", "Page three")
	res, err := FromPDF(context.Background(), r, size)
	want := Result{
		HTML: `<section data-page="1"><p>Line one<br>Line two</p><p>The second paragraph</p></section>` +
			`<section data-page="2"></section>` +
			`<section data-page="3"><p>Page three</p></section>`,
		HasText: true,
		Pages:   3,
	}
	if err != nil || res != want {
		t.Errorf("FromPDF = %+v, %v\nwant %+v", res, err, want)
	}
}

// Every piece of text is escaped: a PDF cannot put markup into the page that
// shows it.
func TestFromPDFEscapes(t *testing.T) {
	r, size := pdfReader(`<script>alert("x")</script> & <b>bold</b>`)
	res, err := FromPDF(context.Background(), r, size)
	want := `<section data-page="1"><p>&lt;script&gt;alert(&#34;x&#34;)&lt;/script&gt; &amp; &lt;b&gt;bold&lt;/b&gt;</p></section>`
	if err != nil || res.HTML != want {
		t.Errorf("HTML = %q, %v\nwant %q", res.HTML, err, want)
	}
}

// A PDF of scanned pages holds no text. That is no error: Gemini can still
// read the PDF itself.
func TestFromPDFWithoutText(t *testing.T) {
	r, size := pdfReader("", "")
	res, err := FromPDF(context.Background(), r, size)
	if err != nil || res != (Result{Pages: 2}) {
		t.Errorf("FromPDF = %+v, %v; want no text, 2 pages, no error", res, err)
	}
}

func TestFromPDFPageLimit(t *testing.T) {
	r, size := pdfReader("one", "two", "three", "four")
	res, err := fromPDF(context.Background(), r, size, limits{pages: 3, chars: 1000})
	want := Result{
		HTML: `<section data-page="1"><p>one</p></section><section data-page="2"><p>two</p></section>` +
			`<section data-page="3"><p>three</p></section>` + truncatedNote,
		HasText:   true,
		Pages:     4,
		Truncated: true,
	}
	if err != nil || res != want {
		t.Errorf("fromPDF = %+v, %v\nwant %+v", res, err, want)
	}
}

func TestFromPDFCharLimit(t *testing.T) {
	// The cut on a page before the last, and on the last page itself.
	for _, pages := range [][]string{{"abcdef", "ghijkl", "mnop"}, {"abcdef", "ghijkl"}} {
		r, size := pdfReader(pages...)
		res, err := fromPDF(context.Background(), r, size, limits{pages: 10, chars: 8})
		want := `<section data-page="1"><p>abcdef</p></section><section data-page="2"><p>gh</p></section>` + truncatedNote
		if err != nil || res.HTML != want || !res.Truncated {
			t.Errorf("%d pages: fromPDF = %+v, %v\nwant HTML %q, cut", len(pages), res, err, want)
		}
	}
}

func TestTheLimits(t *testing.T) {
	if maxPages != 500 || maxChars != 1_000_000 {
		t.Errorf("maxPages, maxChars = %d, %d; want 500, 1000000", maxPages, maxChars)
	}
}

// With the real limits: of a PDF of 501 pages, 500 are read.
func TestFromPDFReadsAtMost500Pages(t *testing.T) {
	pages := make([]string, 501)
	for i := range pages {
		pages[i] = fmt.Sprintf("Page %d.", i+1)
	}
	r, size := pdfReader(pages...)
	res, err := FromPDF(context.Background(), r, size)
	if err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(res.HTML, "<section"); n != 500 || res.Pages != 501 || !res.Truncated {
		t.Errorf("%d sections, Pages %d, Truncated %v; want 500, 501, true", n, res.Pages, res.Truncated)
	}
	if !strings.Contains(res.HTML, "Page 500.") || strings.Contains(res.HTML, "Page 501.") {
		t.Error("the HTML does not end at page 500")
	}
}

func TestFromPDFThatCannotBeRead(t *testing.T) {
	good := string(extracttest.PDF("Hello", "World"))
	// The breaks keep the length, so the table of where each object starts
	// stays right, and the library gets as far as the broken object.
	tests := []struct {
		name, data, why string
	}{
		{"not a PDF", "This is not a PDF file, only some text.", "the PDF is malformed"},
		{"cut in half", good[:len(good)/2], "the PDF is malformed"},
		{"a catalog the library panics on", strings.Replace(good, "/Pages 2 0 R >>", "/Pages 2 0 R ]]", 1), "the PDF library panicked on a malformed PDF"},
		{"no page that can be read", strings.Replace(good, "/BaseFont /Helvetica >>", "/BaseFont /Helvetica <<", 1), "no page could be read (2 broken)"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			res, err := FromPDF(context.Background(), strings.NewReader(tt.data), int64(len(tt.data)))
			if !errors.Is(err, ErrUnreadable) || res != (Result{}) {
				t.Fatalf("FromPDF = %+v, %v; want ErrUnreadable", res, err)
			}
			// Only what kind of trouble it was: the library's own text can
			// quote the file.
			if want := "extract: the file cannot be read: " + tt.why; err.Error() != want {
				t.Errorf("err = %q, want %q", err, want)
			}
		})
	}
}

// One broken page does not lose the others.
func TestFromPDFWithABrokenPage(t *testing.T) {
	good := string(extracttest.PDF("Hello", "World"))
	data := strings.Replace(good, "(Hello) Tj ET", "(Hello) Tf ET", 1) // Tf with one argument: the page cannot be read
	res, err := FromPDF(context.Background(), strings.NewReader(data), int64(len(data)))
	want := `<section data-page="1"></section><section data-page="2"><p>World</p></section>`
	if err != nil || res.HTML != want {
		t.Errorf("FromPDF = %q, %v; want %q", res.HTML, err, want)
	}
}

// panicReader holds a PDF, and panics with a runtime error at a read of its
// objects, which NewReader leaves for later.
type panicReader struct{ data []byte }

func (p panicReader) ReadAt(b []byte, off int64) (int, error) {
	if off > 0 && off < 100 {
		_ = p.data[len(p.data)+int(off)] // index out of range
	}
	return bytes.NewReader(p.data).ReadAt(b, off)
}

func TestFromPDFRecoversFromAPanic(t *testing.T) {
	data := extracttest.PDF("Hello")
	_, err := FromPDF(context.Background(), panicReader{data}, int64(len(data)))
	if !errors.Is(err, ErrUnreadable) || !strings.Contains(err.Error(), "index out of range") {
		t.Errorf("err = %v, want ErrUnreadable that names the runtime error", err)
	}
}

// stuckReader holds a PDF, and its reads of the objects wait until release
// is closed: like a page the library gets stuck on.
type stuckReader struct {
	data    []byte
	release chan struct{}
}

func (s stuckReader) ReadAt(b []byte, off int64) (int, error) {
	if off > 0 && off < 100 {
		<-s.release
	}
	return bytes.NewReader(s.data).ReadAt(b, off)
}

func TestFromPDFStopsAtTheDeadline(t *testing.T) {
	data := extracttest.PDF("Hello")
	release := make(chan struct{})
	defer close(release) // lets the stuck goroutine end
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()

	start := time.Now()
	_, err := FromPDF(ctx, stuckReader{data, release}, int64(len(data)))
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("err = %v, want context.DeadlineExceeded", err)
	}
	if d := time.Since(start); d > 2*time.Second {
		t.Errorf("FromPDF took %v after its deadline of 50ms", d)
	}
}

func TestFromPDFWithAnEndedContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	r, size := pdfReader("Hello")
	if _, err := FromPDF(ctx, r, size); !errors.Is(err, context.Canceled) {
		t.Errorf("err = %v, want context.Canceled", err)
	}
	// The read itself stops too, between pages, so its goroutine does not go
	// on reading a file that no one waits for.
	if _, err := readPDF(ctx, r, size, defaultLimits); !errors.Is(err, context.Canceled) {
		t.Errorf("readPDF: err = %v, want context.Canceled", err)
	}
}

func TestFromText(t *testing.T) {
	text := "# Notes\r\nFirst line\r\nsecond line\r\n\r\n\r\n  Next paragraph  \n\tafter a tab\n"
	res, err := FromText(context.Background(), strings.NewReader(text))
	want := Result{HTML: `<p># Notes<br>First line<br>second line</p><p>Next paragraph<br>after a tab</p>`, HasText: true}
	if err != nil || res != want {
		t.Errorf("FromText = %+v, %v\nwant %+v", res, err, want)
	}
}

// Text that Postgres would refuse (NUL, bytes that are not UTF-8), or that
// only makes noise (other control characters), is cleaned; markup is escaped.
func TestFromTextCleans(t *testing.T) {
	text := "nul\x00here\x07, a bad byte \xff and <b>&</b>"
	res, err := FromText(context.Background(), strings.NewReader(text))
	want := "<p>nulhere, a bad byte \uFFFD and &lt;b&gt;&amp;&lt;/b&gt;</p>"
	if err != nil || res.HTML != want {
		t.Errorf("HTML = %q, %v\nwant %q", res.HTML, err, want)
	}
}

func TestFromTextWithoutText(t *testing.T) {
	for _, text := range []string{"", "  \n\t\r\n ", "\x00\x01"} {
		res, err := FromText(context.Background(), strings.NewReader(text))
		if err != nil || res != (Result{}) {
			t.Errorf("FromText(%q) = %+v, %v; want no text, no error", text, res, err)
		}
	}
}

func TestFromTextCharLimit(t *testing.T) {
	res, err := fromText(context.Background(), strings.NewReader("abcdefghij"), limits{chars: 4})
	want := Result{HTML: "<p>abcd</p>" + truncatedNote, HasText: true, Truncated: true}
	if err != nil || res != want {
		t.Errorf("fromText = %+v, %v\nwant %+v", res, err, want)
	}
}

// The bytes that cleaning drops still count for the limit on what is read: a
// file that goes on past it is cut, even when its text there is short.
func TestFromTextCutAtTheByteLimit(t *testing.T) {
	text := "ab" + strings.Repeat("\x00", 15) + "cd" // the limit reads 4*4+1 = 17 bytes
	res, err := fromText(context.Background(), strings.NewReader(text), limits{chars: 4})
	want := Result{HTML: "<p>ab</p>" + truncatedNote, HasText: true, Truncated: true}
	if err != nil || res != want {
		t.Errorf("fromText = %+v, %v\nwant %+v", res, err, want)
	}
}

// With the real limit: a file of more than a million characters keeps a
// million of them. Each "é" takes two bytes, so the byte limit is not what
// cuts.
func TestFromTextKeepsAMillionCharacters(t *testing.T) {
	res, err := FromText(context.Background(), strings.NewReader(strings.Repeat("é", maxChars+5)))
	if err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(res.HTML, "é"); n != maxChars || !res.Truncated {
		t.Errorf("%d characters kept, Truncated %v; want %d, true", n, res.Truncated, maxChars)
	}
}

// slowReader gives one byte at a time, slowly.
type slowReader struct{}

func (slowReader) Read(p []byte) (int, error) {
	time.Sleep(5 * time.Millisecond)
	p[0] = 'a'
	return 1, nil
}

func TestFromTextStopsWhenCtxEnds(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if _, err := FromText(ctx, slowReader{}); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("err = %v, want context.DeadlineExceeded", err)
	}
}

func TestFromTextReadError(t *testing.T) {
	disk := errors.New("the disk failed")
	_, err := FromText(context.Background(), io.MultiReader(strings.NewReader("some text"), iotest.ErrReader(disk)))
	if !errors.Is(err, disk) || errors.Is(err, ErrUnreadable) {
		t.Errorf("err = %v, want the read error, which is not ErrUnreadable", err)
	}
}
