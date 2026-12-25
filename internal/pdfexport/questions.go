package pdfexport

import (
	"bytes"
	"context"
	"fmt"
	"runtime/debug"
	"slices"
	"time"

	"codeberg.org/go-pdf/fpdf"
)

// Answers says where the PDF of a set of questions shows the correct answers.
type Answers string

const (
	// AnswersEnd: the questions first, then an "Answer key" that starts on a
	// page of its own. For printing a test.
	AnswersEnd Answers = "end"
	// AnswersInline: each answer and its explanation right under its
	// question. For studying.
	AnswersInline Answers = "inline"
	// AnswersNone: no answers at all.
	AnswersNone Answers = "none"
)

// The question types, as the questions table names them.
const (
	MultipleChoice = "multiple_choice"
	TrueFalse      = "true_false"
	ShortAnswer    = "short_answer"
)

// Question is one question of the PDF.
type Question struct {
	Type          string // MultipleChoice, TrueFalse or ShortAnswer
	Difficulty    string // easy, medium or hard
	Text          string
	Options       []string // the choices of a multiple-choice question; the other types print their own
	CorrectAnswer string   // one of the options, "True" or "False", or a short answer
	Explanation   string   // why the answer is right; "": none
}

// QuestionSet is what one PDF holds: the questions of a workbench, in order,
// and what its first page says about them.
type QuestionSet struct {
	Workbench string    // the workbench's name: the title
	Workspace string    // the name of the workbench's workspace
	Date      time.Time // the day of the export, printed as YYYY-MM-DD
	Questions []Question
	// Total is how many questions the workbench has in all. When it is more
	// than the PDF holds, the first page says that it holds only the first
	// ones.
	Total   int
	Answers Answers // where the answers go; "" is AnswersEnd
}

// PanicError is a panic of fpdf while it made a PDF. Questions recovers it
// and returns it as this error, so that one text that fpdf cannot handle
// cannot stop the server. The caller logs it, and answers 500.
type PanicError struct {
	Value any    // what was passed to panic
	Stack []byte // where the panic happened
}

func (e *PanicError) Error() string {
	return fmt.Sprintf("pdfexport: fpdf panicked: %v", e.Value)
}

// Questions makes the PDF of set, in memory, and returns its bytes: a first
// page with the workbench's name, its workspace, the number of questions and
// the date; then each question with its number, its type and difficulty, and
// its options; the answers where set.Answers says; and on every page the
// footer "studya · Page X of Y".
//
// It stops when ctx ends, between two questions, and returns ctx.Err(). A
// panic of fpdf comes back as a *PanicError.
func Questions(ctx context.Context, set QuestionSet) (pdf []byte, err error) {
	defer func() {
		if r := recover(); r != nil {
			pdf, err = nil, &PanicError{Value: r, Stack: debug.Stack()}
		}
	}()
	return questions(ctx, set)
}

func questions(ctx context.Context, set QuestionSet) ([]byte, error) {
	if set.Answers == "" {
		set.Answers = AnswersEnd
	}
	d := newDocument(set)
	d.header(set)
	for i, q := range set.Questions {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		d.place(d.question(i+1, q, set.Answers))
	}
	if set.Answers == AnswersEnd && len(set.Questions) > 0 {
		d.pdf.AddPage()
		d.print(d.text(sectionStyle, margin, columnWidth, "Answer key").after(3))
		for i, q := range set.Questions {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			d.place(d.keyEntry(i+1, q))
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	var buf bytes.Buffer
	if err := d.pdf.Output(&buf); err != nil {
		return nil, fmt.Errorf("pdfexport: %w", err)
	}
	return buf.Bytes(), nil
}

// newDocument starts the PDF, on its first page, with the fonts and the
// footer of every page.
func newDocument(set QuestionSet) *document {
	pdf := fpdf.New("P", "mm", "A4", "")
	addFonts(pdf)
	pdf.SetMargins(margin, margin, margin)
	// print and place make every page break themselves, so a question is
	// never split by one they did not choose.
	pdf.SetAutoPageBreak(false, margin)
	pdf.SetTitle(clean(set.Workbench), true)
	pdf.SetCreator("studya", false)
	pdf.SetCreationDate(set.Date)

	d := &document{pdf: pdf}
	// {nb} becomes the number of pages, once the PDF is complete.
	pdf.AliasNbPages("{nb}")
	pdf.SetFooterFunc(func() {
		pdf.SetY(-footerFromBottom)
		d.use(footerStyle)
		pdf.CellFormat(0, footerStyle.lineHeight(), fmt.Sprintf("studya · Page %d of {nb}", pdf.PageNo()), "", 0, "C", false, 0, "")
	})
	pdf.AddPage()
	return d
}

// header prints what the first page says before the questions, and a thin
// line under it.
func (d *document) header(set QuestionSet) {
	d.print(d.text(titleStyle, margin, columnWidth, set.Workbench).after(1.5))
	d.print(d.text(headerStyle, margin, columnWidth, "Workspace: "+set.Workspace))
	d.print(d.text(headerStyle, margin, columnWidth, fmt.Sprintf("Questions: %d", len(set.Questions))))
	d.print(d.text(headerStyle, margin, columnWidth, "Date: "+set.Date.Format("2006-01-02")))
	if set.Total > len(set.Questions) {
		d.print(d.text(noteStyle, margin, columnWidth, fmt.Sprintf(
			"This workbench has %d questions. This file holds only the first %d.", set.Total, len(set.Questions))))
	}
	y := d.pdf.GetY() + 2
	d.pdf.SetDrawColor(190, 190, 190)
	d.pdf.SetLineWidth(0.3)
	d.pdf.Line(margin, y, pageWidth-margin, y)
	d.pdf.SetY(y + 5)
}

// question is the block of question n: its number and text, a small gray
// line with its type and difficulty, what the student answers with, and,
// with AnswersInline, the answer and its explanation.
func (d *document) question(n int, q Question, answers Answers) []piece {
	x, w := margin+numberWidth, columnWidth-numberWidth
	block := []piece{
		d.text(textStyle, x, w, q.Text).labeled(fmt.Sprintf("%d.", n), numberStyle, margin).after(0.6),
		d.text(metaStyle, x, w, typeName(q.Type)+" · "+q.Difficulty).after(1.2),
	}
	switch q.Type {
	case MultipleChoice:
		for i, option := range q.Options {
			block = append(block, d.text(optionStyle, x+letterWidth, w-letterWidth, option).
				labeled(letter(i)+")", optionStyle, x).after(0.4))
		}
	case TrueFalse:
		block = append(block, d.text(optionStyle, x, w, "True / False"))
	case ShortAnswer:
		// A line to write on, but not when the answer is printed right here.
		if answers != AnswersInline {
			block = append(block, d.text(optionStyle, x, w, "Answer: ________________"))
		}
	}
	if answers == AnswersInline {
		block[len(block)-1] = block[len(block)-1].after(1.5)
		block = append(block, d.text(answerStyle, x, w, "Correct answer: "+answerText(q)))
		if q.Explanation != "" {
			block = append(block, d.text(explainStyle, x, w, "Explanation: "+q.Explanation))
		}
	}
	block[len(block)-1] = block[len(block)-1].after(5)
	return block
}

// keyEntry is the block of question n in the answer key: its number, its
// answer, and the explanation under it.
func (d *document) keyEntry(n int, q Question) []piece {
	x, w := margin+numberWidth, columnWidth-numberWidth
	block := []piece{d.text(optionStyle, x, w, answerText(q)).labeled(fmt.Sprintf("%d.", n), keyStyle, margin).after(0.4)}
	if q.Explanation != "" {
		block = append(block, d.text(explainStyle, x, w, q.Explanation))
	}
	block[len(block)-1] = block[len(block)-1].after(3)
	return block
}

// answerText is the correct answer as the PDF shows it: with its letter for
// a multiple-choice question, "B) Mitosis".
func answerText(q Question) string {
	if q.Type == MultipleChoice {
		if i := slices.Index(q.Options, q.CorrectAnswer); i >= 0 {
			return letter(i) + ") " + q.CorrectAnswer
		}
	}
	return q.CorrectAnswer
}

// letters name the options, in order. An option after the 26th gets its
// number instead.
const letters = "ABCDEFGHIJKLMNOPQRSTUVWXYZ"

// letter is the letter of option i: A, B, C, D, and on.
func letter(i int) string {
	if i >= 0 && i < len(letters) {
		return letters[i : i+1]
	}
	return fmt.Sprint(i + 1)
}

// typeName is the name of a question type for people.
func typeName(t string) string {
	switch t {
	case MultipleChoice:
		return "Multiple choice"
	case TrueFalse:
		return "True or false"
	case ShortAnswer:
		return "Short answer"
	}
	return t
}
