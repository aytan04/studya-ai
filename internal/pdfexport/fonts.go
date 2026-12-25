// Package pdfexport makes the PDF files that the API sends for download: for
// now the questions of a workbench (Questions). It only makes the file: what
// goes in it, and how it looks. Who may download it, and the HTTP answer, are
// the business of the feature that calls it.
package pdfexport

import (
	_ "embed"

	"codeberg.org/go-pdf/fpdf"
)

// The fonts of every PDF: DejaVu Sans Condensed, regular and bold, copied
// from fpdf's own font folder (codeberg.org/go-pdf/fpdf v0.12.0), under the
// free license in fonts/LICENSE. The PDF core fonts (Helvetica, Times, ...)
// have no "ə", so they would print Azerbaijani wrong. These fonts have every
// Azerbaijani letter (fonts_test.go checks it), and a PDF embeds only the
// letters it uses, so the files stay small.

//go:embed fonts/DejaVuSansCondensed.ttf
var regularFont []byte

//go:embed fonts/DejaVuSansCondensed-Bold.ttf
var boldFont []byte

// fontFamily is the name the fonts get inside a PDF.
const fontFamily = "DejaVu"

// addFonts makes the fonts known to pdf, as fontFamily, regular ("") and bold
// ("B"). fpdf only reads the bytes: many PDFs may use them at the same time.
func addFonts(pdf *fpdf.Fpdf) {
	pdf.AddUTF8FontFromBytes(fontFamily, "", regularFont)
	pdf.AddUTF8FontFromBytes(fontFamily, "B", boldFont)
}
