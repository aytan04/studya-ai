package question

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/aytan04/studya/internal/ai/aierr"
	"github.com/aytan04/studya/internal/pdfexport"
	"github.com/aytan04/studya/internal/response"
	"github.com/aytan04/studya/internal/workspace"
)

// The PDF export of a workbench's questions: GET /questions/export/pdf.

const (
	// maxExportQuestions is the most questions one PDF holds. A workbench
	// with more gets its first ones, and the PDF says so on its first page.
	// 500 long questions make a PDF of some 300 pages in well under a second.
	maxExportQuestions = 500
	// exportTimeout is the longest the PDF may take to make.
	exportTimeout = 30 * time.Second
	// maxFileNameLength is the longest the ASCII form of the file name may
	// be, before "-questions.pdf".
	maxFileNameLength = 80
)

// PDFFile is a PDF that the export made, with the name of its workbench, for
// the file name.
type PDFFile struct {
	Workbench string
	Data      []byte
}

// ExportPDF makes the PDF of the workbench's questions, oldest first, with
// the answers where q.Answers says. Any member may: GET /questions shows
// them the answers too.
//
//  1. The child-row check: 404 "Workbench not found", or 403.
//  2. The questions, at most maxExportQuestions. None is a 400.
//  3. The user's "export" rate limit (429), once those checks pass.
//  4. The PDF, made in memory in at most exportTimeout (else 503). fpdf may
//     panic: pdfexport recovers it, and it is logged here, with its stack,
//     and answered 500.
func (s *Service) ExportPDF(ctx context.Context, userID int64, q ExportQuery) (PDFFile, error) {
	w, err := s.repo.GetWorkbenchForExport(ctx, q.WorkbenchID, userID)
	if err != nil {
		return PDFFile{}, workbenchNotFound(fmt.Errorf("get workbench %d for user %d: %w", q.WorkbenchID, userID, err))
	}
	if err := workspace.CheckRole(workspace.Role(w.Role), workspace.PermView); err != nil {
		return PDFFile{}, err
	}
	rows, err := s.repo.ListForExport(ctx, w.ID, maxExportQuestions)
	if err != nil {
		return PDFFile{}, fmt.Errorf("list the questions of workbench %d: %w", w.ID, err)
	}
	if len(rows) == 0 {
		return PDFFile{}, response.BadRequest("This workbench has no questions yet")
	}
	if err := s.limits.Export(ctx, userID); err != nil {
		return PDFFile{}, err
	}

	answers := pdfexport.Answers(q.Answers)
	if answers == "" {
		answers = pdfexport.AnswersEnd
	}
	set := pdfexport.QuestionSet{
		Workbench: w.Name,
		Workspace: w.WorkspaceName,
		Date:      s.now(),
		Total:     int(rows[0].Total), // every row holds the same total
		Answers:   answers,
	}
	for _, row := range rows {
		set.Questions = append(set.Questions, pdfexport.Question{
			Type:          row.Type,
			Difficulty:    row.Difficulty,
			Text:          row.Text,
			Options:       optionsOf(row.Options),
			CorrectAnswer: row.CorrectAnswer,
			Explanation:   row.Explanation,
		})
	}

	start := time.Now()
	makeCtx, cancel := context.WithTimeout(ctx, exportTimeout)
	defer cancel()
	data, err := s.makePDF(makeCtx, set)
	if err != nil {
		return PDFFile{}, s.exportFailed(ctx, w.ID, err)
	}
	s.logger.InfoContext(ctx, "questions exported as a PDF", "workbench_id", w.ID, "questions", len(set.Questions),
		"total", set.Total, "answers", answers, "bytes", len(data), "duration", time.Since(start).Round(time.Millisecond))
	return PDFFile{Workbench: w.Name, Data: data}, nil
}

// exportFailed is the answer to an export whose PDF could not be made.
func (s *Service) exportFailed(ctx context.Context, workbenchID int64, err error) error {
	var p *pdfexport.PanicError
	switch {
	case errors.As(err, &p):
		s.logger.ErrorContext(ctx, "the PDF export panicked", "workbench_id", workbenchID,
			"request_id", response.RequestIDFrom(ctx), "panic", fmt.Sprint(p.Value), "stack", string(p.Stack))
		return response.Internal(err)
	case errors.Is(err, context.DeadlineExceeded):
		return &response.AppError{Status: http.StatusServiceUnavailable,
			Message: "The PDF took too long to make. Please try again later.", Err: err}
	case errors.Is(err, context.Canceled):
		// The client has gone: no one reads the answer.
		return &response.AppError{Status: aierr.StatusClientClosedRequest, Message: "The request was cancelled", Err: err}
	}
	return fmt.Errorf("make the PDF of workbench %d: %w", workbenchID, err)
}

// contentDisposition is the Content-Disposition header of the PDF of the
// workbench named name: a file to save, not to show, named
// "<name>-questions.pdf". The name goes in twice: filename holds an ASCII
// form, for old clients, and filename* the real name in UTF-8,
// percent-encoded (RFC 6266 and RFC 8187), which browsers read first.
func contentDisposition(name string) string {
	return `attachment; filename="` + asciiFileName(name) + `-questions.pdf"; filename*=UTF-8''` +
		percentEncode(name+"-questions.pdf")
}

// asciiLetters are the ASCII look-alikes of the Azerbaijani (and Turkish)
// letters that ASCII lacks.
var asciiLetters = map[rune]rune{
	'ə': 'e', 'Ə': 'E', 'ğ': 'g', 'Ğ': 'G', 'ı': 'i', 'İ': 'I', 'ş': 's', 'Ş': 'S',
	'ç': 'c', 'Ç': 'C', 'ö': 'o', 'Ö': 'O', 'ü': 'u', 'Ü': 'U',
}

// asciiFileName is name in ASCII letters, digits, "-" and "_" only, at most
// maxFileNameLength of them: the filename of contentDisposition. An
// Azerbaijani letter becomes its look-alike (ə is e, ş is s); every run of
// other characters, spaces and "_" among them, becomes one "_". A name with
// nothing left is "workbench".
func asciiFileName(name string) string {
	var b strings.Builder
	gap := false // other characters came since the last letter kept
	for _, r := range name {
		if a, ok := asciiLetters[r]; ok {
			r = a
		}
		if r >= utf8.RuneSelf || !(unicode.IsLetter(r) || unicode.IsDigit(r) || r == '-') {
			gap = true
			continue
		}
		if gap && b.Len() > 0 {
			b.WriteByte('_')
		}
		gap = false
		b.WriteRune(r)
	}
	s := b.String()
	if len(s) > maxFileNameLength {
		s = strings.TrimRight(s[:maxFileNameLength], "_")
	}
	if s == "" {
		return "workbench"
	}
	return s
}

// percentEncode writes s for filename*: each byte of its UTF-8 that is not
// an attr-char of RFC 8187 (an ASCII letter or digit, or one of
// !#$&+-.^_`|~) becomes "%" and its two hex digits.
func percentEncode(s string) string {
	const hex = "0123456789ABCDEF"
	var b strings.Builder
	for i := range len(s) {
		c := s[i]
		if 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' || '0' <= c && c <= '9' || strings.IndexByte("!#$&+-.^_`|~", c) >= 0 {
			b.WriteByte(c)
			continue
		}
		b.WriteByte('%')
		b.WriteByte(hex[c>>4])
		b.WriteByte(hex[c&0x0F])
	}
	return b.String()
}
