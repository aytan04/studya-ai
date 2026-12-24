package extracttest

import (
	"bytes"
	"image"
	"image/color"
	"image/png"

	"codeberg.org/go-pdf/fpdf"
)

// WritePDF returns a PDF that fpdf, a real PDF writer, makes: one A4 page for
// each of pages, its text in Helvetica, its lines broken where they are too
// long, and its content compressed, as in most PDFs. A page "" has no text at
// all. Unlike PDF, it puts no blank line between paragraphs: fpdf writes
// nothing for an empty line.
func WritePDF(pages ...string) []byte {
	f := fpdf.New("P", "mm", "A4", "")
	f.SetFont("Helvetica", "", 11)
	for _, text := range pages {
		f.AddPage()
		if text != "" {
			f.MultiCell(0, 5, text, "", "L", false)
		}
	}
	return output(f)
}

// ScannedPDF returns a PDF like one of scanned pages: one page that holds an
// image, and no text at all.
func ScannedPDF() []byte {
	img := image.NewGray(image.Rect(0, 0, 80, 100))
	for x := range 80 {
		img.SetGray(x, x, color.Gray{Y: 200}) // a line, like a mark on the page
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		panic(err)
	}
	f := fpdf.New("P", "mm", "A4", "")
	f.AddPage()
	opts := fpdf.ImageOptions{ImageType: "PNG"}
	f.RegisterImageOptionsReader("scan", opts, &buf)
	f.ImageOptions("scan", 10, 10, 120, 0, false, opts, 0, "")
	return output(f)
}

// output is the PDF that f made. It is for tests: an error is a bug in the
// test, so it panics.
func output(f *fpdf.Fpdf) []byte {
	var b bytes.Buffer
	if err := f.Output(&b); err != nil {
		panic(err)
	}
	return b.Bytes()
}
