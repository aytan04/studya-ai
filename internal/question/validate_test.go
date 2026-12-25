package question

import (
	"errors"
	"reflect"
	"strings"
	"testing"
)

func TestNormalize(t *testing.T) {
	// mc is a multiple_choice question with these options and answer.
	mc := func(options []string, answer string) Question {
		return Question{Type: MultipleChoice, Difficulty: "easy", Text: "What is the capital of France?",
			Options: options, CorrectAnswer: answer, Explanation: "The notes say so."}
	}
	four := []string{"Paris", "Rome", "Berlin", "New York"}
	tests := []struct {
		name     string
		in       Question
		allowed  []Type
		want     Question // when rule is ""
		wantRule string   // the rule it breaks; "" for none
	}{
		{"a multiple_choice question, trimmed", mc([]string{" Paris ", "Rome", "Berlin", "New York"}, "Rome"), AllTypes,
			mc(four, "Rome"), ""},
		{"an answer that differs in case and spaces", mc(four, " new  YORK "), AllTypes, mc(four, "New York"), ""},
		{"a true_false question gets its two options", Question{Type: TrueFalse, Difficulty: "medium", Text: " Cells have walls. ", CorrectAnswer: "true"}, AllTypes,
			Question{Type: TrueFalse, Difficulty: "medium", Text: "Cells have walls.", Options: []string{"True", "False"}, CorrectAnswer: "True"}, ""},
		{"a true_false answer in capitals", Question{Type: TrueFalse, Difficulty: "hard", Text: "Cells have walls.", Options: []string{"Yes", "No"}, CorrectAnswer: "FALSE"}, AllTypes,
			Question{Type: TrueFalse, Difficulty: "hard", Text: "Cells have walls.", Options: []string{"True", "False"}, CorrectAnswer: "False"}, ""},
		{"a short_answer question loses its options", Question{Type: ShortAnswer, Difficulty: "hard", Text: "Why do cells divide?", Options: []string{"a"}, CorrectAnswer: " To grow. "}, AllTypes,
			Question{Type: ShortAnswer, Difficulty: "hard", Text: "Why do cells divide?", Options: []string{}, CorrectAnswer: "To grow."}, ""},
		{"no difficulty is medium", Question{Type: ShortAnswer, Text: "Why do cells divide?", CorrectAnswer: "To grow"}, AllTypes,
			Question{Type: ShortAnswer, Difficulty: "medium", Text: "Why do cells divide?", Options: []string{}, CorrectAnswer: "To grow"}, ""},
		{"a text of exactly 10 characters", Question{Type: TrueFalse, Difficulty: "easy", Text: "Cells eat.", CorrectAnswer: "True"}, AllTypes,
			Question{Type: TrueFalse, Difficulty: "easy", Text: "Cells eat.", Options: []string{"True", "False"}, CorrectAnswer: "True"}, ""},
		{"a text of 1000 characters, of 2 bytes each", Question{Type: TrueFalse, Difficulty: "easy", Text: strings.Repeat("é", 1000), CorrectAnswer: "True"}, AllTypes,
			Question{Type: TrueFalse, Difficulty: "easy", Text: strings.Repeat("é", 1000), Options: []string{"True", "False"}, CorrectAnswer: "True"}, ""},

		{"a type not allowed", mc(four, "Rome"), []Type{TrueFalse, ShortAnswer}, Question{}, "type"},
		{"an unknown type", Question{Type: "essay", Difficulty: "easy", Text: "Why do cells divide?", CorrectAnswer: "To grow"}, AllTypes, Question{}, "type"},
		{"an unknown difficulty", Question{Type: ShortAnswer, Difficulty: "extreme", Text: "Why do cells divide?", CorrectAnswer: "To grow"}, AllTypes, Question{}, "difficulty"},
		{"a text of 9 characters", Question{Type: TrueFalse, Difficulty: "easy", Text: "Cells ok.", CorrectAnswer: "True"}, AllTypes, Question{}, "text_length"},
		{"a text of 1001 characters", Question{Type: TrueFalse, Difficulty: "easy", Text: strings.Repeat("é", 1001), CorrectAnswer: "True"}, AllTypes, Question{}, "text_length"},
		{"an explanation of 1001 characters", Question{Type: TrueFalse, Difficulty: "easy", Text: "Cells have walls.", CorrectAnswer: "True", Explanation: strings.Repeat("x", 1001)}, AllTypes, Question{}, "explanation_length"},
		{"three options", mc([]string{"Paris", "Rome", "Berlin"}, "Paris"), AllTypes, Question{}, "mc_option_count"},
		{"five options", mc([]string{"Paris", "Rome", "Berlin", "Oslo", "Bern"}, "Paris"), AllTypes, Question{}, "mc_option_count"},
		{"an empty option", mc([]string{"Paris", " ", "Berlin", "Oslo"}, "Paris"), AllTypes, Question{}, "mc_option_length"},
		{"an option of 301 characters", mc([]string{"Paris", strings.Repeat("x", 301), "Berlin", "Oslo"}, "Paris"), AllTypes, Question{}, "mc_option_length"},
		{"the same option twice", mc([]string{"Paris", "Rome", "PA RIS", "Oslo"}, "Rome"), AllTypes, Question{}, "mc_option_duplicate"},
		{"an answer that is no option", mc(four, "Lyon"), AllTypes, Question{}, "mc_answer"},
		{"an answer that is the option's letter", mc(four, "B"), AllTypes, Question{}, "mc_answer"},
		{"a true_false answer that is neither", Question{Type: TrueFalse, Difficulty: "easy", Text: "Cells have walls.", CorrectAnswer: "yes"}, AllTypes, Question{}, "tf_answer"},
		{"a short_answer without an answer", Question{Type: ShortAnswer, Difficulty: "easy", Text: "Why do cells divide?", CorrectAnswer: "  "}, AllTypes, Question{}, "sa_answer_length"},
		{"a short_answer whose answer is too long", Question{Type: ShortAnswer, Difficulty: "easy", Text: "Why do cells divide?", CorrectAnswer: strings.Repeat("x", 201)}, AllTypes, Question{}, "sa_answer_length"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := Normalize(tt.in, tt.allowed)
			if tt.wantRule != "" {
				var bad *InvalidError
				if !errors.As(err, &bad) || bad.Rule != tt.wantRule || bad.Message == "" {
					t.Errorf("err = %#v, want the rule %q", err, tt.wantRule)
				}
				return
			}
			if err != nil || !reflect.DeepEqual(got, tt.want) {
				t.Errorf("Normalize = %#v, %v\nwant %#v", got, err, tt.want)
			}
		})
	}
}

// The messages an edit gets: what the client reads in a 400. The two rules
// about the options of a multiple_choice question share the spec's message.
func TestNormalizeMessages(t *testing.T) {
	const fourDifferent = "A multiple-choice question needs exactly 4 different options"
	for _, tt := range []struct {
		message string
		q       Question
	}{
		{"Question text must be 10 to 1000 characters", Question{Type: ShortAnswer, Text: "Why?", CorrectAnswer: "x"}},
		{fourDifferent, Question{Type: MultipleChoice, Text: "Which one is it?", Options: []string{"A", "B", "C"}, CorrectAnswer: "A"}},
		{fourDifferent, Question{Type: MultipleChoice, Text: "Which one is it?", Options: []string{"A", "B", "C", " a "}, CorrectAnswer: "A"}},
		{"The correct answer must be one of the options", Question{Type: MultipleChoice, Text: "Which one is it?", Options: []string{"A", "B", "C", "D"}, CorrectAnswer: "E"}},
		{"The correct answer of a true_false question must be True or False", Question{Type: TrueFalse, Text: "Cells have walls.", CorrectAnswer: "maybe"}},
		{"The correct answer must be 1 to 200 characters", Question{Type: ShortAnswer, Text: "Why do cells divide?"}},
		{"Type must be one of: multiple_choice, true_false, short_answer", Question{Type: "essay", Text: "Why do cells divide?"}},
	} {
		if _, err := Normalize(tt.q, AllTypes); err == nil || err.Error() != tt.message {
			t.Errorf("err = %v, want %q", err, tt.message)
		}
	}
}

// accept keeps what can be saved, in order, at most limit; it drops by rule
// name the questions that break a rule, ask for another difficulty, repeat
// one of the workbench or one of the batch.
func TestAccept(t *testing.T) {
	q := func(text, difficulty string) Question {
		return Question{Type: ShortAnswer, Difficulty: difficulty, Text: text, CorrectAnswer: "The nucleus"}
	}
	written := []Question{
		q("What holds the DNA of a cell?", "hard"),
		q("Why?", "hard"),                             // too short
		q("Where is the DNA stored?", "easy"),         // another difficulty
		q("What makes the energy of a cell?", "hard"), // exists already, in other words
		q("what holds the dna of a cell", "hard"),     // the first one again
		{Type: TrueFalse, Difficulty: "hard", Text: "Cells have walls.", CorrectAnswer: "True"}, // a type not asked for
		q("What does a ribosome make?", "hard"),
		q("What does a lysosome do?", "hard"), // over the limit
	}
	seen := map[string]string{dedupKey("What makes the ENERGY of a cell"): "already_exists"}
	dropped := map[string]int{}
	p := plan{count: 2, types: []Type{ShortAnswer}, difficulty: "hard"}

	kept := accept(written, p, seen, 2, dropped)
	var texts []string
	for _, k := range kept {
		texts = append(texts, k.Text)
	}
	if want := []string{"What holds the DNA of a cell?", "What does a ribosome make?"}; !reflect.DeepEqual(texts, want) {
		t.Errorf("kept %q, want %q", texts, want)
	}
	want := map[string]int{"text_length": 1, "difficulty_not_asked": 1, "already_exists": 1, "duplicate": 1, "type": 1, "over_count": 1}
	if !reflect.DeepEqual(dropped, want) {
		t.Errorf("dropped %v, want %v", dropped, want)
	}
	// The ones it kept are in seen now: a later batch drops their repeats.
	if seen[dedupKey("What does a ribosome make?")] != "duplicate" {
		t.Errorf("seen %v lacks a question it kept", seen)
	}
}

// A repeat is the same text without case, spaces and punctuation.
func TestDedupKey(t *testing.T) {
	same := [][2]string{
		{"What is DNA?", "what is dna"},
		{"What is  D.N.A.?", "WhatisDNA"},
		{"Was ist DNS?", "was ist dns!"},
		{"¿Qué es el ADN?", "que es el adn"},
	}
	for _, pair := range same[:3] {
		if dedupKey(pair[0]) != dedupKey(pair[1]) {
			t.Errorf("%q and %q: %q, %q; want the same key", pair[0], pair[1], dedupKey(pair[0]), dedupKey(pair[1]))
		}
	}
	// An accent is no punctuation: these two are different questions.
	if dedupKey(same[3][0]) == dedupKey(same[3][1]) {
		t.Errorf("%q and %q got the same key", same[3][0], same[3][1])
	}
	if dedupKey("2+2 is 4") == dedupKey("22 is 4") {
		t.Error("a symbol was dropped like punctuation")
	}
}

// Azerbaijani's dotless ı is the same letter as i, in any case: "BAKI" and
// "Bakı" are one question, and so are "İLQAR", "İlqar" and "ılqar". Options
// that differ only so are the same option.
func TestDedupKeyFoldsTheDotlessI(t *testing.T) {
	for _, group := range [][]string{
		{"Bakı Azərbaycanın paytaxtıdır.", "BAKI AZƏRBAYCANIN PAYTAXTIDIR", "baki azərbaycanin paytaxtidir"},
		{"İlqar kimdir?", "İLQAR KİMDİR", "ILQAR KIMDIR", "ılqar kımdır", "ilqar kimdir"},
	} {
		for _, text := range group[1:] {
			if dedupKey(text) != dedupKey(group[0]) {
				t.Errorf("%q and %q: %q, %q; want the same key", text, group[0], dedupKey(text), dedupKey(group[0]))
			}
		}
	}
	// "İ" typed as I and a dot above of its own (U+0307) is the same letter.
	typedApart := "I" + string(rune(0x0307)) + "lqar kimdir?"
	if dedupKey(typedApart) != dedupKey("İlqar kimdir?") {
		t.Errorf("%q and %q: %q, %q; want the same key", typedApart, "İlqar kimdir?", dedupKey(typedApart), dedupKey("İlqar kimdir?"))
	}
	if dedupKey("Gül") == dedupKey("Gul") || dedupKey("Əli") == dedupKey("Eli") {
		t.Error("ü or ə was folded too: only ı and i are the same letter")
	}
	q := Question{Type: MultipleChoice, Difficulty: "easy", Text: "Azərbaycanın paytaxtı hansıdır?",
		Options: []string{"Bakı", "Gəncə", "BAKI", "Şəki"}, CorrectAnswer: "Bakı"}
	if _, err := Normalize(q, AllTypes); err == nil || err.(*InvalidError).Rule != "mc_option_duplicate" {
		t.Errorf("Normalize = %v, want the options Bakı and BAKI to be one", err)
	}
	q.Options[2], q.CorrectAnswer = "Sumqayıt", "BAKI"
	if got, err := Normalize(q, AllTypes); err != nil || got.CorrectAnswer != "Bakı" {
		t.Errorf("Normalize = %q, %v; want the answer BAKI to be the option Bakı", got.CorrectAnswer, err)
	}
}
