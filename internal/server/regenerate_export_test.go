package server

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ledongthuc/pdf"

	"github.com/aytan04/studya/internal/ai/aitest"
	"github.com/aytan04/studya/internal/extract/extracttest"
	"github.com/aytan04/studya/internal/question"
	"github.com/aytan04/studya/internal/resource"
)

// The day 13 goal, in code, on the app of questions_test.go (Postgres, a
// Processor on a fake Gemini, the AI on a fake model, the locks and the rate
// limits on miniredis): regenerate changes one question, in place, and the
// PDF downloads, opens, and shows Azerbaijani letters.

// oneQuestion is an answer of the fake model: one multiple-choice question of
// easy difficulty, the type and difficulty of question 1 of tenQuestions.
func oneQuestion(text string) string {
	b, _ := json.Marshal(map[string]any{"questions": []map[string]any{{
		"type": "multiple_choice", "difficulty": "easy", "text": text,
		"options": []string{"Mitoz", "Meyoz", "Osmos", "Bölünmə"}, "correctAnswer": "Mitoz", "explanation": "Kitabın birinci fəsli.",
	}}})
	return string(b)
}

// pdfPages reads a PDF back, as a PDF reader does, and returns the text of
// each page, a line for each line it prints.
func pdfPages(t *testing.T, b []byte) []string {
	t.Helper()
	r, err := pdf.NewReader(bytes.NewReader(b), int64(len(b)))
	if err != nil {
		t.Fatalf("the PDF does not open: %v", err)
	}
	var pages []string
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
		pages = append(pages, strings.Join(lines, "\n"))
	}
	return pages
}

func TestDay13RegenerateAndExportWithPostgres(t *testing.T) {
	a := newQuestionsApp(t)
	ctx := context.Background()
	owner, editor, member, outsider := a.user(), a.user(), a.user(), a.user()
	var ws, wb, empty struct{ ID int64 }
	a.data(a.json("the owner creates a workspace", owner, http.MethodPost, "/workspaces", `{"name":"Biologiya 9-cu sinif"}`, http.StatusCreated), &ws)
	for userID, role := range map[int64]string{editor: "editor", member: "member"} {
		if _, err := a.pool.Exec(ctx, "INSERT INTO workspace_members (workspace_id, user_id, role) VALUES ($1, $2, $3)", ws.ID, userID, role); err != nil {
			t.Fatal(err)
		}
	}
	a.data(a.json("the owner creates a workbench", owner, http.MethodPost, "/workbenches",
		fmt.Sprintf(`{"workspaceId":%d,"name":"Hüceyrə bölünməsi"}`, ws.ID), http.StatusCreated), &wb)
	var file resource.ResourceResponse
	a.data(a.upload("the owner uploads a PDF", owner, ws.ID, "cells.pdf", string(extracttest.WritePDF("Cells\nCells divide by mitosis.")),
		http.StatusCreated), &file)
	a.content(owner, file.ID, func(r resource.ContentResponse) bool { return r.AIReady })
	a.json("the owner links the PDF", owner, http.MethodPut, fmt.Sprintf("/workbenches/%d/resources", wb.ID),
		fmt.Sprintf(`{"resourceIds":[%d]}`, file.ID), http.StatusOK)
	var created question.GenerateResponse
	a.data(a.json("the owner generates questions", owner, http.MethodPost, "/questions", fmt.Sprintf(`{"workbenchId":%d}`, wb.ID),
		http.StatusCreated), &created)
	questionsPath := fmt.Sprintf("/questions?workbenchId=%d", wb.ID)

	// PART 1. The editor regenerates question 1, with no body: the new one
	// keeps its id, its place, its type and difficulty, and the quiz that
	// uses the question keeps it.
	target := created.Questions[0] // "Question 1 of set 1, about cells?", multiple_choice, easy
	var quiz int64
	if err := a.pool.QueryRow(ctx, "INSERT INTO quizzes (workspace_id, title) VALUES ($1, 'Həftə 1') RETURNING id", ws.ID).Scan(&quiz); err != nil {
		t.Fatal(err)
	}
	if _, err := a.pool.Exec(ctx, "INSERT INTO quiz_questions (quiz_id, question_id, position) VALUES ($1, $2, 0)", quiz, target.ID); err != nil {
		t.Fatal(err)
	}
	path := fmt.Sprintf("/questions/%d/regenerate", target.ID)
	a.gen.Answers = []aitest.Answer{{Text: oneQuestion("Hüceyrə necə bölünür?")}}
	var got question.QuestionResponse
	a.data(a.json("the editor regenerates question 1", editor, http.MethodPost, path, "", http.StatusOK), &got)
	if got.ID != target.ID || got.Text != "Hüceyrə necə bölünür?" || got.Type != "multiple_choice" || got.Difficulty != "easy" ||
		got.CorrectAnswer != "Mitoz" || !got.CreatedAt.Equal(target.CreatedAt) || !got.UpdatedAt.After(target.UpdatedAt) {
		t.Fatalf("the regenerated question: %+v", got)
	}
	var inQuiz int
	if err := a.pool.QueryRow(ctx, "SELECT count(*) FROM quiz_questions WHERE quiz_id = $1 AND question_id = $2", quiz, target.ID).Scan(&inQuiz); err != nil || inQuiz != 1 {
		t.Errorf("the quiz holds the question %d times (%v), want once: the id stays", inQuiz, err)
	}
	var listed []question.QuestionResponse
	a.data(a.json("the member lists the questions", member, http.MethodGet, questionsPath, "", http.StatusOK), &listed)
	if len(listed) != 10 || listed[0].ID != target.ID || listed[0].Text != got.Text || listed[1].ID != created.Questions[1].ID {
		t.Errorf("the list: %d questions, the first %d %q; want 10, the new one in the old one's place", len(listed), listed[0].ID, listed[0].Text)
	}
	calls := a.gen.Calls()
	if p := calls[len(calls)-1].Request.Prompt; !strings.HasPrefix(p, "Write 1 question about") ||
		!strings.Contains(p, "Old question:\n\"\"\"\nQuestion 1 of set 1, about cells?\n\"\"\"\n") ||
		!strings.Contains(p, "Do not repeat these questions:\n- Question 1 of set 1, about cells?\n- Question 10 of set 1, about cells?\n") {
		t.Errorf("the AI was asked:\n%s", p)
	}
	regenCounted := func(userID int64) bool { return a.mr.Exists("rate:rl:ai-regenerate:" + strconv.FormatInt(userID, 10)) }
	lockKey := fmt.Sprintf("ai:regen:question:%d", target.ID)
	if !regenCounted(editor) || a.counted(editor) || a.mr.Exists(lockKey) {
		t.Errorf("ai-regenerate counted %v, ai-generate %v, lock left %v; want true, false, false", regenCounted(editor), a.counted(editor), a.mr.Exists(lockKey))
	}

	// The AI only repeats the question, twice (the retry): 502, and the
	// question stays as it is.
	a.gen.Answers = []aitest.Answer{{Text: oneQuestion("Hüceyrə necə bölünür?")}, {Text: oneQuestion("HÜCEYRƏ NECƏ BÖLÜNÜR")}}
	body := a.json("a regeneration that only repeats", editor, http.MethodPost, path, "", http.StatusBadGateway)
	a.data(a.json("the member lists the questions", member, http.MethodGet, questionsPath, "", http.StatusOK), &listed)
	if a.message(body) != "The AI returned an unusable answer. Please try again." || listed[0].Text != got.Text || !listed[0].UpdatedAt.Equal(got.UpdatedAt) {
		t.Errorf("only repeats: %s, the question %q; want 502, the question as it was", body, listed[0].Text)
	}

	// A regeneration of the question that runs (its lock is taken): 409, and
	// the owner is not counted.
	if err := a.mr.Set(lockKey, "another regeneration"); err != nil {
		t.Fatal(err)
	}
	body = a.json("a second regeneration at the same time", owner, http.MethodPost, path, "", http.StatusConflict)
	if a.message(body) != "This question is already being regenerated" || regenCounted(owner) {
		t.Errorf("a second regeneration: %s, counted %v; want 409, not counted", body, regenCounted(owner))
	}
	a.mr.Del(lockKey)

	// Two regenerations of the question at the same time, as from a double
	// click: the first holds the lock while the AI writes, so the second gets
	// the 409 at once. The first then saves its question: 200.
	started, release := make(chan struct{}), make(chan struct{})
	releaseAll := sync.OnceFunc(func() { close(release) })
	defer releaseAll()
	var entered atomic.Int32
	a.hook.setBefore(func() {
		// Only the first call waits: if the lock let both through, the
		// second must not wait too, or the test would hang, not fail.
		if entered.Add(1) == 1 {
			close(started)
			<-release
		}
	})
	a.gen.Answers = []aitest.Answer{{Text: oneQuestion("Mitozda neçə mərhələ var?")}}
	firstReq, first, firstDone := a.request(editor, http.MethodPost, path, ""), httptest.NewRecorder(), make(chan struct{})
	go func() {
		defer close(firstDone)
		a.r.ServeHTTP(first, firstReq)
	}()
	select {
	case <-started:
	case <-firstDone:
		t.Fatalf("the first of two regenerations ended before it asked the AI: %d %s", first.Code, first.Body)
	}
	second := a.record(owner, http.MethodPost, path, "")
	releaseAll()
	<-firstDone
	a.hook.setBefore(nil)
	if second.Code != http.StatusConflict || a.message(second.Body.Bytes()) != "This question is already being regenerated" {
		t.Errorf("the second regeneration: %d %s, want 409", second.Code, second.Body)
	}
	if first.Code != http.StatusOK || !strings.Contains(first.Body.String(), "Mitozda neçə mərhələ var?") {
		t.Errorf("the first regeneration: %d %s, want 200 and the new question", first.Code, first.Body)
	}

	// A member may not regenerate; for an outsider the question is not there.
	a.json("the member regenerates", member, http.MethodPost, path, "", http.StatusForbidden)
	if body := a.json("the outsider regenerates", outsider, http.MethodPost, path, "", http.StatusNotFound); a.message(body) != "Question not found" {
		t.Errorf("the outsider: %s", body)
	}

	// The owner edits question 2 with Azerbaijani letters, as your check
	// list does: the PDF below must show every one of them.
	words := "Əlaqə, Gəncə, ağac, şəhər, İstiqlal: Bakının əsas meydanı hansıdır?"
	a.json("the owner edits question 2", owner, http.MethodPatch, fmt.Sprintf("/questions/%d", created.Questions[1].ID),
		fmt.Sprintf(`{"text":%q}`, words), http.StatusOK)

	// PART 2. The member downloads the PDF: the file itself, with the
	// workbench's name as its name, every Azerbaijani letter in it, and the
	// answer key at the end.
	exportPath := fmt.Sprintf("/questions/export/pdf?workbenchId=%d", wb.ID)
	day := time.Now().Format("2006-01-02")
	rec := a.record(member, http.MethodGet, exportPath, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("the export: %d %s", rec.Code, rec.Body)
	}
	for header, want := range map[string]string{
		"Content-Type":   "application/pdf",
		"Content-Length": strconv.Itoa(rec.Body.Len()),
		"Cache-Control":  "no-store",
		"Content-Disposition": `attachment; filename="Huceyre_bolunmesi-questions.pdf"; ` +
			`filename*=UTF-8''H%C3%BCceyr%C9%99%20b%C3%B6l%C3%BCnm%C9%99si-questions.pdf`,
	} {
		if got := rec.Header().Get(header); got != want {
			t.Errorf("%s = %q, want %q", header, got, want)
		}
	}
	pages := pdfPages(t, rec.Body.Bytes())
	if len(pages) < 2 {
		t.Fatalf("%d pages, want the questions and the answer key", len(pages))
	}
	for _, want := range []string{
		"Hüceyrə bölünməsi\nWorkspace: Biologiya 9-cu sinif\nQuestions: 10\nDate: " + day,
		"1.\nMitozda neçə mərhələ var?\nMultiple choice · easy\nA)\nMitoz\nB)\nMeyoz",
		"2.\n" + words + "\nTrue or false · medium\nTrue / False",
		"3.\nQuestion 3 of set 1, about cells?\nShort answer · hard\nAnswer: ________________",
		fmt.Sprintf("studya · Page 1 of %d", len(pages)),
	} {
		if !strings.Contains(pages[0], want) {
			t.Errorf("page 1 lacks %q:\n%s", want, pages[0])
		}
	}
	for _, word := range []string{"Əlaqə", "Gəncə", "ağac", "şəhər", "İstiqlal", "Bakının", "əsas", "meydanı", "hansıdır"} {
		if !strings.Contains(pages[0], word) {
			t.Errorf("the PDF lacks %q", word)
		}
	}
	last := pages[len(pages)-1]
	if !strings.Contains(strings.Join(pages[1:], "\n"), "Answer key\n1.\nA) Mitoz\nKitabın birinci fəsli.\n2.\nTrue") ||
		!strings.Contains(last, fmt.Sprintf("studya · Page %d of %d", len(pages), len(pages))) {
		t.Errorf("the answer key is not at the end:\n%s", strings.Join(pages[1:], "\n---\n"))
	}
	if !a.mr.Exists("rate:rl:export:" + strconv.FormatInt(member, 10)) {
		t.Error("the export was not counted against export")
	}

	// With the answers under each question, there is no answer key; without
	// answers, none anywhere.
	rec = a.record(member, http.MethodGet, exportPath+"&answers=inline", "")
	if all := strings.Join(pdfPages(t, rec.Body.Bytes()), "\n"); rec.Code != http.StatusOK || strings.Contains(all, "Answer key") ||
		!strings.Contains(all, "Correct answer: A) Mitoz\nExplanation: Kitabın birinci fəsli.") {
		t.Errorf("answers=inline: %d\n%s", rec.Code, all)
	}
	rec = a.record(member, http.MethodGet, exportPath+"&answers=none", "")
	if all := strings.Join(pdfPages(t, rec.Body.Bytes()), "\n"); rec.Code != http.StatusOK || strings.Contains(all, "Answer key") ||
		strings.Contains(all, "Correct answer") || strings.Contains(all, "Kitabın") {
		t.Errorf("answers=none: %d\n%s", rec.Code, all)
	}

	// Errors are the usual JSON: a workbench without questions, an outsider,
	// a bad answers.
	a.data(a.json("the owner creates an empty workbench", owner, http.MethodPost, "/workbenches",
		fmt.Sprintf(`{"workspaceId":%d,"name":"Boş"}`, ws.ID), http.StatusCreated), &empty)
	for _, tt := range []struct {
		label, path string
		userID      int64
		status      int
		message     string
	}{
		{"an empty workbench", fmt.Sprintf("/questions/export/pdf?workbenchId=%d", empty.ID), member, http.StatusBadRequest, "This workbench has no questions yet"},
		{"the outsider", exportPath, outsider, http.StatusNotFound, "Workbench not found"},
		{"a bad answers", exportPath + "&answers=all", member, http.StatusBadRequest, "Validation failed"},
	} {
		rec := a.record(tt.userID, http.MethodGet, tt.path, "")
		if rec.Code != tt.status || !strings.HasPrefix(rec.Header().Get("Content-Type"), "application/json") || a.message(rec.Body.Bytes()) != tt.message {
			t.Errorf("%s: %d %q %s, want %d %q as JSON", tt.label, rec.Code, rec.Header().Get("Content-Type"), rec.Body, tt.status, tt.message)
		}
	}
	if slices.Contains(a.mr.Keys(), "rate:rl:export:"+strconv.FormatInt(outsider, 10)) {
		t.Error("the outsider's 404 was counted")
	}
}
