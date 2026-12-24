// Package extract reads the text of an uploaded file and turns it into HTML,
// for resources.content_html: PDF files with the ledongthuc/pdf library,
// text files (TXT, MD) as they are.
//
// The HTML is built here, from text only: every piece of text goes through
// html.EscapeString, and the only tags are the few this package writes
// (<section>, <p>, <br>, <em>). So nothing in a file can put markup or a
// script into the page that shows it.
package extract

import (
	"context"
	"errors"
	"fmt"
	"html"
	"io"
	"runtime"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/ledongthuc/pdf"
)

// The limits of one file. A file past one of them is cut there: its Result
// is Truncated, and its HTML ends with truncatedNote.
const (
	maxPages = 500       // the pages of a PDF that are read
	maxChars = 1_000_000 // the characters of text, in all
)

// limits are the limits that a read keeps. Tests make them smaller.
type limits struct {
	pages int
	chars int
}

var defaultLimits = limits{pages: maxPages, chars: maxChars}

// truncatedNote ends the HTML of a file that was cut.
const truncatedNote = "<p><em>This file is too long: only its first part is shown.</em></p>"

// ErrUnreadable: the file is not one this package can read: a broken or
// encrypted PDF, or one the PDF library panics on.
var ErrUnreadable = errors.New("extract: the file cannot be read")

// Result is the text of a file, as HTML.
type Result struct {
	HTML      string // "" when HasText is false
	HasText   bool   // false: the file holds no text, like a PDF of scanned pages
	Pages     int    // the pages of a PDF; 0 for a text file
	Truncated bool   // the file was longer than the limits: HTML holds only its first part
}

// FromPDF reads the text of the PDF that r holds (size bytes), page by page,
// and returns it as HTML: one <section data-page="N"> per page. A PDF without
// any text (scanned pages) is no error: its Result has HasText false. A PDF
// that cannot be read is ErrUnreadable.
//
// It stops when ctx ends, with ctx's error. It looks at ctx between pages,
// and the library runs in a goroutine of its own, so even a page that the
// library gets stuck on cannot hold the caller past the end of ctx. That
// goroutine then ends once it has finished the page, or when it next reads
// from r after the caller has closed it.
func FromPDF(ctx context.Context, r io.ReaderAt, size int64) (Result, error) {
	return fromPDF(ctx, r, size, defaultLimits)
}

func fromPDF(ctx context.Context, r io.ReaderAt, size int64, lim limits) (Result, error) {
	type outcome struct {
		res Result
		err error
	}
	// Room for one, so the goroutine never waits, even after FromPDF has
	// returned without it.
	done := make(chan outcome, 1)
	go func() {
		res, err := readPDF(ctx, r, size, lim)
		done <- outcome{res, err}
	}()
	select {
	case o := <-done:
		return o.res, o.err
	case <-ctx.Done():
		return Result{}, ctx.Err()
	}
}

// readPDF does FromPDF's work. The library can panic on a broken PDF, and
// recover only catches a panic in its own goroutine: so here, not in
// FromPDF.
func readPDF(ctx context.Context, r io.ReaderAt, size int64, lim limits) (res Result, err error) {
	defer func() {
		if p := recover(); p != nil {
			res, err = Result{}, panicked(p)
		}
	}()
	doc, err := pdf.NewReader(r, size)
	if err != nil {
		return Result{}, refused(err)
	}
	res.Pages = max(doc.NumPage(), 0)

	var pages []string // the text of each page read
	chars, broken := 0, 0
	for n := 1; n <= res.Pages; n++ {
		if err := ctx.Err(); err != nil {
			return Result{}, err
		}
		if n > lim.pages || chars >= lim.chars {
			res.Truncated = true
			break
		}
		text, err := pageText(doc.Page(n))
		if err != nil {
			// One broken page: read the others.
			broken++
		}
		text, cut := cutAt(text, lim.chars-chars)
		chars += utf8.RuneCountInString(text)
		res.Truncated = res.Truncated || cut
		pages = append(pages, text)
	}
	if chars == 0 && broken > 0 {
		return Result{}, fmt.Errorf("%w: no page could be read (%d broken)", ErrUnreadable, broken)
	}
	if !hasText(pages) {
		return Result{Pages: res.Pages}, nil
	}

	var b strings.Builder
	for i, text := range pages {
		b.WriteString(`<section data-page="`)
		b.WriteString(strconv.Itoa(i + 1))
		b.WriteString(`">`)
		writeParagraphs(&b, text)
		b.WriteString("</section>")
	}
	if res.Truncated {
		b.WriteString(truncatedNote)
	}
	res.HTML, res.HasText = b.String(), true
	return res, nil
}

// The errors of the PDF library can quote a piece of the file ("unexpected
// keyword …"), and errors reach the logs, where no file content may go. So
// ErrUnreadable only says what kind of trouble it was.

// refused is ErrUnreadable for a PDF that the library would not open.
func refused(err error) error {
	if errors.Is(err, pdf.ErrInvalidPassword) {
		return fmt.Errorf("%w: the PDF is encrypted", ErrUnreadable)
	}
	return fmt.Errorf("%w: the PDF is malformed", ErrUnreadable)
}

// panicked is ErrUnreadable for a PDF that the library panicked on. A
// runtime error (an index out of range, say) holds nothing of the file, so
// its text is kept: it points to the bug.
func panicked(p any) error {
	if re, ok := p.(runtime.Error); ok {
		return fmt.Errorf("%w: the PDF library panicked: %v", ErrUnreadable, re)
	}
	return fmt.Errorf("%w: the PDF library panicked on a malformed PDF", ErrUnreadable)
}

// pageText is the cleaned text of one page, without the space around it; ""
// for a page without any.
func pageText(page pdf.Page) (string, error) {
	if page.V.IsNull() {
		return "", nil
	}
	text, err := page.GetPlainText(nil)
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(clean(text)), nil
}

// FromText reads a text file (TXT or MD, which the upload checked to be
// UTF-8) and returns it as HTML paragraphs. A file without any text is no
// error: its Result has HasText false. It stops when ctx ends, with ctx's
// error.
func FromText(ctx context.Context, r io.Reader) (Result, error) {
	return fromText(ctx, r, defaultLimits)
}

func fromText(ctx context.Context, r io.Reader, lim limits) (Result, error) {
	// A character takes at most utf8.UTFMax bytes, so this many bytes hold
	// every character the limit keeps, and one byte more tells there is more.
	limit := int64(lim.chars)*utf8.UTFMax + 1
	data, err := readAll(ctx, io.LimitReader(r, limit))
	if err != nil {
		return Result{}, err
	}
	text, cut := cutAt(strings.TrimSpace(clean(string(data))), lim.chars)
	res := Result{Truncated: cut || int64(len(data)) == limit}
	if text == "" {
		return Result{}, nil
	}
	var b strings.Builder
	writeParagraphs(&b, text)
	if res.Truncated {
		b.WriteString(truncatedNote)
	}
	res.HTML, res.HasText = b.String(), true
	return res, nil
}

// readAll reads r to its end, 32 KB at a time, and stops when ctx ends.
func readAll(ctx context.Context, r io.Reader) ([]byte, error) {
	var data []byte
	buf := make([]byte, 32<<10)
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		n, err := r.Read(buf)
		data = append(data, buf[:n]...)
		if errors.Is(err, io.EOF) {
			return data, nil
		}
		if err != nil {
			return nil, fmt.Errorf("extract: read the file: %w", err)
		}
	}
}

// clean makes extracted text fit to store and to show. Bytes that are not
// UTF-8 become "�": Postgres refuses them. "\r\n" and a lone "\r" become
// "\n". Control characters go, but newlines and tabs stay: Postgres refuses
// NUL, and the others only make noise.
func clean(s string) string {
	s = strings.ToValidUTF8(s, "\uFFFD")
	s = strings.ReplaceAll(s, "\r\n", "\n")
	s = strings.ReplaceAll(s, "\r", "\n")
	return strings.Map(func(r rune) rune {
		if r != '\n' && r != '\t' && unicode.IsControl(r) {
			return -1 // drop it
		}
		return r
	}, s)
}

// cutAt keeps the first n characters of s (none when n <= 0), and reports
// whether it had to cut.
func cutAt(s string, n int) (string, bool) {
	if n <= 0 {
		return "", s != ""
	}
	i := 0
	for pos := range s {
		if i == n {
			return s[:pos], true
		}
		i++
	}
	return s, false
}

// hasText reports whether any of texts holds more than white space.
func hasText(texts []string) bool {
	for _, t := range texts {
		if strings.TrimSpace(t) != "" {
			return true
		}
	}
	return false
}

// writeParagraphs writes text as HTML paragraphs. A line that is empty, or
// only spaces, ends a paragraph; the lines of one paragraph are joined by
// <br>. Each line is escaped.
func writeParagraphs(b *strings.Builder, text string) {
	var lines []string
	flush := func() {
		if len(lines) == 0 {
			return
		}
		b.WriteString("<p>")
		for i, line := range lines {
			if i > 0 {
				b.WriteString("<br>")
			}
			b.WriteString(html.EscapeString(line))
		}
		b.WriteString("</p>")
		lines = lines[:0]
	}
	for line := range strings.SplitSeq(text, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			flush()
			continue
		}
		lines = append(lines, line)
	}
	flush()
}
