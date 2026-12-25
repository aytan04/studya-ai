package extract

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/aytan04/studya/internal/extract/extracttest"
)

// FromPDF never panics on any bytes: it reads them, or says ErrUnreadable.
// What it reads is valid UTF-8, and HasText says whether there is any. See
// question/fuzz_test.go for how the fuzz tests run.
func FuzzFromPDF(f *testing.F) {
	f.Add(extracttest.WritePDF("Cells divide.", "Hüceyrə bölünür."))
	f.Add(extracttest.PDF("The cell is the unit of life."))
	f.Add(extracttest.ScannedPDF())
	f.Add([]byte("%PDF-1.4\nthis is not really a PDF\n"))
	f.Add([]byte("%PDF-1.7\n1 0 obj << /Type /Catalog /Pages 2 0 R >> endobj\ntrailer << /Root 1 0 R >>\n%%EOF"))
	f.Add([]byte{})
	f.Fuzz(func(t *testing.T, data []byte) {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		res, err := FromPDF(ctx, bytes.NewReader(data), int64(len(data)))
		switch {
		case errors.Is(err, context.DeadlineExceeded):
			t.Fatalf("FromPDF took more than 10 seconds on %d bytes: %.100q", len(data), data)
		case err != nil && !errors.Is(err, ErrUnreadable):
			t.Fatalf("FromPDF = %v, want nil or ErrUnreadable", err)
		case err != nil:
			return
		}
		if !utf8.ValidString(res.HTML) || res.HasText != (res.HTML != "") || (res.HasText && !strings.HasPrefix(res.HTML, "<section")) {
			t.Fatalf("FromPDF = %+v: not valid UTF-8 HTML, or HasText is wrong", res)
		}
	})
}
