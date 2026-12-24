// Package extracttest makes small, valid PDF files for tests, so no test
// needs a PDF file on disk.
package extracttest

import (
	"bytes"
	"fmt"
	"strings"
)

// PDF returns a PDF with one page for each of pages. Each line of a page's
// text ("\n" between lines) is a text object of its own, as most programs
// that write PDFs make them, and an empty line reads as a blank line. A page
// "" has no text at all, like a scanned page.
func PDF(pages ...string) []byte {
	var b bytes.Buffer
	var offsets []int // where each object starts; object n is offsets[n-1]
	object := func(body string) {
		offsets = append(offsets, b.Len())
		fmt.Fprintf(&b, "%d 0 obj\n%s\nendobj\n", len(offsets), body)
	}

	b.WriteString("%PDF-1.4\n")
	// Objects 1, 2 and 3 are the catalog, the page tree and the font; then
	// each page is two objects: the page, and its content.
	kids := make([]string, len(pages))
	for i := range pages {
		kids[i] = fmt.Sprintf("%d 0 R", 4+2*i)
	}
	object("<< /Type /Catalog /Pages 2 0 R >>")
	object(fmt.Sprintf("<< /Type /Pages /Kids [%s] /Count %d >>", strings.Join(kids, " "), len(pages)))
	object("<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica >>")
	for i, text := range pages {
		object(fmt.Sprintf("<< /Type /Page /Parent 2 0 R /MediaBox [0 0 612 792] "+
			"/Resources << /Font << /F1 3 0 R >> >> /Contents %d 0 R >>", 5+2*i))
		stream := content(text)
		object(fmt.Sprintf("<< /Length %d >>\nstream\n%s\nendstream", len(stream), stream))
	}

	// The table of where each object starts, which a reader looks up first.
	xref := b.Len()
	fmt.Fprintf(&b, "xref\n0 %d\n0000000000 65535 f \n", len(offsets)+1)
	for _, off := range offsets {
		fmt.Fprintf(&b, "%010d 00000 n \n", off)
	}
	fmt.Fprintf(&b, "trailer\n<< /Size %d /Root 1 0 R >>\nstartxref\n%d\n%%%%EOF\n", len(offsets)+1, xref)
	return b.Bytes()
}

// content is a page's content stream: each line of text in a text object of
// its own, one under the other.
func content(text string) string {
	if text == "" {
		return ""
	}
	var s strings.Builder
	for i, line := range strings.Split(text, "\n") {
		fmt.Fprintf(&s, "BT /F1 12 Tf 72 %d Td (%s) Tj ET\n", 750-14*i, pdfString.Replace(line))
	}
	return s.String()
}

// pdfString escapes the characters that end or escape a PDF string.
var pdfString = strings.NewReplacer(`\`, `\\`, `(`, `\(`, `)`, `\)`)
