package quiz

import (
	"strings"
	"testing"

	"github.com/aytan04/studya/internal/question"
)

// Marks written as characters of their own, so that a test can type a
// letter in two ways. They are built from their numbers: written as they
// are, they would be invisible in the file.
const (
	cedilla     rune = 0x0327 // "s" and a cedilla is "ş"
	acuteAccent rune = 0x0301 // "e" and an acute accent is "é"
)

// The questions of TestGrade.
var (
	cells = Question{Type: question.MultipleChoice, Options: []string{"Mitosis", "Meiosis", "Osmosis", "Fission"},
		CorrectAnswer: "Mitosis"}
	capital = Question{Type: question.MultipleChoice, Options: []string{"Bakı", "Gəncə", "Şəki", "Quba"},
		CorrectAnswer: "Bakı"}
	// Two options that NFC makes one text: "Café" in one character for the
	// é, and "Cafe" with an accent mark of its own.
	cafe = Question{Type: question.MultipleChoice,
		Options:       []string{"Café", "Cafe" + string(acuteAccent), "Tea", "Milk"},
		CorrectAnswer: "Café"}
	isTrue  = Question{Type: question.TrueFalse, Options: []string{"True", "False"}, CorrectAnswer: "True"}
	isFalse = Question{Type: question.TrueFalse, Options: []string{"True", "False"}, CorrectAnswer: "False"}
	baku    = shortAnswer("Bakı")
	turkey  = shortAnswer("İstanbul")
	sheki   = shortAnswer("Şəki")
	divide  = shortAnswer("By mitosis")
	what    = shortAnswer("?")
	pi      = shortAnswer("3.14")
	half    = shortAnswer("1/2")
)

func shortAnswer(correct string) Question {
	return Question{Type: question.ShortAnswer, Options: []string{}, CorrectAnswer: correct}
}

func TestGrade(t *testing.T) {
	dot := string(dotAbove)
	tests := []struct {
		name     string
		q        Question
		answer   string
		answered bool
		want     bool
	}{
		// multiple_choice: the frontend sends the option's text.
		{"the correct option", cells, "Mitosis", true, true},
		{"the correct option, in another case, with spaces around", cells, "  mITOSIS ", true, true},
		{"the correct option, with a space inside", cells, "Mito sis", true, true},
		{"a different option", cells, "Meiosis", true, false},
		{"the correct option with a full stop: not only case or spaces", cells, "Mitosis.", true, false},
		{"an Azerbaijani option in capitals", capital, "BAKI", true, true},
		// question.Normalize takes Bakı and Baki for the same option, so
		// one question can never have both.
		{"Baki for the option Bakı: ı and i are one letter", capital, "Baki", true, true},
		{"another Azerbaijani option", capital, "Gəncə", true, false},
		{"no option", cells, "", true, false},
		{"the option that only looks like the correct one", cafe, "Cafe" + string(acuteAccent), true, false},
		{"no option, in capitals, like the correct one", cafe, "CAFÉ", true, true},

		// true_false: English or Azerbaijani, in any case.
		{"True", isTrue, "True", true, true},
		{"true", isTrue, "true", true, true},
		{"TRUE", isTrue, "TRUE", true, true},
		{"doğru", isTrue, "doğru", true, true},
		{"Doğru", isTrue, "Doğru", true, true},
		{"DOĞRU", isTrue, "DOĞRU", true, true},
		{"False for a true one", isTrue, "False", true, false},
		{"yes is neither", isTrue, "yes", true, false},
		{"dogru without its ğ is neither", isTrue, "dogru", true, false},
		{"nothing for a true one", isTrue, "", true, false},
		{"False", isFalse, "False", true, true},
		{"false", isFalse, "false", true, true},
		{"yanlış", isFalse, "yanlış", true, true},
		{"Yanlış", isFalse, "Yanlış", true, true},
		{"YANLIŞ", isFalse, "YANLIŞ", true, true},
		{"doğru for a false one", isFalse, "doğru", true, false},
		// A row made by hand, not by Normalize: a correct answer that means
		// neither makes no answer right, though both mean neither.
		{"a broken correct answer", Question{Type: question.TrueFalse, CorrectAnswer: "maybe"}, "perhaps", true, false},

		// short_answer: Azerbaijani letters, case, spaces and punctuation.
		{"Bakı as written", baku, "Bakı", true, true},
		{"BAKI: I lowers to ı", baku, "BAKI", true, true},
		{"baki with spaces and a full stop", baku, " baki. ", true, true},
		{"Baki for Bakı", baku, "Baki", true, true},
		{"BAKİ: İ lowers to i", baku, "BAKİ", true, true},
		{"Bakı in quotes", baku, "«Bakı»", true, true},
		{"another city", baku, "Gəncə", true, false},
		{"istanbul for İstanbul", turkey, "istanbul", true, true},
		{"ISTANBUL for İstanbul", turkey, "ISTANBUL", true, true},
		{"İ typed as I and a dot", turkey, "I" + dot + "stanbul", true, true},
		{"i and a dot, as JavaScript lowers İ", turkey, "i" + dot + "stanbul", true, true},
		{"ŞƏKİ in capitals", sheki, "ŞƏKİ", true, true},
		{"ş typed as s and a cedilla", sheki, "s" + string(cedilla) + "əki", true, true},
		{"Seki: ş and ə are letters of their own", sheki, "Seki", true, false},
		{"other spaces, case and an exclamation mark", divide, "by   MITOSIS!", true, true},
		{"the right idea in other words: no AI grading", divide, "mitosis", true, false},
		{"an empty answer", baku, "", true, false},
		{"only spaces", baku, "   ", true, false},
		{"an answer of punctuation only, written the same", what, " ? ", true, true},
		{"an empty answer to a punctuation answer", what, "", true, false},
		{"other punctuation", what, "!", true, false},

		// Numbers: a mark between two digits keeps the parts apart.
		{"3.14 as written", pi, "3.14", true, true},
		{"3,14 with a decimal comma", pi, "3,14", true, true},
		{"3.14 with a full stop after it", pi, "3.14.", true, true},
		{"314 is another number", pi, "314", true, false},
		{"1/2 as written", half, "1/2", true, true},
		{"12 is another number", half, "12", true, false},

		// A question the user skipped is wrong, whatever the answer holds.
		{"a skipped short answer", baku, "Bakı", false, false},
		{"a skipped multiple choice", cells, "Mitosis", false, false},
		{"a skipped true or false", isTrue, "True", false, false},

		{"a type that no question has", Question{Type: "essay", CorrectAnswer: "Cells"}, "Cells", true, false},
	}
	for _, tt := range tests {
		if got := Grade(tt.q, tt.answer, tt.answered); got != tt.want {
			t.Errorf("%s: Grade(%s %q, %q, answered %v) = %v, want %v",
				tt.name, tt.q.Type, tt.q.CorrectAnswer, tt.answer, tt.answered, got, tt.want)
		}
	}
}

// normalize gives the form that the spec names for the examples: the same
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
		if got := normalize(in); got != want {
			t.Errorf("normalize(%q) = %q, want %q", in, got, want)
		}
	}
}

// Grade never panics. For any text, a short_answer question accepts its own
// correct answer and refuses a skipped one; a multiple_choice question that
// question.Normalize accepts takes its correct option and no other; and no
// answer is right for a true and for a false question at once.
func FuzzGrade(f *testing.F) {
	f.Add("Bakı", "Baki")
	f.Add("İstanbul", "ISTANBUL")
	f.Add("Café", "Cafe"+string(acuteAccent))
	f.Add("?", "")
	f.Add("By mitosis", "mitosis")
	f.Add("Doğru", "YANLIŞ")
	f.Fuzz(func(t *testing.T, correct, other string) {
		sa := shortAnswer(correct)
		if strings.TrimSpace(correct) != "" && !Grade(sa, correct, true) {
			t.Errorf("short answer %q: the correct answer itself is graded wrong", correct)
		}
		if Grade(sa, correct, false) || Grade(sa, other, false) {
			t.Errorf("short answer %q: a skipped question is graded right", correct)
		}

		n, err := question.Normalize(question.Question{Type: question.MultipleChoice, Text: "Which one is right?",
			Options: []string{correct, other, "Option C", "Option D"}, CorrectAnswer: correct}, question.AllTypes)
		if err == nil {
			mc := Question{Type: n.Type, Options: n.Options, CorrectAnswer: n.CorrectAnswer}
			for i, o := range n.Options {
				if got := Grade(mc, o, true); got != (i == 0) {
					t.Errorf("options %q, correct %q: the option %q is graded %v", n.Options, n.CorrectAnswer, o, got)
				}
			}
		}

		if Grade(isTrue, other, true) && Grade(isFalse, other, true) {
			t.Errorf("%q is right for a true question and for a false one", other)
		}
	})
}
