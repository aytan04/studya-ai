package quiz

import (
	"slices"
	"strings"
	"unicode"

	"golang.org/x/text/unicode/norm"

	"github.com/aytan04/studya/internal/question"
	"github.com/aytan04/studya/internal/response"
)

// Grading: pure functions, with no database, so the tests can try every
// case in a table.
//
// Short answers are compared as texts (normalize). The AI could grade them
// too, and accept an answer in other words, but each answer would cost a
// call of the free tier's small quota: so not yet.

// Question is a question of a quiz, as the quiz shows and grades it: a row
// of the quiz's questions, with its options read. Position is its place in
// the quiz, from 1.
type Question struct {
	ID            int64
	Position      int32
	Type          question.Type
	Difficulty    string
	Text          string
	Options       []string
	CorrectAnswer string
	Explanation   string
}

// Grade reports whether answer is right for q. A question that the user
// skipped (answered false) is wrong, whatever answer holds.
//
//   - multiple_choice: the answer is the correct option's text, as the
//     frontend sends it. Another option is wrong. An answer that is none of
//     the options is right when it differs from the correct one only in
//     case or spaces. (An answer that is exactly an option is that option,
//     even if it looks like the correct one: NFC makes "é" and "e" with an
//     accent mark one text, though they may be two options.)
//   - true_false: true, doğru, false or yanlış, in any case (see trueFalse),
//     that means the same as the correct answer. Anything else is wrong.
//   - short_answer: the same text as the correct answer, once both are
//     normalized (see normalize).
func Grade(q Question, answer string, answered bool) bool {
	if !answered {
		return false
	}
	switch q.Type {
	case question.MultipleChoice:
		a := strings.TrimSpace(answer)
		if a == "" {
			return false
		}
		if slices.Contains(q.Options, a) {
			return a == strings.TrimSpace(q.CorrectAnswer)
		}
		return squeeze(a) == squeeze(q.CorrectAnswer)
	case question.TrueFalse:
		v := trueFalse(answer)
		return v != "" && v == trueFalse(q.CorrectAnswer)
	case question.ShortAnswer:
		want := normalize(q.CorrectAnswer)
		if want == "" {
			// A correct answer of punctuation only, like "?", normalizes to
			// "", as an empty answer does: so it is compared as written.
			a := strings.TrimSpace(answer)
			return a != "" && a == strings.TrimSpace(q.CorrectAnswer)
		}
		return normalize(answer) == want
	}
	return false // a type that no question of the app has
}

// Graded is an attempt ready to save: its grade, and one answer for each
// question of the quiz, in the quiz's order.
type Graded struct {
	Score, Total, Percentage int32
	Answers                  []GradedAnswer
}

// GradedAnswer is the answer to one question, graded. Answer is "" for a
// question that was skipped (Answered false), which is wrong.
type GradedAnswer struct {
	Question          Question
	Answer            string
	Answered, Correct bool
}

// gradeAttempt grades the answers to the quiz's questions, which come in the
// quiz's order. It refuses a quiz with no questions left, an answer to a
// question that is not in the quiz, and two answers to one question: each a
// 400, in that order, and then nothing is saved. A question with no answer,
// or with an answer of only spaces, is skipped: a quiz may be handed in half
// done. The answers are kept without the spaces around them.
func gradeAttempt(questions []Question, answers []AnswerInput) (Graded, error) {
	if len(questions) == 0 {
		return Graded{}, response.BadRequest("This quiz has no questions")
	}
	inQuiz := make(map[int64]bool, len(questions))
	for _, q := range questions {
		inQuiz[q.ID] = true
	}
	for _, a := range answers {
		if !inQuiz[a.QuestionID] {
			return Graded{}, response.BadRequest("Answer for a question that is not in this quiz")
		}
	}
	given := make(map[int64]string, len(answers))
	for _, a := range answers {
		if _, twice := given[a.QuestionID]; twice {
			return Graded{}, response.BadRequest("Each question can be answered only once")
		}
		given[a.QuestionID] = strings.TrimSpace(a.Answer)
	}

	g := Graded{Total: int32(len(questions))} //nolint:gosec // G115: a quiz has at most 100 questions
	for _, q := range questions {
		answer := given[q.ID]
		answered := answer != ""
		correct := Grade(q, answer, answered)
		if correct {
			g.Score++
		}
		g.Answers = append(g.Answers, GradedAnswer{Question: q, Answer: answer, Answered: answered, Correct: correct})
	}
	g.Percentage = percentage(g.Score, g.Total)
	return g, nil
}

// percentage is score out of total in percent, rounded half up: 2 of 3 is
// 67, and 5 of 8 is 63. It counts in integers: (score*200 + total) /
// (total*2) is score*100/total + 1/2, cut down to a whole number. total is
// never 0 (gradeAttempt refuses an empty quiz).
func percentage(score, total int32) int32 {
	return (score*200 + total) / (total * 2)
}

// trueFalse reads a true_false answer: "True" for true or doğru, "False" for
// false or yanlış (Azerbaijani for true and false), in any case, and "" for
// anything else. The correct answer, which Normalize made "True" or "False",
// reads the same way.
func trueFalse(s string) string {
	switch normalize(s) {
	case "true", "doğru":
		return "True"
	case "false", "yanliş": // yanlış: normalize makes its ı an i
		return "False"
	}
	return ""
}

// normalize is a short answer as Grade compares it: fold, then without
// punctuation (unicode.IsPunct), with each run of spaces made one space, and
// trimmed. So "Bakı", "BAKI", " baki. " and "Baki" are all "baki".
//
// A punctuation mark between two digits becomes a space instead, so that a
// number keeps its parts: "3.14" is "3 14", not "314", and "3,14" is the
// same as "3.14". So "1,000" and "1000" differ, as "1 000" and "1000" do.
func normalize(s string) string {
	runes := []rune(fold(s))
	var b strings.Builder
	for i, r := range runes {
		if !unicode.IsPunct(r) {
			b.WriteRune(r)
			continue
		}
		if i > 0 && i < len(runes)-1 && unicode.IsDigit(runes[i-1]) && unicode.IsDigit(runes[i+1]) {
			b.WriteRune(' ')
		}
	}
	return strings.Join(strings.Fields(b.String()), " ")
}

// squeeze is s after fold, without any spaces: what a multiple-choice answer
// is compared by, so that one differing from the option only in case or
// spaces is right.
func squeeze(s string) string {
	return strings.Join(strings.Fields(fold(s)), "")
}

// dotAbove is U+0307, a dot above written as a character of its own.
const dotAbove rune = 0x0307

// fold is s in the form in which two answers are compared:
//
//  1. In Unicode NFC (norm.NFC): a letter typed as one character, or as a
//     letter and a mark ("ş" as "s" and a cedilla), is the same.
//  2. In lower case by the Azerbaijani rules (unicode.AzeriCase): "İ" is
//     "i" and "I" is "ı". Go's plain strings.ToLower would make "I" an "i".
//  3. With "ı" the same letter as "i": people often type "Baki" for "Bakı".
//  4. Without a dot above that is still there after step 1: JavaScript
//     lowers "İ" to "i" and that dot, which NFC cannot join into one letter.
func fold(s string) string {
	s = strings.ToLowerSpecial(unicode.AzeriCase, norm.NFC.String(s))
	return strings.Map(func(r rune) rune {
		switch r {
		case 'ı':
			return 'i'
		case dotAbove:
			return -1
		}
		return r
	}, s)
}
