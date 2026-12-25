package question

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

// The rules every question follows. Never trust the model: each question it
// writes goes through Normalize, as each question a user edits does.

// Type is the type of a question, as the questions table's CHECK lists them.
type Type string

const (
	MultipleChoice Type = "multiple_choice"
	TrueFalse      Type = "true_false"
	ShortAnswer    Type = "short_answer"
)

// AllTypes are the three types, in the order the API lists them.
var AllTypes = []Type{MultipleChoice, TrueFalse, ShortAnswer}

// The difficulties, as the questions table's CHECK lists them, and the one a
// question gets when its author gives none.
var difficulties = []string{"easy", "medium", "hard"}

const defaultDifficulty = "medium"

// Question is a question as its author writes it: the AI, or a user who
// edits one. Its JSON names are those of the AI's answer (see
// responseSchema).
type Question struct {
	Type          Type     `json:"type"`
	Difficulty    string   `json:"difficulty"`
	Text          string   `json:"text"`
	Options       []string `json:"options"`
	CorrectAnswer string   `json:"correctAnswer"`
	Explanation   string   `json:"explanation"`
}

// The sizes the rules allow, in characters. UpdateRequest's binding tags
// check these maximums too (a correctAnswer may be as long as an option).
const (
	minTextLength        = 10
	maxTextLength        = 1000
	maxExplanationLength = 1000
	choiceCount          = 4 // the options of a multiple_choice question
	maxOptionLength      = 300
	maxShortAnswerLength = 200
)

// trueFalseOptions are the options of every true_false question.
var trueFalseOptions = []string{"True", "False"}

// InvalidError is a question that breaks a rule. Rule names the rule, for the
// logs ("mc_answer"): a log never holds the question's text. Message says
// what is wrong, for the client, who gets it as a 400 for an edit.
type InvalidError struct {
	Rule    string
	Message string
}

func (e *InvalidError) Error() string { return e.Message }

func invalid(rule, message string) error {
	return &InvalidError{Rule: rule, Message: message}
}

// Normalize checks q against the rules, and returns it the way it is saved:
// every string trimmed, and a missing difficulty "medium". allowedTypes are
// the types q may have: those a generation asked for, or AllTypes for an
// edit. The error is an *InvalidError.
//
//   - text: 10 to 1000 characters; explanation: at most 1000.
//   - multiple_choice: exactly 4 options of 1 to 300 characters, all
//     different (case and spaces do not count). The correct answer is one of
//     them: one that differs only in case or spaces becomes that option's
//     own text.
//   - true_false: the options are ["True", "False"], and the correct answer
//     is "True" or "False", given in any case.
//   - short_answer: no options, and a correct answer of 1 to 200 characters.
func Normalize(q Question, allowedTypes []Type) (Question, error) {
	q.Type = Type(strings.TrimSpace(string(q.Type)))
	q.Difficulty = strings.TrimSpace(q.Difficulty)
	q.Text = strings.TrimSpace(q.Text)
	q.CorrectAnswer = strings.TrimSpace(q.CorrectAnswer)
	q.Explanation = strings.TrimSpace(q.Explanation)

	if !slices.Contains(allowedTypes, q.Type) {
		return Question{}, invalid("type", "Type must be one of: "+typeList(allowedTypes))
	}
	if q.Difficulty == "" {
		q.Difficulty = defaultDifficulty
	}
	if !slices.Contains(difficulties, q.Difficulty) {
		return Question{}, invalid("difficulty", "Difficulty must be one of: "+strings.Join(difficulties, ", "))
	}
	if n := length(q.Text); n < minTextLength || n > maxTextLength {
		return Question{}, invalid("text_length", fmt.Sprintf("Question text must be %d to %d characters", minTextLength, maxTextLength))
	}
	if length(q.Explanation) > maxExplanationLength {
		return Question{}, invalid("explanation_length", fmt.Sprintf("Explanation must be at most %d characters", maxExplanationLength))
	}

	switch q.Type {
	case MultipleChoice:
		return normalizeChoices(q)
	case TrueFalse:
		switch strings.ToLower(q.CorrectAnswer) {
		case "true":
			q.CorrectAnswer = "True"
		case "false":
			q.CorrectAnswer = "False"
		default:
			return Question{}, invalid("tf_answer", "The correct answer of a true_false question must be True or False")
		}
		q.Options = slices.Clone(trueFalseOptions)
	case ShortAnswer:
		if n := length(q.CorrectAnswer); n < 1 || n > maxShortAnswerLength {
			return Question{}, invalid("sa_answer_length", fmt.Sprintf("The correct answer must be 1 to %d characters", maxShortAnswerLength))
		}
		q.Options = []string{}
	}
	return q, nil
}

// normalizeChoices checks the options and the answer of a multiple_choice
// question.
func normalizeChoices(q Question) (Question, error) {
	// One message for both rules about the options: they say the same thing.
	fourDifferent := fmt.Sprintf("A multiple-choice question needs exactly %d different options", choiceCount)
	if len(q.Options) != choiceCount {
		return Question{}, invalid("mc_option_count", fourDifferent)
	}
	options := make([]string, 0, choiceCount)
	for _, o := range q.Options {
		o = strings.TrimSpace(o)
		if n := length(o); n < 1 || n > maxOptionLength {
			return Question{}, invalid("mc_option_length", fmt.Sprintf("Each option must be 1 to %d characters", maxOptionLength))
		}
		if slices.ContainsFunc(options, func(c string) bool { return loose(c) == loose(o) }) {
			return Question{}, invalid("mc_option_duplicate", fourDifferent)
		}
		options = append(options, o)
	}
	q.Options = options
	if slices.Contains(options, q.CorrectAnswer) {
		return q, nil
	}
	i := slices.IndexFunc(options, func(o string) bool { return loose(o) == loose(q.CorrectAnswer) })
	if i < 0 {
		return Question{}, invalid("mc_answer", "The correct answer must be one of the options")
	}
	q.CorrectAnswer = options[i]
	return q, nil
}

// accept goes through the questions that one answer of the AI holds, and
// returns those that can be saved, normalized, in the AI's order: those that
// follow the rules for p, that repeat no question in seen, at most limit of
// them. seen maps the dedupKey of each question met so far to why a question
// that repeats it is dropped: "already_exists" for the workbench's own, and
// "duplicate" for the new ones, which accept adds. The questions dropped are
// counted in dropped, by rule name.
func accept(written []Question, p plan, seen map[string]string, limit int, dropped map[string]int) []Question {
	var kept []Question
	for _, q := range written {
		if len(kept) == limit {
			dropped["over_count"]++
			continue
		}
		n, err := Normalize(q, p.types)
		var bad *InvalidError
		switch {
		case errors.As(err, &bad):
			dropped[bad.Rule]++
			continue
		case p.difficulty != mixed && n.Difficulty != p.difficulty:
			dropped["difficulty_not_asked"]++
			continue
		}
		key := dedupKey(n.Text)
		if why, ok := seen[key]; ok {
			dropped[why]++
			continue
		}
		seen[key] = "duplicate"
		kept = append(kept, n)
	}
	return kept
}

// dedupKey is what two questions are compared by to find a repeat: the text
// in lower case (see fold), without spaces and punctuation, so that "What is
// DNA?" and "what is DNA" are the same question, and so are "BAKI" and
// "Bakı".
func dedupKey(text string) string {
	var b strings.Builder
	for _, r := range fold(text) {
		if !unicode.IsSpace(r) && !unicode.IsPunct(r) {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// loose is s in lower case (see fold), without its spaces: what an option is
// compared by.
func loose(s string) string {
	return strings.Join(strings.Fields(fold(s)), "")
}

// fold is s in lower case, with the dotless ı of Azerbaijani and Turkish the
// same as i. Go lowers both "I" and "İ" to "i", but leaves "ı" as it is:
// without fold, "BAKI" and "Bakı" would differ. A dot above that is written
// as a character of its own (U+0307: "İ" typed as I and a dot) is left out,
// so that İ is i however it was typed.
func fold(s string) string {
	return strings.Map(func(r rune) rune {
		switch r {
		case 'ı':
			return 'i'
		case '\u0307':
			return -1
		}
		return r
	}, strings.ToLower(s))
}

// length is the number of characters in s, not of bytes: "é" counts once.
func length(s string) int {
	return utf8.RuneCountInString(s)
}

// typeList names the types for a message: "multiple_choice, true_false".
func typeList(types []Type) string {
	names := make([]string, 0, len(types))
	for _, t := range types {
		names = append(names, string(t))
	}
	return strings.Join(names, ", ")
}
