package extract

import (
	"bytes"
	"context"
	"errors"
	"math/rand/v2"
	"strings"
	"testing"

	"github.com/aytan04/studya/internal/extract/extracttest"
)

// These tests read PDFs that fpdf, a real PDF writer, makes: with compressed
// content and real fonts, as most PDFs have them. extracttest.PDF's small
// PDFs are for the tests that change exact bytes of a file.

// fromPDFBytes reads the PDF that data holds.
func fromPDFBytes(data []byte) (Result, error) {
	return FromPDF(context.Background(), bytes.NewReader(data), int64(len(data)))
}

func TestFromPDFOfAPDFWriter(t *testing.T) {
	data := extracttest.WritePDF("Cell biology\nThe cell is the unit of life.")
	if !bytes.Contains(data, []byte("/FlateDecode")) {
		t.Fatal("fpdf wrote no compressed content: the test would not check what it should")
	}
	res, err := fromPDFBytes(data)
	want := Result{HTML: `<section data-page="1"><p>Cell biology<br>The cell is the unit of life.</p></section>`, HasText: true, Pages: 1}
	if err != nil || res != want {
		t.Errorf("FromPDF = %+v, %v\nwant %+v", res, err, want)
	}
}

func TestFromPDFOfAPDFWriterWithTwoPages(t *testing.T) {
	res, err := fromPDFBytes(extracttest.WritePDF("First page", "Second page"))
	want := `<section data-page="1"><p>First page</p></section><section data-page="2"><p>Second page</p></section>`
	if err != nil || res.HTML != want || res.Pages != 2 {
		t.Errorf("FromPDF = %+v, %v\nwant the HTML %q", res, err, want)
	}
}

// A script in a PDF's text comes out as text, never as a tag.
func TestFromPDFOfAPDFWriterEscapes(t *testing.T) {
	res, err := fromPDFBytes(extracttest.WritePDF(`Notes <script>alert("hi")</script> & more`))
	want := `<section data-page="1"><p>Notes &lt;script&gt;alert(&#34;hi&#34;)&lt;/script&gt; &amp; more</p></section>`
	if err != nil || res.HTML != want || strings.Contains(res.HTML, "<script") {
		t.Errorf("FromPDF = %q, %v\nwant %q", res.HTML, err, want)
	}
}

// A page without text, and a scanned page (an image, no text), are no error:
// the PDF has no text.
func TestFromPDFOfAPDFWriterWithoutText(t *testing.T) {
	for label, data := range map[string][]byte{
		"an empty page":  extracttest.WritePDF(""),
		"a scanned page": extracttest.ScannedPDF(),
	} {
		if res, err := fromPDFBytes(data); err != nil || res != (Result{Pages: 1}) {
			t.Errorf("%s: FromPDF = %+v, %v; want one page, no text, no error", label, res, err)
		}
	}
}

// Bytes that are not a PDF, even after a PDF's first line: ErrUnreadable,
// never a panic.
func TestFromPDFOfRandomBytes(t *testing.T) {
	rng := rand.New(rand.NewPCG(11, 2026))
	for i := range 200 {
		data := make([]byte, 16+rng.IntN(4096))
		for j := range data {
			data[j] = byte(rng.UintN(256))
		}
		if i%2 == 1 {
			copy(data, "%PDF-1.4\n")
		}
		if _, err := fromPDFBytes(data); !errors.Is(err, ErrUnreadable) {
			t.Fatalf("random bytes %d: err = %v, want ErrUnreadable", i, err)
		}
	}
}

// The real limit: a PDF of more than 1,000,000 characters is cut there, its
// start kept, its end left out.
func TestFromPDFOfAPDFWriterPastTheCharLimit(t *testing.T) {
	line := strings.Repeat("abcdefghi ", 9) + "end\n" // 94 characters
	res, err := fromPDFBytes(extracttest.WritePDF("THE START\n" + strings.Repeat(line, 11_000) + "THE END"))
	start, end := strings.Contains(res.HTML, "THE START"), strings.Contains(res.HTML, "THE END")
	if err != nil || !res.HasText || !res.Truncated || !strings.HasSuffix(res.HTML, truncatedNote) || !start || end || res.Pages >= maxPages {
		t.Errorf("FromPDF: err %v, %d pages, truncated %v, the start %v, the end %v; want the start only, cut at the limit",
			err, res.Pages, res.Truncated, start, end)
	}
}
