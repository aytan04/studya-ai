package question

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	pdfreader "github.com/ledongthuc/pdf"

	"github.com/aytan04/studya/internal/ai/aierr"
	"github.com/aytan04/studya/internal/pdfexport"
	"github.com/aytan04/studya/internal/response"
)

// exportDay is the day the export tests' clock shows.
var exportDay = time.Date(2026, 12, 25, 9, 30, 0, 0, time.UTC)

// newExportTest is a svcTest whose workbench holds three questions, one of
// each type, in Azerbaijani, and whose clock shows exportDay.
func newExportTest(t *testing.T) *svcTest {
	t.Helper()
	st := newSvcTest(t)
	for _, q := range []Question{oldQuestion, firstOther, lastOther} {
		st.repo.add(bench, q)
	}
	st.svc.now = func() time.Time { return exportDay }
	return st
}

// spyPDF stands in for pdfexport.Questions: it records the set and the
// context it gets, and answers what it is set to.
type spyPDF struct {
	set   pdfexport.QuestionSet
	ctx   context.Context
	calls int
	data  []byte
	err   error
}

func (s *spyPDF) make(ctx context.Context, set pdfexport.QuestionSet) ([]byte, error) {
	s.ctx, s.set = ctx, set
	s.calls++
	if s.err != nil {
		return nil, s.err
	}
	return s.data, nil
}

// pdfPages reads a PDF back, as a PDF reader does, and returns the lines of
// each page, without the empty ones.
func pdfPages(t *testing.T, b []byte) [][]string {
	t.Helper()
	r, err := pdfreader.NewReader(bytes.NewReader(b), int64(len(b)))
	if err != nil {
		t.Fatal(err)
	}
	var pages [][]string
	for i := 1; i <= r.NumPage(); i++ {
		text, err := r.Page(i).GetPlainText(nil)
		if err != nil {
			t.Fatal(err)
		}
		var lines []string
		for line := range strings.SplitSeq(text, "\n") {
			if line != "" {
				lines = append(lines, line)
			}
		}
		pages = append(pages, lines)
	}
	return pages
}

// A member may export: the PDF holds the workbench's name, its workspace,
// the number of questions and the date, the questions in their order, and
// the answer key at the end. Every Azerbaijani letter comes back. The user's
// export is counted once, and the log has the numbers, no text.
func TestExportPDF(t *testing.T) {
	st := newExportTest(t)
	file, err := st.svc.ExportPDF(context.Background(), member, ExportQuery{WorkbenchID: bench})
	if err != nil {
		t.Fatal(err)
	}
	if file.Workbench != "Hüceyrə bölünməsi" || !bytes.HasPrefix(file.Data, []byte("%PDF-")) {
		t.Fatalf("ExportPDF = %q, %d bytes starting %q", file.Workbench, len(file.Data), file.Data[:min(8, len(file.Data))])
	}
	pages := pdfPages(t, file.Data)
	if len(pages) != 2 {
		t.Fatalf("%d pages, want 2", len(pages))
	}
	first := strings.Join(pages[0], "\n")
	for _, want := range []string{"Hüceyrə bölünməsi\nWorkspace: Biologiya 9-cu sinif\nQuestions: 3\nDate: 2026-12-25\n1.\nHüceyrə necə bölünür?",
		"2.\nHansı orqanoid hüceyrəyə enerji verir?", "3.\nBakı Azərbaycanın paytaxtıdır.", "studya · Page 1 of 2"} {
		if !strings.Contains(first, want) {
			t.Errorf("page 1 lacks %q:\n%s", want, first)
		}
	}
	if second := strings.Join(pages[1], "\n"); !strings.Contains(second, "Answer key\n1.\nA) Mitoz\nBirinci fəsil.\n2.\nMitoxondri\n3.\nTrue") {
		t.Errorf("page 2 is not the answer key:\n%s", second)
	}
	if !slices.Equal(st.exports.users, []int64{member}) || len(st.count.users) != 0 || len(st.regens.users) != 0 {
		t.Errorf("counted %v exports, %v generations, %v regenerations; want the member's export", st.exports.users, st.count.users, st.regens.users)
	}
	logs := st.logs.String()
	if !strings.Contains(logs, `msg="questions exported as a PDF" workbench_id=10 questions=3 total=3 answers=end bytes=`) {
		t.Errorf("the log lacks the export:\n%s", logs)
	}
	for _, secret := range []string{"Hüceyrə", "Mitoz", "Biologiya"} {
		if strings.Contains(logs, secret) {
			t.Errorf("the log holds %q:\n%s", secret, logs)
		}
	}
}

// What the query asks for reaches the PDF: the answers where it says, "end"
// by default; the questions in their order, with their options; the names,
// the date, the total. The PDF has exportTimeout to be made.
func TestExportPDFMakesWhatTheQueryAsks(t *testing.T) {
	for query, want := range map[string]pdfexport.Answers{"": pdfexport.AnswersEnd, "end": pdfexport.AnswersEnd,
		"inline": pdfexport.AnswersInline, "none": pdfexport.AnswersNone} {
		t.Run(fmt.Sprintf("answers %q", query), func(t *testing.T) {
			st := newExportTest(t)
			spy := &spyPDF{data: []byte("%PDF-1.4 fake")}
			st.svc.makePDF = spy.make
			start := time.Now()
			file, err := st.svc.ExportPDF(context.Background(), owner, ExportQuery{WorkbenchID: bench, Answers: query})
			if err != nil || string(file.Data) != "%PDF-1.4 fake" {
				t.Fatalf("ExportPDF = %q, %v", file.Data, err)
			}
			s := spy.set
			if s.Answers != want || s.Workbench != "Hüceyrə bölünməsi" || s.Workspace != "Biologiya 9-cu sinif" ||
				!s.Date.Equal(exportDay) || s.Total != 3 || len(s.Questions) != 3 {
				t.Fatalf("the set: %+v", s)
			}
			q := s.Questions[0]
			if q.Type != "multiple_choice" || q.Difficulty != "medium" || q.Text != oldQuestion.Text || !slices.Equal(q.Options, oldQuestion.Options) ||
				q.CorrectAnswer != "Mitoz" || q.Explanation != "Birinci fəsil." || s.Questions[1].Text != firstOther.Text ||
				s.Questions[2].Text != lastOther.Text || !slices.Equal(s.Questions[1].Options, []string{}) {
				t.Errorf("the questions: %+v", s.Questions)
			}
			// start is taken a moment before the deadline is set: a little
			// more than the spec's 30 seconds is right, a lot more is not.
			deadline, ok := spy.ctx.Deadline()
			if left := deadline.Sub(start); !ok || left > 31*time.Second || left < 25*time.Second {
				t.Errorf("the PDF had until %v (%v), want 30s", left, ok)
			}
		})
	}
}

// The child-row check comes first: an outsider, and a workbench that is not
// there, get 404. Nothing is counted, and no PDF is made.
func TestExportPDFChecksAccessFirst(t *testing.T) {
	for name, tt := range map[string]struct{ userID, workbenchID int64 }{
		"an outsider":                   {outsider, bench},
		"a workbench that is not there": {owner, 99},
	} {
		t.Run(name, func(t *testing.T) {
			st := newExportTest(t)
			spy := &spyPDF{}
			st.svc.makePDF = spy.make
			_, err := st.svc.ExportPDF(context.Background(), tt.userID, ExportQuery{WorkbenchID: tt.workbenchID})
			wantError(t, err, http.StatusNotFound, "Workbench not found")
			if len(st.exports.users) != 0 || spy.calls != 0 {
				t.Errorf("counted %v, %d PDFs made; want none", st.exports.users, spy.calls)
			}
		})
	}
}

// A workbench without questions: 400, not counted, no PDF.
func TestExportPDFWithoutQuestions(t *testing.T) {
	st := newExportTest(t)
	spy := &spyPDF{}
	st.svc.makePDF = spy.make
	_, err := st.svc.ExportPDF(context.Background(), member, ExportQuery{WorkbenchID: otherBench})
	wantError(t, err, http.StatusBadRequest, "This workbench has no questions yet")
	if len(st.exports.users) != 0 || spy.calls != 0 {
		t.Errorf("counted %v, %d PDFs made; want none", st.exports.users, spy.calls)
	}
}

// A PDF holds at most 500 questions: the first 500, and it knows how many
// the workbench has.
func TestExportPDFHoldsAtMost500Questions(t *testing.T) {
	st := newSvcTest(t)
	qs := goodQuestions(1, 501)
	for _, q := range qs {
		st.repo.add(bench, q)
	}
	spy := &spyPDF{data: []byte("%PDF-")}
	st.svc.makePDF = spy.make
	if _, err := st.svc.ExportPDF(context.Background(), member, ExportQuery{WorkbenchID: bench}); err != nil {
		t.Fatal(err)
	}
	if n := len(spy.set.Questions); n != 500 || spy.set.Total != 501 || spy.set.Questions[0].Text != qs[0].Text ||
		spy.set.Questions[499].Text != qs[499].Text {
		t.Errorf("%d questions (total %d), from %q to %q; want the first 500 of 501", n, spy.set.Total,
			spy.set.Questions[0].Text, spy.set.Questions[n-1].Text)
	}
}

// A workbench of 600 questions: the PDF holds the first 500, and its first
// page says so.
func TestExportPDFOf600Questions(t *testing.T) {
	st := newSvcTest(t)
	for i := 1; i <= 600; i++ {
		st.repo.add(bench, Question{Type: ShortAnswer, Difficulty: "easy", Text: fmt.Sprintf("Sual %d: hüceyrə nədir?", i),
			Options: []string{}, CorrectAnswer: "Canlının vahidi"})
	}
	file, err := st.svc.ExportPDF(context.Background(), member, ExportQuery{WorkbenchID: bench, Answers: "none"})
	if err != nil {
		t.Fatal(err)
	}
	pages := pdfPages(t, file.Data)
	first := strings.Join(pages[0], "\n")
	if !strings.Contains(first, "Questions: 500\n") || !strings.Contains(first, "This workbench has 600 questions. This file holds only the first 500.") {
		t.Errorf("page 1 does not say that the PDF holds only the first 500 of 600:\n%s", first)
	}
	var all []string
	for _, page := range pages {
		all = append(all, page...)
	}
	for line, want := range map[string]bool{"Sual 1: hüceyrə nədir?": true, "Sual 500: hüceyrə nədir?": true, "500.": true,
		"Sual 501: hüceyrə nədir?": false, "501.": false} {
		if got := slices.Contains(all, line); got != want {
			t.Errorf("the PDF holds the line %q: %v, want %v", line, got, want)
		}
	}
}

// Over the "export" limit: 429, and no PDF.
func TestExportPDFCountsTheUsersExports(t *testing.T) {
	st := newExportTest(t)
	spy := &spyPDF{}
	st.svc.makePDF = spy.make
	st.exports.err = &response.AppError{Status: http.StatusTooManyRequests, Message: "Too many requests, try again later", RetryAfter: time.Minute}
	_, err := st.svc.ExportPDF(context.Background(), member, ExportQuery{WorkbenchID: bench})
	wantError(t, err, http.StatusTooManyRequests, "Too many requests, try again later")
	if spy.calls != 0 || !slices.Equal(st.exports.users, []int64{member}) {
		t.Errorf("%d PDFs made, counted %v; want none, the member once", spy.calls, st.exports.users)
	}
}

// A PDF that cannot be made: a panic of fpdf is a 500, logged with its
// stack; the end of the time a 503; a client that has gone a 499; anything
// else a 500 that keeps its cause.
func TestExportPDFWhenThePDFFails(t *testing.T) {
	boom := errors.New("pdfexport: font not found")
	tests := []struct {
		name    string
		err     error
		status  int
		message string
		log     string // what the log must hold; "": no error in it
	}{
		{"a panic", &pdfexport.PanicError{Value: "index out of range [65536]", Stack: []byte("goroutine 7 [running]:\nfpdf.(*Fpdf).putfonts")},
			http.StatusInternalServerError, "Internal server error",
			`level=ERROR msg="the PDF export panicked" workbench_id=10 request_id="" panic="index out of range [65536]" stack="goroutine 7`},
		{"the end of the time", fmt.Errorf("make: %w", context.DeadlineExceeded), http.StatusServiceUnavailable,
			"The PDF took too long to make. Please try again later.", ""},
		{"a client that has gone", context.Canceled, aierr.StatusClientClosedRequest, "The request was cancelled", ""},
		{"another error", boom, http.StatusInternalServerError, "Internal server error", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			st := newExportTest(t)
			st.svc.makePDF = (&spyPDF{err: tt.err}).make
			_, err := st.svc.ExportPDF(context.Background(), member, ExportQuery{WorkbenchID: bench})
			wantError(t, err, tt.status, tt.message)
			if !errors.Is(err, tt.err) {
				t.Errorf("err = %v, want the cause kept for the request log", err)
			}
			logs := st.logs.String()
			if tt.log != "" && !strings.Contains(logs, tt.log) {
				t.Errorf("the log lacks %q:\n%s", tt.log, logs)
			}
			if tt.log == "" && strings.Contains(logs, "level=ERROR") {
				t.Errorf("an error in the log:\n%s", logs)
			}
		})
	}
}

// The file name goes out twice: in ASCII, with the Azerbaijani letters as
// their look-alikes and every other run of characters as one "_", at most 80
// of them; and as the real name, percent-encoded in UTF-8.
func TestContentDisposition(t *testing.T) {
	tests := []struct{ name, ascii, encoded string }{
		{"Hüceyrə bölünməsi", "Huceyre_bolunmesi", "H%C3%BCceyr%C9%99%20b%C3%B6l%C3%BCnm%C9%99si"},
		{"Biologiya fəsil 1/2", "Biologiya_fesil_1_2", "Biologiya%20f%C9%99sil%201%2F2"},
		{"ƏĞIİŞÇÖÜ əğıişçöü", "EGIISCOU_egiiscou", "%C6%8F%C4%9EI%C4%B0%C5%9E%C3%87%C3%96%C3%9C%20%C9%99%C4%9F%C4%B1i%C5%9F%C3%A7%C3%B6%C3%BC"},
		{"Kimya: Əsaslar (1)", "Kimya_Esaslar_1", "Kimya%3A%20%C6%8Fsaslar%20%281%29"},
		{"  week_1 -- notes  ", "week_1_--_notes", "%20%20week_1%20--%20notes%20%20"},
		{`a "quoted"; name\r\n`, "a_quoted_name_r_n", "a%20%22quoted%22%3B%20name%5Cr%5Cn"},
		{"two\r\nlines", "two_lines", "two%0D%0Alines"},
		{"Биология", "workbench", "%D0%91%D0%B8%D0%BE%D0%BB%D0%BE%D0%B3%D0%B8%D1%8F"},
		{"😀", "workbench", "%F0%9F%98%80"},
		{"RFC 8187: !#$&+-.^_`|~ stay", "RFC_8187_-_stay", "RFC%208187%3A%20!#$&+-.^_`|~%20stay"},
		{"100% 'sure'", "100_sure", "100%25%20%27sure%27"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			want := `attachment; filename="` + tt.ascii + `-questions.pdf"; filename*=UTF-8''` + tt.encoded + "-questions.pdf"
			if got := contentDisposition(tt.name); got != want {
				t.Errorf("contentDisposition(%q) =\n%s\nwant\n%s", tt.name, got, want)
			}
		})
	}
}

// The ASCII name is cut at 80 characters, and never ends in "_" there.
func TestASCIIFileNameIsAtMost80Characters(t *testing.T) {
	long := strings.Repeat("Hüceyrə ", 20) // "Huceyre_" is 8 characters
	got := asciiFileName(long)
	if len(got) != 79 || !strings.HasPrefix(got, "Huceyre_Huceyre") || strings.HasSuffix(got, "_") {
		t.Errorf("asciiFileName = %q (%d characters), want 79, cut before a trailing _", got, len(got))
	}
	if got := asciiFileName(strings.Repeat("a", 100)); got != strings.Repeat("a", 80) {
		t.Errorf("asciiFileName(100 a) = %q, want 80 a", got)
	}
	for _, r := range asciiFileName("Ağ ‐ ş/ç\\ö:ü*?<>|") {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_') {
			t.Errorf("asciiFileName keeps %q", r)
		}
	}
}
