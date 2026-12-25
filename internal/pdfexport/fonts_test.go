package pdfexport

import (
	"bytes"
	"os"
	"testing"

	"codeberg.org/go-pdf/fpdf"
)

// Both fonts may be embedded in a PDF, and have a glyph for every letter of
// Azerbaijani, and for the other characters the PDF prints itself: the "·"
// of the footer and the type line, the "?" of an emoji, the "_" of the
// answer line, and "�".
func TestFontsHaveEveryAzerbaijaniLetter(t *testing.T) {
	for _, f := range []struct {
		file     string
		embedded []byte
	}{
		{"fonts/DejaVuSansCondensed.ttf", regularFont},
		{"fonts/DejaVuSansCondensed-Bold.ttf", boldFont},
	} {
		disk, err := os.ReadFile(f.file)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(disk, f.embedded) {
			t.Errorf("%s: the embedded bytes are not the file", f.file)
		}
		font, err := fpdf.TtfParse(f.file)
		if err != nil {
			t.Fatalf("%s: %v", f.file, err)
		}
		if !font.Embeddable {
			t.Errorf("%s: the font may not be embedded", f.file)
		}
		for _, r := range "əƏğĞıIİişŞçÇöÖüÜ" + "·?_�" {
			if font.Chars[uint16(r)] == 0 {
				t.Errorf("%s has no glyph for %q (U+%04X)", f.file, r, r)
			}
		}
	}
}

// The license of the fonts ships with them, as it demands.
func TestTheFontsLicenseIsThere(t *testing.T) {
	b, err := os.ReadFile("fonts/LICENSE")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"Bitstream Vera Fonts Copyright", "DejaVu changes are in public domain", "Arev Fonts Copyright"} {
		if !bytes.Contains(b, []byte(want)) {
			t.Errorf("fonts/LICENSE does not say %q", want)
		}
	}
}
