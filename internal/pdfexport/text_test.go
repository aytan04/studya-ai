package pdfexport

import (
	"slices"
	"strings"
	"testing"
	"unicode/utf8"
)

// clean leaves what fpdf can print, and turns the rest into what it can.
func TestClean(t *testing.T) {
	tests := []struct{ name, in, want string }{
		{"Azerbaijani stays", "Əli, İlqar: ağ, ı, ş, ç, ö, ü. Ə Ğ I Ş Ç Ö Ü", "Əli, İlqar: ağ, ı, ş, ç, ö, ü. Ə Ğ I Ş Ç Ö Ü"},
		{"an emoji", "Bəli 😀!", "Bəli ?!"},
		{"two emoji and a math letter", "😀👍 𝑥 = 2", "?? ? = 2"},
		{"the highest character", "a\U0010FFFFb", "a?b"},
		{"the last one fpdf takes stays", "a�b￿c", "a�b￿c"},
		{"Windows line ends", "one\r\ntwo\rthree", "one\ntwo\nthree"},
		{"Unicode line breaks", "one\u2028two\u2029three\u0085four", "one\ntwo\nthree\nfour"},
		{"a tab", "a\tb", "a    b"},
		{"control characters", "a\x00b\x07c\x1bd\x7fe\u009bf", "abcdef"},
		{"bytes that are not UTF-8", "a\xffb", "a�b"},
		{"empty", "", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := clean(tt.in)
			if got != tt.want {
				t.Errorf("clean(%q) = %q, want %q", tt.in, got, tt.want)
			}
			for _, r := range got {
				if r > 0xFFFF {
					t.Errorf("clean(%q) kept %q, above U+FFFF", tt.in, r)
				}
			}
		})
	}
}

// wrapTest is a document whose current font is the question text's, and the
// widths of the column the tests wrap text in.
func wrapTest(t *testing.T) (d *document, w, limit float64) {
	t.Helper()
	d = newDocument(QuestionSet{})
	d.use(textStyle)
	w = 60.0
	return d, w, w - 2*d.pdf.GetCellMargin()
}

// fits reports whether line fits in limit mm in the current font.
func fits(d *document, line string, limit float64) bool {
	return d.pdf.GetStringWidth(line) <= limit
}

// Words go on a line as long as they fit; then a new line starts. No line is
// too wide, none ends before it must, and the lines give the text back.
func TestWrapBreaksAtSpaces(t *testing.T) {
	d, w, limit := wrapTest(t)
	text := strings.Repeat("Hüceyrə canlıların ən kiçik quruluş vahididir. ", 8)
	text = strings.TrimSpace(text)
	lines := d.wrap(text, w)
	if len(lines) < 5 {
		t.Fatalf("%d lines, want many: %q", len(lines), lines)
	}
	if got := strings.Join(lines, " "); got != text {
		t.Errorf("the lines do not give the text back:\n%q\nwant\n%q", got, text)
	}
	for i, line := range lines {
		if !fits(d, line, limit) {
			t.Errorf("line %d is too wide: %q", i, line)
		}
		if i < len(lines)-1 {
			next := strings.Fields(lines[i+1])[0]
			if fits(d, line+" "+next, limit) {
				t.Errorf("line %d ends early: %q could take %q", i, line, next)
			}
		}
	}
}

// The space between two words counts: a word that would fit only without the
// space goes on the next line.
func TestWrapCountsTheSpaceBetweenWords(t *testing.T) {
	d, _, _ := wrapTest(t)
	_, size := d.pdf.GetFontSize()
	// column is the column, in mm, whose text may be units wide.
	column := func(units float64) float64 { return units*size/1000 + 2*d.pdf.GetCellMargin() }
	words := d.width("Hüceyrə") + d.width("bölünür")
	space := d.width(" ")
	if got := d.wrap("Hüceyrə bölünür", column(words+space/2)); !slices.Equal(got, []string{"Hüceyrə", "bölünür"}) {
		t.Errorf("a column with no room for the space: %q, want two lines", got)
	}
	if got := d.wrap("Hüceyrə bölünür", column(words+space+0.01)); !slices.Equal(got, []string{"Hüceyrə bölünür"}) {
		t.Errorf("a column just wide enough: %q, want one line", got)
	}
}

// For plain text, wrap breaks where fpdf's own SplitText (and MultiCell)
// would.
func TestWrapBreaksWhereFpdfDoes(t *testing.T) {
	d, w, _ := wrapTest(t)
	for _, text := range []string{
		"What is the main job of the cell membrane in a living cell, and why does it matter for the cell?",
		strings.Repeat("Mitoz və meyoz hüceyrə bölünməsinin iki növüdür. ", 6),
	} {
		text = strings.TrimSpace(text)
		if got, want := d.wrap(text, w), d.pdf.SplitText(text, w); !slices.Equal(got, want) {
			t.Errorf("wrap(%q) =\n%q\nSplitText gives\n%q", text, got, want)
		}
	}
}

// A word wider than the column is cut into parts that each fill a line.
func TestWrapCutsAWordWiderThanTheColumn(t *testing.T) {
	d, w, limit := wrapTest(t)
	word := strings.Repeat("Ə", 60)
	lines := d.wrap("Söz: "+word+" son", w)
	if len(lines) < 3 || lines[0] != "Söz:" || lines[len(lines)-1] == "" {
		t.Fatalf("lines = %q", lines)
	}
	parts := strings.Join(lines[1:], "")
	if !strings.HasPrefix(parts, word) || !strings.HasSuffix(parts, "son") {
		t.Errorf("the parts %q do not give the word back", lines[1:])
	}
	for i, line := range lines {
		if !fits(d, line, limit) {
			t.Errorf("line %d is too wide: %q", i, line)
		}
	}
	// Each part but the last is as long as fits: one more letter would not.
	if !fits(d, lines[1], limit) || fits(d, lines[1]+"Ə", limit) {
		t.Errorf("the first part %q (%d letters) is not as long as fits", lines[1], utf8.RuneCountInString(lines[1]))
	}
}

// "\n" starts a new line; an empty line stays, and so do the spaces at the
// start of a line (code keeps its indent).
func TestWrapKeepsLineBreaksAndIndents(t *testing.T) {
	d, w, _ := wrapTest(t)
	got := d.wrap("for i in range(3):\n    print(i)\n\nend", w)
	want := []string{"for i in range(3):", "    print(i)", "", "end"}
	if !slices.Equal(got, want) {
		t.Errorf("wrap = %q, want %q", got, want)
	}
}

// A combining accent takes no room: a text written with them breaks where
// the same text without them does. (SplitText would break at every accent.)
func TestWrapCountsAccentsAsNoWidth(t *testing.T) {
	d, w, _ := wrapTest(t)
	plain := strings.TrimSpace(strings.Repeat("cafe ole ", 12))
	accented := strings.ReplaceAll(plain, "e", "e\u0301")
	p, a := d.wrap(plain, w), d.wrap(accented, w)
	if len(p) != len(a) {
		t.Fatalf("%d lines without accents, %d with them:\n%q\n%q", len(p), len(a), p, a)
	}
	for i := range p {
		if strings.ReplaceAll(a[i], "\u0301", "") != p[i] {
			t.Errorf("line %d: %q, want %q with accents", i, a[i], p[i])
		}
	}
}
