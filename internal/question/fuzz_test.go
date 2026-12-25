package question

import (
	"mime"
	"reflect"
	"strings"
	"testing"
)

// Fuzz tests feed random input to the code that reads what comes from
// outside: the AI's questions, and a workbench's name. go test runs each
// with its seeds only; make fuzz runs each on random input for a while (see
// the Makefile), and an input that fails is saved in testdata/fuzz, so that
// go test runs it from then on.

// Normalize never panics, and a question it keeps passes its rules again,
// unchanged. The options come as one string, a line each: a fuzz test
// takes no []string.
func FuzzNormalize(f *testing.F) {
	f.Add("multiple_choice", "medium", "Which part of the cell makes its energy?", "Mitochondrion\nNucleus\nRibosome\nVacuole", "mitochondrion ", "Page 1.")
	f.Add("true_false", "easy", "Plant cells have a cell wall.", "True\nFalse", "true", "")
	f.Add("short_answer", "hard", "What is the unit of life?", "", "The cell", "Page 2.")
	f.Add("multiple_choice", "mixed", "  Which?  ", "a\na\nb\nc", "A", "x")
	f.Add("essay", "", "", "", "", "")
	f.Add("true_false", "medium", "Bakı Azərbaycanın paytaxtıdır.", "Doğru\nYanlış", "Doğru", "")
	types := []Type{MultipleChoice, TrueFalse, ShortAnswer}
	f.Fuzz(func(t *testing.T, typ, difficulty, text, options, answer, explanation string) {
		var opts []string
		if options != "" {
			opts = strings.Split(options, "\n")
		}
		q := Question{Type: Type(typ), Difficulty: difficulty, Text: text, Options: opts, CorrectAnswer: answer, Explanation: explanation}
		got, err := Normalize(q, types)
		if err != nil {
			return
		}
		again, err := Normalize(got, types)
		if err != nil {
			t.Fatalf("Normalize kept %+v as %+v, which does not pass again: %v", q, got, err)
		}
		if !reflect.DeepEqual(again, got) {
			t.Fatalf("Normalize changed what it kept: %+v, then %+v", got, again)
		}
	})
}

// contentDisposition never panics, and its header is always valid: printable
// ASCII only, so no name can add a header of its own, with a filename of
// ASCII letters, digits, "-" and "_", and a filename* that holds the real
// name.
func FuzzContentDisposition(f *testing.F) {
	for _, name := range []string{
		"Biologiya 9-cu sinif", "Hüceyrə bölünməsi", "", `a/b\c"d;e`, "\r\nSet-Cookie: x=1", strings.Repeat("ə", 200), "\xff\xfe", "%41",
	} {
		f.Add(name)
	}
	f.Fuzz(func(t *testing.T, name string) {
		header := contentDisposition(name)
		for i := 0; i < len(header); i++ {
			if c := header[i]; c < 0x20 || c > 0x7e {
				t.Fatalf("contentDisposition(%q) = %q: byte %#x is not printable ASCII", name, header, c)
			}
		}
		disposition, params, err := mime.ParseMediaType(header)
		if err != nil || disposition != "attachment" {
			t.Fatalf("contentDisposition(%q) = %q, which does not parse: %q, %v", name, header, disposition, err)
		}
		// filename*, which ParseMediaType decodes, is the real name.
		if want := name + "-questions.pdf"; params["filename"] != want {
			t.Fatalf("contentDisposition(%q) = %q: filename* is %q, want %q", name, header, params["filename"], want)
		}
		// filename, which old clients read, is ASCII letters, digits, "-" and "_".
		_, rest, _ := strings.Cut(header, `filename="`)
		ascii, _, _ := strings.Cut(rest, `"`)
		base, ok := strings.CutSuffix(ascii, "-questions.pdf")
		if !ok || base == "" || len(base) > maxFileNameLength || strings.Trim(base, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789-_") != "" {
			t.Fatalf("contentDisposition(%q) = %q: the filename %q is not <ASCII>-questions.pdf", name, header, ascii)
		}
	})
}
