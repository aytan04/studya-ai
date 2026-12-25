package pdfexport

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ledongthuc/pdf"
)

// The day of every test export.
var testDate = time.Date(2026, 12, 25, 21, 30, 0, 0, time.UTC)

// testSet is a workbench of three questions, one of each type, in
// Azerbaijani.
func testSet(answers Answers) QuestionSet {
	return QuestionSet{
		Workbench: "Biologiya: Hüceyrə",
		Workspace: "Əli və İlqarın sinfi",
		Date:      testDate,
		Total:     3,
		Answers:   answers,
		Questions: []Question{
			{Type: MultipleChoice, Difficulty: "medium", Text: "Hüceyrə necə bölünür?",
				Options: []string{"Mitoz", "Meyoz", "Osmos", "Diffuziya"}, CorrectAnswer: "Meyoz",
				Explanation: "Kitabın ikinci fəsli belə deyir."},
			{Type: TrueFalse, Difficulty: "easy", Text: "Bitki hüceyrəsinin divarı var.",
				Options: []string{"True", "False"}, CorrectAnswer: "True", Explanation: "Divar bitkiləri qoruyur."},
			{Type: ShortAnswer, Difficulty: "hard", Text: "DNT hüceyrənin harasındadır?",
				Options: []string{}, CorrectAnswer: "Nüvədə", Explanation: ""},
		},
	}
}

// export makes the PDF of set, and fails the test on an error.
func export(t *testing.T, set QuestionSet) []byte {
	t.Helper()
	b, err := Questions(context.Background(), set)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.HasPrefix(b, []byte("%PDF-")) {
		t.Fatalf("not a PDF: %q", b[:min(len(b), 20)])
	}
	return b
}

// pages reads the PDF back, the way a PDF reader does, and returns the text
// of each page. Each line that the PDF prints comes back on a line of its
// own, with empty lines between them.
func pages(t *testing.T, b []byte) []string {
	t.Helper()
	r, err := pdf.NewReader(bytes.NewReader(b), int64(len(b)))
	if err != nil {
		t.Fatal(err)
	}
	list := make([]string, 0, r.NumPage())
	for i := 1; i <= r.NumPage(); i++ {
		text, err := r.Page(i).GetPlainText(nil)
		if err != nil {
			t.Fatalf("page %d: %v", i, err)
		}
		list = append(list, text)
	}
	return list
}

// lines are the lines of a page's text, without the empty ones.
func lines(page string) []string {
	var list []string
	for line := range strings.SplitSeq(page, "\n") {
		if line != "" {
			list = append(list, line)
		}
	}
	return list
}

// wantLines fails the test unless page holds each of want as a whole line,
// in this order.
func wantLines(t *testing.T, label, page string, want ...string) {
	t.Helper()
	got := lines(page)
	i := 0
	for _, line := range got {
		if i < len(want) && line == want[i] {
			i++
		}
	}
	if i < len(want) {
		t.Errorf("%s: no line %q (in this order) among\n%q", label, want[i], got)
	}
}

// wantNot fails the test if page holds any of these texts.
func wantNot(t *testing.T, label, page string, texts ...string) {
	t.Helper()
	for _, s := range texts {
		if strings.Contains(page, s) {
			t.Errorf("%s holds %q, and must not:\n%q", label, s, lines(page))
		}
	}
}

// By default, and with "end": the header, the questions, and the answer key
// on a page of its own. Every Azerbaijani letter comes back as it went in.
func TestQuestionsWithTheAnswersAtTheEnd(t *testing.T) {
	for _, answers := range []Answers{AnswersEnd, ""} {
		t.Run(fmt.Sprintf("answers %q", answers), func(t *testing.T) {
			p := pages(t, export(t, testSet(answers)))
			if len(p) != 2 {
				t.Fatalf("%d pages, want 2: the questions, then the answer key", len(p))
			}
			wantLines(t, "page 1", p[0],
				"Biologiya: Hüceyrə",
				"Workspace: Əli və İlqarın sinfi",
				"Questions: 3",
				"Date: 2026-12-25",
				"1.", "Hüceyrə necə bölünür?", "Multiple choice · medium",
				"A)", "Mitoz", "B)", "Meyoz", "C)", "Osmos", "D)", "Diffuziya",
				"2.", "Bitki hüceyrəsinin divarı var.", "True or false · easy", "True / False",
				"3.", "DNT hüceyrənin harasındadır?", "Short answer · hard", "Answer: ________________",
				"studya · Page 1 of 2")
			wantNot(t, "page 1", p[0], "Answer key", "Correct answer", "Kitabın", "Nüvədə", "This workbench has")
			wantLines(t, "page 2", p[1],
				"Answer key",
				"1.", "B) Meyoz", "Kitabın ikinci fəsli belə deyir.",
				"2.", "True", "Divar bitkiləri qoruyur.",
				"3.", "Nüvədə",
				"studya · Page 2 of 2")
			wantNot(t, "page 2", p[1], "Hüceyrə necə", "Mitoz")
		})
	}
}

// With "inline", the answer and its explanation come right under each
// question, and there is no answer key. A short-answer question gets no line
// to write on: its answer is right there.
func TestQuestionsWithTheAnswersInline(t *testing.T) {
	p := pages(t, export(t, testSet(AnswersInline)))
	if len(p) != 1 {
		t.Fatalf("%d pages, want 1", len(p))
	}
	wantLines(t, "the page", p[0],
		"1.", "Hüceyrə necə bölünür?", "D)", "Diffuziya",
		"Correct answer: B) Meyoz", "Explanation: Kitabın ikinci fəsli belə deyir.",
		"2.", "True / False", "Correct answer: True", "Explanation: Divar bitkiləri qoruyur.",
		"3.", "DNT hüceyrənin harasındadır?", "Correct answer: Nüvədə",
		"studya · Page 1 of 1")
	wantNot(t, "the page", p[0], "Answer key", "________")
	if n := strings.Count(p[0], "Explanation:"); n != 2 {
		t.Errorf("%d explanations, want 2: the short-answer question has none", n)
	}
}

// With "none", no answer and no explanation is anywhere.
func TestQuestionsWithoutAnswers(t *testing.T) {
	p := pages(t, export(t, testSet(AnswersNone)))
	if len(p) != 1 {
		t.Fatalf("%d pages, want 1", len(p))
	}
	wantLines(t, "the page", p[0], "1.", "D)", "Diffuziya", "2.", "True / False", "3.", "Answer: ________________", "studya · Page 1 of 1")
	wantNot(t, "the page", p[0], "Answer key", "Correct answer", "Kitabın", "Divar", "Nüvədə")
}

// Azerbaijani words come back from the PDF letter for letter, wherever they
// are: the title, a question, its options, its answer, its explanation.
func TestQuestionsKeepAzerbaijaniWords(t *testing.T) {
	set := QuestionSet{Workbench: "Əlaqə və Gəncə", Workspace: "İstiqlal məktəbi", Date: testDate, Total: 2, Answers: AnswersInline,
		Questions: []Question{
			{Type: MultipleChoice, Difficulty: "easy", Text: "Gəncə hansı şəhərdir?",
				Options: []string{"Əlaqə", "Gəncə", "ağac", "şəhər"}, CorrectAnswer: "şəhər",
				Explanation: "İstiqlal küçəsində ağac çoxdur."},
			{Type: ShortAnswer, Difficulty: "medium", Text: "Əlaqə sözü nə deməkdir?", CorrectAnswer: "İstiqlal"},
		}}
	p := pages(t, export(t, set))
	if len(p) != 1 {
		t.Fatalf("%d pages, want 1", len(p))
	}
	wantLines(t, "the page", p[0],
		"Əlaqə və Gəncə", "Workspace: İstiqlal məktəbi",
		"1.", "Gəncə hansı şəhərdir?", "A)", "Əlaqə", "B)", "Gəncə", "C)", "ağac", "D)", "şəhər",
		"Correct answer: D) şəhər", "Explanation: İstiqlal küçəsində ağac çoxdur.",
		"2.", "Əlaqə sözü nə deməkdir?", "Correct answer: İstiqlal")
	for _, word := range []string{"Əlaqə", "Gəncə", "ağac", "şəhər", "İstiqlal"} {
		if !strings.Contains(p[0], word) {
			t.Errorf("the PDF lacks %q", word)
		}
	}
}

// An emoji, or any character above U+FFFF, would make fpdf panic: it prints
// as "?", in every text of the PDF. Control characters are left out.
func TestQuestionsPrintAnEmojiAsAQuestionMark(t *testing.T) {
	set := testSet(AnswersInline)
	set.Workbench = "Kimya 🧪"
	set.Workspace = "Sinif 👩"
	set.Questions[0].Text = "Hansı 😀 düzdür?\tBir\x00 seçin."
	set.Questions[0].Options = []string{"𝑥 = 2", "Meyoz", "Osmos", "Diffuziya"}
	set.Questions[0].CorrectAnswer = "𝑥 = 2"
	set.Questions[0].Explanation = "Çünki 👍."
	p := pages(t, export(t, set))
	wantLines(t, "the page", p[0], "Kimya ?", "Workspace: Sinif ?", "Hansı ? düzdür?    Bir seçin.",
		"A)", "? = 2", "Correct answer: A) ? = 2", "Explanation: Çünki ?.")
}

// A workbench with more questions than the PDF holds: the first page says
// so. With all of them in it, it says nothing.
func TestQuestionsSayWhenTheyAreOnlyTheFirstOnes(t *testing.T) {
	set := testSet(AnswersNone)
	set.Total = 612
	p := pages(t, export(t, set))
	wantLines(t, "page 1", p[0], "Questions: 3", "Date: 2026-12-25", "This workbench has 612 questions. This file holds only the first 3.", "1.")
}

// longSet has n questions of many lengths. Each text and option holds the
// question's number, so a test can find on which page it is.
func longSet(n int) QuestionSet {
	set := QuestionSet{Workbench: "Uzun", Workspace: "Sinif", Date: testDate, Total: n, Answers: AnswersInline}
	for i := 1; i <= n; i++ {
		text := fmt.Sprintf("Sual-%d: ", i) + strings.Repeat("hüceyrənin quruluşu və funksiyası ", (i*7)%23)
		set.Questions = append(set.Questions, Question{Type: MultipleChoice, Difficulty: "medium", Text: text,
			Options:       []string{fmt.Sprintf("A-%d", i), fmt.Sprintf("B-%d", i), fmt.Sprintf("C-%d", i), fmt.Sprintf("D-%d", i)},
			CorrectAnswer: fmt.Sprintf("B-%d", i), Explanation: fmt.Sprintf("İzah-%d: ", i) + strings.Repeat("çünki belədir ", (i*5)%17)})
	}
	return set
}

// pageOf returns the number of the first page that holds s as a line, from 1;
// 0 if none does.
func pageOf(p []string, s string) int {
	for i, page := range p {
		if slices.Contains(lines(page), s) {
			return i + 1
		}
	}
	return 0
}

// A question that does not fit on the rest of a page starts on the next one:
// its text, its options and its answer are always on one page.
func TestQuestionsKeepEachQuestionOnOnePage(t *testing.T) {
	set := longSet(60)
	p := pages(t, export(t, set))
	if len(p) < 5 {
		t.Fatalf("%d pages, want many", len(p))
	}
	for i := 1; i <= len(set.Questions); i++ {
		first := pageOf(p, fmt.Sprintf("%d.", i))
		for _, part := range []string{fmt.Sprintf("A-%d", i), fmt.Sprintf("D-%d", i), fmt.Sprintf("Correct answer: B) B-%d", i)} {
			if got := pageOf(p, part); got != first {
				t.Errorf("question %d starts on page %d, but %q is on page %d", i, first, part, got)
			}
		}
	}
	for i, page := range p {
		wantLines(t, fmt.Sprintf("page %d", i+1), page, fmt.Sprintf("studya · Page %d of %d", i+1, len(p)))
	}
}

// A question longer than a whole page cannot be kept on one: it starts right
// under the header, and goes on over the next pages.
func TestQuestionsSplitAQuestionLongerThanAPage(t *testing.T) {
	set := testSet(AnswersNone)
	var text []string
	for i := 1; i <= 70; i++ {
		text = append(text, fmt.Sprintf("Sətir %d", i))
	}
	set.Questions = []Question{{Type: ShortAnswer, Difficulty: "easy", Text: strings.Join(text, "\n"), CorrectAnswer: "Bəli"}}
	p := pages(t, export(t, set))
	if len(p) != 2 {
		t.Fatalf("%d pages, want 2", len(p))
	}
	if pageOf(p, "Sətir 1") != 1 || pageOf(p, "Sətir 70") != 2 || pageOf(p, "Answer: ________________") != 2 {
		t.Errorf("Sətir 1 on page %d, Sətir 70 on page %d, the answer line on page %d; want 1, 2, 2",
			pageOf(p, "Sətir 1"), pageOf(p, "Sətir 70"), pageOf(p, "Answer: ________________"))
	}
	// The question's number goes in front of its first line only.
	numbers := 0
	for _, page := range p {
		for _, line := range lines(page) {
			if line == "1." {
				numbers++
			}
		}
	}
	if numbers != 1 {
		t.Errorf("the number 1. is printed %d times, want once", numbers)
	}
}

// endsAfter is a context whose Err is nil for its first n calls, and
// context.Canceled from then on: it ends while the PDF is being made.
type endsAfter struct {
	context.Context
	n int
}

func (c *endsAfter) Err() error {
	if c.n > 0 {
		c.n--
		return nil
	}
	return context.Canceled
}

// The context is checked between the questions, not only at the end: one
// that ends in the middle stops the PDF there.
func TestQuestionsStopInTheMiddle(t *testing.T) {
	b, err := Questions(&endsAfter{Context: context.Background(), n: 3}, longSet(10))
	if !errors.Is(err, context.Canceled) || b != nil {
		t.Errorf("Questions = %d bytes, %v; want nothing and context.Canceled", len(b), err)
	}
}

// place keeps a block on the page when it fits, and starts a new page for it
// when it does not; a block taller than a page starts where it is.
func TestPlace(t *testing.T) {
	ten := 10 * textStyle.lineHeight() // the height of a block of 10 lines
	tests := []struct {
		name     string
		y        float64 // where the block is placed
		lines    int
		wantPage int     // the page it ends on
		wantY    float64 // where it ends, with the 5 mm after it; 0: not checked
	}{
		{"it fits", 100, 10, 1, 100 + ten + 5},
		{"it fits with 0.1 mm to spare", bottom - ten - 0.1, 10, 1, bottom - 0.1 + 5},
		{"0.1 mm too low", bottom - ten + 0.1, 10, 2, margin + ten + 5},
		// 60 lines are taller than a page: from 100 on they end on page 2.
		// Moved to a new page first, they would end on page 3.
		{"taller than a page", 100, 60, 2, 0},
		// 52 lines (272 mm) are taller than a page's text (267 mm), though not
		// than the paper: the same.
		{"taller than a page's text", 100, 52, 2, 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			d := newDocument(QuestionSet{})
			d.pdf.SetY(tt.y)
			d.place([]piece{d.text(textStyle, margin, columnWidth, strings.Repeat("sətir\n", tt.lines)).after(5)})
			if got := d.pdf.PageNo(); got != tt.wantPage {
				t.Errorf("the block ends on page %d, want %d", got, tt.wantPage)
			}
			if got := d.pdf.GetY(); tt.wantY != 0 && math.Abs(got-tt.wantY) > 0.01 {
				t.Errorf("y after the block = %.2f, want %.2f", got, tt.wantY)
			}
		})
	}
}

// A context that has ended stops the PDF: no file, and the context's error.
func TestQuestionsStopWhenTheContextEnds(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	b, err := Questions(ctx, longSet(10))
	if !errors.Is(err, context.Canceled) || b != nil {
		t.Errorf("Questions = %d bytes, %v; want nothing and context.Canceled", len(b), err)
	}
	ctx, cancel = context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancel()
	if _, err := Questions(ctx, longSet(10)); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("past the deadline: err = %v, want context.DeadlineExceeded", err)
	}
}

// A panic of fpdf comes back as a *PanicError, with its stack, and does not
// reach the caller as a panic. A font cut short makes fpdf read past its end.
func TestQuestionsRecoverAPanicOfFpdf(t *testing.T) {
	saved := regularFont
	t.Cleanup(func() { regularFont = saved })
	regularFont = bytes.Clone(regularFont[:2000]) // a copy: a slice of the font could still be read past its length

	b, err := Questions(context.Background(), testSet(AnswersEnd))
	var p *PanicError
	if !errors.As(err, &p) || b != nil {
		t.Fatalf("Questions = %d bytes, %v; want a *PanicError", len(b), err)
	}
	if p.Value == nil || !bytes.Contains(p.Stack, []byte("pdfexport")) || !strings.HasPrefix(p.Error(), "pdfexport: fpdf panicked: ") {
		t.Errorf("PanicError = %+v (%s), want the panic's value and stack", p.Value, p.Error())
	}
}

// 500 long questions, the most one export holds, make a PDF in well under
// the export's 30 seconds.
func TestQuestionsOf500LongQuestions(t *testing.T) {
	if testing.Short() {
		t.Skip("slow")
	}
	set := QuestionSet{Workbench: "Hamısı", Workspace: "Sinif", Date: testDate, Total: 500}
	long := strings.Repeat("Hüceyrə canlıların ən kiçik quruluş vahididir. ", 21) // some 1000 characters
	for range 500 {
		set.Questions = append(set.Questions, Question{Type: MultipleChoice, Difficulty: "hard", Text: long,
			Options:       []string{"Mitoz", "Meyoz", "Osmos", "Diffuziya"},
			CorrectAnswer: "Mitoz", Explanation: long})
	}
	start := time.Now()
	b := export(t, set)
	if took := time.Since(start); took > 10*time.Second {
		t.Errorf("took %v, want well under 30s", took)
	}
	t.Logf("500 long questions: %d KB in %v", len(b)/1024, time.Since(start).Round(time.Millisecond))
}

// The options are A to Z, and the ones after Z get their number.
func TestLetter(t *testing.T) {
	for i, want := range map[int]string{0: "A", 1: "B", 25: "Z", 26: "27", 99: "100"} {
		if got := letter(i); got != want {
			t.Errorf("letter(%d) = %q, want %q", i, got, want)
		}
	}
}
