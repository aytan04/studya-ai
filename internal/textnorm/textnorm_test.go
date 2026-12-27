package textnorm

import "testing"

// cedilla is a mark written as a character of its own: "s" and a cedilla is
// "ş". It is built from its number: written as it is, it would be invisible
// in the file.
const cedilla rune = 0x0327

// Normalize gives the form that the spec names for the examples: the same
// for "Bakı", "BAKI", " baki. " and "Baki".
func TestNormalize(t *testing.T) {
	for in, want := range map[string]string{
		"Bakı":                 "baki",
		"BAKI":                 "baki",
		" baki. ":              "baki",
		"Baki":                 "baki",
		"İstanbul":             "istanbul",
		"  Heydər   Əliyev!  ": "heydər əliyev",
		"Şəhər, kənd; çay":     "şəhər kənd çay",
		"«Gəncə» — şəhər…":     "gəncə şəhər",
		"":                     "",
		"?!":                   "",
		"3.14":                 "3 14",
		"1.000.000 manat":      "1 000 000 manat",
		"(2) və 3.":            "2 və 3",
	} {
		if got := Normalize(in); got != want {
			t.Errorf("Normalize(%q) = %q, want %q", in, got, want)
		}
	}
}

// Only a punctuation mark between two digits becomes a space; one next to a
// single digit goes, as any other.
func TestNormalizeDigits(t *testing.T) {
	for in, want := range map[string]string{
		"3,14":     "3 14",
		"1-2":      "1 2",
		"COVID-19": "covid19",
		"19-cu":    "19cu",
		"-5":       "5",
		"5.":       "5",
		"(5)":      "5",
	} {
		if got := Normalize(in); got != want {
			t.Errorf("Normalize(%q) = %q, want %q", in, got, want)
		}
	}
}

// Squeeze keeps the punctuation, and drops every space.
func TestSqueeze(t *testing.T) {
	for in, want := range map[string]string{
		"Mito sis":      "mitosis",
		"  BAKI  ":      "baki",
		"In  the\tcell": "inthecell",
		"3.14":          "3.14",
		"DNA?":          "dna?",
		"":              "",
	} {
		if got := Squeeze(in); got != want {
			t.Errorf("Squeeze(%q) = %q, want %q", in, got, want)
		}
	}
}

// fold makes the ways of typing a letter one, and lowers by the
// Azerbaijani rules.
func TestFold(t *testing.T) {
	for _, tt := range []struct{ name, in, want string }{
		{"I is ı, and ı is i", "BAKI", "baki"},
		{"ı is i", "Bakı", "baki"},
		{"İ is i", "İSTANBUL", "istanbul"},
		{"the letters of Azerbaijani", "ŞƏKİ ÇAY ĞÖÜ", "şəki çay ğöü"},
		{"a letter and its mark are the letter", "s" + string(cedilla) + "əki", "şəki"},
		{"İ typed as I and a dot is i", "I" + string(DotAbove), "i"},
		{"the dot that JavaScript's lower case leaves goes", "i" + string(DotAbove) + "stanbul", "istanbul"},
		{"spaces and punctuation stay", " Bakı, Gəncə ", " baki, gəncə "},
	} {
		if got := fold(tt.in); got != tt.want {
			t.Errorf("%s: fold(%q) = %q, want %q", tt.name, tt.in, got, tt.want)
		}
	}
}
