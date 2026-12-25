package pdfexport

import (
	"strings"

	"codeberg.org/go-pdf/fpdf"
)

// The page: A4, portrait, in mm, with a margin of 15 mm on every side. The
// footer sits inside the bottom margin.
const (
	pageWidth   = 210.0
	pageHeight  = 297.0
	margin      = 15.0
	bottom      = pageHeight - margin // where the text of a page must end
	columnWidth = pageWidth - 2*margin

	// footerFromBottom is where the footer's line starts, from the page's
	// bottom edge.
	footerFromBottom = 11.0
	// numberWidth is the column of the question numbers ("500." fits), and
	// letterWidth the column of an option's letter ("A)").
	numberWidth = 11.0
	letterWidth = 7.0

	// slack is the rounding that adding up line heights may leave, in mm:
	// a block that place found to fit must not break in print over it.
	slack = 0.001
)

// mmPerPoint turns a font size in points into mm, and lineSpacing is the
// height of a line of text, in font sizes.
const (
	mmPerPoint  = 25.4 / 72
	lineSpacing = 1.35
)

// grayText is the gray of the small lines: the type and difficulty, the
// explanations, the footer.
const grayText = 105

// style is how a text looks: its font, bold or not, its size in points, and
// whether it is gray.
type style struct {
	bold bool
	size float64
	gray bool
}

// lineHeight is the height of one line of text in style s, in mm.
func (s style) lineHeight() float64 {
	return s.size * mmPerPoint * lineSpacing
}

// The styles of the PDF.
var (
	titleStyle   = style{bold: true, size: 16}
	headerStyle  = style{size: 10}
	noteStyle    = style{bold: true, size: 10}
	sectionStyle = style{bold: true, size: 14}
	textStyle    = style{size: 11}
	numberStyle  = style{bold: true, size: 11}
	metaStyle    = style{size: 8.5, gray: true}
	optionStyle  = style{size: 10.5}
	answerStyle  = style{bold: true, size: 10.5}
	keyStyle     = style{bold: true, size: 10.5} // the numbers of the answer key
	explainStyle = style{size: 9.5, gray: true}
	footerStyle  = style{size: 8, gray: true}
)

// document is one PDF while it is being made.
type document struct {
	pdf *fpdf.Fpdf
}

// use makes s the style of the text printed next.
func (d *document) use(s style) {
	font := ""
	if s.bold {
		font = "B"
	}
	d.pdf.SetFont(fontFamily, font, s.size)
	if s.gray {
		d.pdf.SetTextColor(grayText, grayText, grayText)
	} else {
		d.pdf.SetTextColor(0, 0, 0)
	}
}

// A piece is one text of a block, ready to print: its lines (see wrap) fill a
// column w mm wide that starts at x. Its label, a question's number or an
// option's letter, goes in front of its first line, at labelX.
type piece struct {
	style      style
	x, w       float64
	lines      []string
	label      string
	labelStyle style
	labelX     float64
	gapAfter   float64 // the space below the piece, in mm
}

// text is the piece of text in style s, in a column w mm wide at x. Spaces
// and line breaks at its two ends are left out.
func (d *document) text(s style, x, w float64, text string) piece {
	d.use(s)
	return piece{style: s, x: x, w: w, lines: d.wrap(strings.TrimSpace(clean(text)), w)}
}

// labeled puts label in front of the piece's first line, at x, in style s.
func (p piece) labeled(label string, s style, x float64) piece {
	p.label, p.labelStyle, p.labelX = label, s, x
	return p
}

// after leaves gap mm of space below the piece.
func (p piece) after(gap float64) piece {
	p.gapAfter = gap
	return p
}

// height is the height the piece takes, with the space below it.
func (p piece) height() float64 {
	return float64(len(p.lines))*p.style.lineHeight() + p.gapAfter
}

// place prints a block: a question, or an entry of the answer key. A block
// that does not fit on the rest of the page, but fits on a page of its own,
// starts on the next page: so a question is split over two pages only when
// it is longer than a page.
func (d *document) place(block []piece) {
	if len(block) == 0 {
		return
	}
	height := 0.0
	for _, p := range block {
		height += p.height()
	}
	height -= block[len(block)-1].gapAfter // the space after the block may go past the page's end
	if d.pdf.GetY()+height > bottom && height <= bottom-margin {
		d.pdf.AddPage()
	}
	for _, p := range block {
		d.print(p)
	}
}

// print prints the piece's lines, one under the other, from where the last
// text ended. A line that does not fit on the page starts the next one.
func (d *document) print(p piece) {
	h := p.style.lineHeight()
	for i, line := range p.lines {
		if d.pdf.GetY()+h > bottom+slack {
			d.pdf.AddPage()
		}
		y := d.pdf.GetY()
		if i == 0 && p.label != "" {
			d.use(p.labelStyle)
			d.pdf.SetXY(p.labelX, y)
			d.pdf.CellFormat(p.x-p.labelX, h, p.label, "", 0, "L", false, 0, "")
		}
		d.use(p.style)
		d.pdf.SetXY(p.x, y)
		d.pdf.CellFormat(p.w, h, line, "", 1, "L", false, 0, "")
	}
	d.pdf.SetY(d.pdf.GetY() + p.gapAfter)
}
