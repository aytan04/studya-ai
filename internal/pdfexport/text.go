package pdfexport

import (
	"strings"
	"unicode"
)

// clean makes s safe to print. fpdf cannot take every character, and a
// character without a glyph in the font prints as an empty box:
//
//   - A character above U+FFFF (an emoji such as 😀, or 𝑥) becomes "?".
//     fpdf 0.12 panics on them (its issue #112), so one emoji in one
//     question would break the PDF of the whole workbench.
//   - "\r\n", "\r" and the Unicode line and paragraph separators become "\n".
//   - A tab becomes four spaces.
//   - Any other control character is left out.
//
// Bytes that are not UTF-8 become U+FFFD, "�", which the fonts have.
func clean(s string) string {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		switch {
		case r > 0xFFFF:
			b.WriteByte('?')
		case r == '\n':
			b.WriteByte('\n')
		case r == '\r', r == '\u2028', r == '\u2029', r == '\u0085':
			b.WriteByte('\n')
		case r == '\t':
			b.WriteString("    ")
		case unicode.IsControl(r):
			// left out
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

// wrap splits text into the lines that fit in a column w mm wide, in the
// current font. A line ends at the last space that fits; a word wider than
// the whole column is cut where it reaches the edge. "\n" starts a new line.
//
// The lines are then printed exactly as they are (see document.print), so
// the height measured before printing is the height printed: that is how a
// question is kept on one page. MultiCell would split the lines itself, and
// fpdf's SplitText, which could measure them, counts some characters (a
// combining accent, a character the font lacks) differently from MultiCell.
func (d *document) wrap(text string, w float64) []string {
	_, size := d.pdf.GetFontSize()
	// The width the text may take, in the font's units (1000 to the font
	// size), as fpdf measures: CellFormat keeps a small margin on each side.
	limit := (w - 2*d.pdf.GetCellMargin()) * 1000 / size
	space := d.width(" ")

	var lines []string
	for paragraph := range strings.SplitSeq(text, "\n") {
		var words []string // the words of the line so far
		width := 0.0       // their width, with the spaces between them
		for word := range strings.SplitSeq(paragraph, " ") {
			ww := d.width(word)
			if len(words) > 0 && width+space+ww > limit {
				lines = append(lines, strings.Join(words, " "))
				words, width = nil, 0
			}
			// A word wider than the whole column: each part that fits goes on
			// a line of its own.
			for len(words) == 0 && ww > limit {
				var head string
				head, word = d.cut(word, limit)
				lines = append(lines, head)
				ww = d.width(word)
			}
			if len(words) > 0 {
				width += space
			}
			words = append(words, word)
			width += ww
		}
		lines = append(lines, strings.Join(words, " "))
	}
	return lines
}

// cut splits word after as many of its characters as fit in limit, at least
// one, so that wrap always moves on.
func (d *document) cut(word string, limit float64) (head, rest string) {
	width := 0.0
	for i, r := range word {
		width += d.width(string(r))
		if width > limit && i > 0 {
			return word[:i], word[i:]
		}
	}
	return word, ""
}

// width is the width of s in the current font, in the font's units. fpdf
// adds up the width of each character: a combining accent counts 0, and a
// character the font lacks the width of its empty box.
func (d *document) width(s string) float64 {
	return float64(d.pdf.GetStringSymbolWidth(s))
}
