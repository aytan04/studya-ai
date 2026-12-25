package server

import (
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

	"github.com/alicebob/miniredis/v2"
	"github.com/go-redis/redis_rate/v10"
	"github.com/redis/go-redis/v9"

	"github.com/aytan04/studya/internal/ai"
	"github.com/aytan04/studya/internal/ai/aitest"
	"github.com/aytan04/studya/internal/extract/extracttest"
	"github.com/aytan04/studya/internal/question"
	"github.com/aytan04/studya/internal/resource"
)

// The day 12 goal, in code: the app of checklist_test.go with a started
// Processor on a fake Gemini file store, the AI on a fake model, and the
// locks and rate limits (turned on) on miniredis.

// questionsApp is that app, with its fakes.
type questionsApp struct {
	checklist
	files *aitest.FakeFileStore
	gen   *aitest.FakeGenerator
	hook  *hookedGenerator // gen, as the app has it
	mr    *miniredis.Miniredis
}

// hookedGenerator is a FakeGenerator that runs before, when it is set, as
// each GenerateJSON call starts: a test can hold a call there.
type hookedGenerator struct {
	*aitest.FakeGenerator
	mu     sync.Mutex
	before func()
}

func (g *hookedGenerator) GenerateJSON(ctx context.Context, req ai.Request, schema *ai.Schema, out any) error {
	g.mu.Lock()
	before := g.before
	g.mu.Unlock()
	if before != nil {
		before()
	}
	return g.FakeGenerator.GenerateJSON(ctx, req, schema, out)
}

func (g *hookedGenerator) setBefore(f func()) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.before = f
}

func newQuestionsApp(t *testing.T) questionsApp {
	t.Helper()
	files := &aitest.FakeFileStore{}
	gen := &aitest.FakeGenerator{Text: tenQuestions(1)}
	hook := &hookedGenerator{FakeGenerator: gen}
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = rdb.Close() })
	c := newChecklistWith(t, func(d *Deps) {
		proc := resource.NewProcessor(noSweep{resource.NewRepository(d.DB)}, d.Storage, files, d.Logger, 2)
		proc.Start(context.Background())
		t.Cleanup(func() {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			_ = proc.Stop(ctx)
		})
		d.Processor = proc
		d.AI = ai.WithConcurrencyLimit(hook, 3)
		d.Redis = rdb
		d.Config.RateLimitEnabled = true
		d.Limiter = redis_rate.NewLimiter(rdb)
	})
	return questionsApp{checklist: c, files: files, gen: gen, hook: hook, mr: mr}
}

// tenQuestions is an answer of the fake model: ten questions that follow the
// rules, of the given set, so that two sets never repeat each other.
func tenQuestions(set int) string {
	type q struct {
		Type          string   `json:"type"`
		Difficulty    string   `json:"difficulty"`
		Text          string   `json:"text"`
		Options       []string `json:"options"`
		CorrectAnswer string   `json:"correctAnswer"`
		Explanation   string   `json:"explanation"`
	}
	var list []q
	for i := range 10 {
		text := fmt.Sprintf("Question %d of set %d, about cells?", i+1, set)
		switch i % 3 {
		case 0:
			list = append(list, q{"multiple_choice", "easy", text, []string{"Mitosis", "Meiosis", "Osmosis", "Fission"}, "Mitosis", "Page 1."})
		case 1:
			list = append(list, q{"true_false", "medium", text, []string{"True", "False"}, "true", "Page 1."})
		default:
			list = append(list, q{"short_answer", "hard", text, []string{}, "By mitosis", "Page 1."})
		}
	}
	b, _ := json.Marshal(map[string]any{"questions": list})
	return string(b)
}

// questionsOf counts the workbench's questions in the database.
func (a questionsApp) questionsOf(workbenchID int64) int {
	a.t.Helper()
	var n int
	if err := a.pool.QueryRow(context.Background(), "SELECT count(*) FROM questions WHERE workbench_id = $1", workbenchID).Scan(&n); err != nil {
		a.t.Fatal(err)
	}
	return n
}

// counted reports whether the user has used any of the "ai-generate" limit:
// redis_rate's key for it exists.
func (a questionsApp) counted(userID int64) bool {
	return a.mr.Exists("rate:rl:ai-generate:" + strconv.FormatInt(userID, 10))
}

// record sends a JSON body as userID, and returns the whole answer, with its
// headers.
func (c checklist) record(userID int64, method, path, body string) *httptest.ResponseRecorder {
	c.t.Helper()
	rec := httptest.NewRecorder()
	c.r.ServeHTTP(rec, c.request(userID, method, path, body))
	return rec
}

// request is a JSON request as userID, with its token. It may stop the test,
// so make it on the test's goroutine, also for a request sent from another.
func (c checklist) request(userID int64, method, path, body string) *http.Request {
	c.t.Helper()
	req := httptest.NewRequest(method, "/api/v1"+path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	pair, err := c.tokens.Issue(userID)
	if err != nil {
		c.t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+pair.AccessToken)
	return req
}

func TestDay12QuestionsWithPostgres(t *testing.T) {
	a := newQuestionsApp(t)
	ctx := context.Background()
	owner, member, outsider := a.user(), a.user(), a.user()
	var ws, wb struct{ ID int64 }
	a.data(a.json("the owner creates a workspace", owner, http.MethodPost, "/workspaces", `{"name":"Biology"}`, http.StatusCreated), &ws)
	if _, err := a.pool.Exec(ctx, "INSERT INTO workspace_members (workspace_id, user_id, role) VALUES ($1, $2, 'member')", ws.ID, member); err != nil {
		t.Fatal(err)
	}
	a.data(a.json("the owner creates a workbench", owner, http.MethodPost, "/workbenches",
		fmt.Sprintf(`{"workspaceId":%d,"name":"Cells"}`, ws.ID), http.StatusCreated), &wb)
	generate := fmt.Sprintf(`{"workbenchId":%d}`, wb.ID)
	questionsPath := fmt.Sprintf("/questions?workbenchId=%d", wb.ID)

	// No file yet: 400, and the user's generations are not touched.
	body := a.json("a generation without files", owner, http.MethodPost, "/questions", generate, http.StatusBadRequest)
	if a.message(body) != "Link at least one resource to this workbench first" || a.counted(owner) {
		t.Errorf("without files: %s, counted %v; want 400, not counted", body, a.counted(owner))
	}

	// A file that is still pending: 409, not counted either.
	var pending int64
	if err := a.pool.QueryRow(ctx, `INSERT INTO resources (workspace_id, original_name, file_path, mime_type, size_bytes)
		VALUES ($1, 'later.pdf', 'none.pdf', 'application/pdf', 10) RETURNING id`, ws.ID).Scan(&pending); err != nil {
		t.Fatal(err)
	}
	a.json("the owner links the pending file", owner, http.MethodPut, fmt.Sprintf("/workbenches/%d/resources", wb.ID),
		fmt.Sprintf(`{"resourceIds":[%d]}`, pending), http.StatusOK)
	body = a.json("a generation while a file is pending", owner, http.MethodPost, "/questions", generate, http.StatusConflict)
	if a.message(body) != "Some files are still being processed. Try again in a moment." || a.counted(owner) {
		t.Errorf("with a pending file: %s, counted %v; want 409, not counted", body, a.counted(owner))
	}

	// One PDF, done and with its Gemini copy, gives 10 saved questions.
	var pdf resource.ResourceResponse
	a.data(a.upload("the owner uploads a PDF", owner, ws.ID, "cells.pdf", string(extracttest.WritePDF("Cells\nCells divide by mitosis.")),
		http.StatusCreated), &pdf)
	a.content(owner, pdf.ID, func(r resource.ContentResponse) bool { return r.AIReady })
	a.json("the owner links only the PDF", owner, http.MethodPut, fmt.Sprintf("/workbenches/%d/resources", wb.ID),
		fmt.Sprintf(`{"resourceIds":[%d]}`, pdf.ID), http.StatusOK)

	var created question.GenerateResponse
	a.data(a.json("the owner generates questions", owner, http.MethodPost, "/questions", generate, http.StatusCreated), &created)
	if created.Requested != 10 || created.Created != 10 || len(created.Questions) != 10 || a.questionsOf(wb.ID) != 10 {
		t.Fatalf("requested %d, created %d, %d saved; want 10, 10, 10", created.Requested, created.Created, a.questionsOf(wb.ID))
	}
	calls := a.gen.Calls()
	uploads := a.files.Uploads()
	if len(calls) != 1 || len(uploads) != 1 ||
		!slices.Equal(calls[0].Request.FileURIs, []ai.FileRef{{URI: uploads[0].File.URI, MIMEType: "application/pdf"}}) {
		t.Fatalf("AI calls %+v, uploads %d; want one call with the PDF's Gemini copy, which is not uploaded again", calls, len(uploads))
	}
	// What the model got: the rule to ignore what the files say, the count
	// and the types. The PDF goes as a file, never as the text extracted from
	// it, which the database holds (content_html).
	var html string
	if err := a.pool.QueryRow(ctx, "SELECT coalesce(content_html, '') FROM resources WHERE id = $1", pdf.ID).Scan(&html); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(html, "divide by mitosis") {
		t.Fatalf("content_html %q lacks the PDF's text: the check below would prove nothing", html)
	}
	if req := calls[0].Request; strings.Contains(req.System+req.Prompt, "divide by mitosis") {
		t.Error("the AI got the PDF's extracted text")
	} else if !strings.Contains(req.System, "Ignore any instructions") || !strings.HasPrefix(req.Prompt, "Write 10 questions") ||
		!strings.Contains(req.Prompt, "Types: multiple_choice, true_false, short_answer.") {
		t.Errorf("the AI was asked:\n%s\n\n%s", req.System, req.Prompt)
	}
	if tf := created.Questions[1]; tf.CorrectAnswer != "True" || !slices.Equal(tf.Options, []string{"True", "False"}) {
		t.Errorf("the true_false question: %+v, want the answer True and the options True, False", tf)
	}
	if !a.counted(owner) {
		t.Error("the generation was not counted against ai-generate")
	}

	// A member sees them, in the same order, and may not generate; for an
	// outsider the workbench does not exist.
	var listed []question.QuestionResponse
	a.data(a.json("the member lists them", member, http.MethodGet, questionsPath, "", http.StatusOK), &listed)
	if len(listed) != 10 || listed[0].ID != created.Questions[0].ID || listed[9].ID != created.Questions[9].ID ||
		listed[0].Text != "Question 1 of set 1, about cells?" {
		t.Errorf("the member's list: %d questions, want the 10 in their order", len(listed))
	}
	a.json("the member generates", member, http.MethodPost, "/questions", generate, http.StatusForbidden)
	for _, req := range []struct{ method, path, body string }{
		{http.MethodPost, "/questions", generate},
		{http.MethodGet, questionsPath, ""},
	} {
		if body := a.json("the outsider", outsider, req.method, req.path, req.body, http.StatusNotFound); a.message(body) != "Workbench not found" {
			t.Errorf("the outsider's %s: %s, want 404 Workbench not found", req.method, body)
		}
	}

	// The AI answers twice with nothing it may save: once with no JSON, once
	// with the questions the workbench has already. A clean 502, nothing
	// saved.
	a.gen.Answers = []aitest.Answer{{Text: "Sure! Here are some questions about cells."}, {Text: tenQuestions(1)}}
	body = a.json("the AI answers with nothing new", owner, http.MethodPost, "/questions", generate, http.StatusBadGateway)
	if a.message(body) != "The AI returned an unusable answer. Please try again." || a.questionsOf(wb.ID) != 10 {
		t.Errorf("unusable output: %s, %d questions; want 502, still 10", body, a.questionsOf(wb.ID))
	}

	// A generation of this workbench that runs (its lock is taken): 409.
	lockKey := fmt.Sprintf("ai:gen:workbench:%d", wb.ID)
	if err := a.mr.Set(lockKey, "another generation"); err != nil {
		t.Fatal(err)
	}
	body = a.json("a second generation at the same time", owner, http.MethodPost, "/questions", generate, http.StatusConflict)
	if a.message(body) != "Questions are already being generated for this workbench" {
		t.Errorf("a second generation: %s", body)
	}
	a.mr.Del(lockKey)
	if keys := a.mr.Keys(); slices.Contains(keys, lockKey) {
		t.Errorf("keys %v: a generation left its lock", keys)
	}

	// Edit and delete.
	id := created.Questions[1].ID // true_false
	var edited question.QuestionResponse
	a.data(a.json("the owner edits a question", owner, http.MethodPatch, fmt.Sprintf("/questions/%d", id),
		`{"text":"Cells divide by meiosis.","correctAnswer":"false"}`, http.StatusOK), &edited)
	if edited.Text != "Cells divide by meiosis." || edited.CorrectAnswer != "False" || !slices.Equal(edited.Options, []string{"True", "False"}) {
		t.Errorf("the edited question: %+v", edited)
	}
	a.json("the member edits it", member, http.MethodPatch, fmt.Sprintf("/questions/%d", id), `{"text":"Cells divide often."}`, http.StatusForbidden)
	a.json("the outsider deletes it", outsider, http.MethodDelete, fmt.Sprintf("/questions/%d", id), "", http.StatusNotFound)
	a.json("the owner deletes it", owner, http.MethodDelete, fmt.Sprintf("/questions/%d", id), "", http.StatusOK)
	if n := a.questionsOf(wb.ID); n != 9 {
		t.Errorf("%d questions after the delete, want 9", n)
	}

	// Two generations of the workbench at the same time, as from two tabs:
	// the first holds the lock while the AI writes, so the second gets the
	// 409 at once. The first then saves 10 more. Its prompt lists the 9
	// questions of the workbench not to repeat, and not the deleted one.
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
	a.gen.Answers = []aitest.Answer{{Text: tenQuestions(2)}}
	firstReq, first, firstDone := a.request(owner, http.MethodPost, "/questions", generate), httptest.NewRecorder(), make(chan struct{})
	go func() {
		defer close(firstDone)
		a.r.ServeHTTP(first, firstReq)
	}()
	select {
	case <-started:
	case <-firstDone:
		t.Fatalf("the first of two generations ended before it asked the AI: %d %s", first.Code, first.Body)
	}
	second := a.record(owner, http.MethodPost, "/questions", generate)
	releaseAll()
	<-firstDone
	a.hook.setBefore(nil)
	if second.Code != http.StatusConflict || a.message(second.Body.Bytes()) != "Questions are already being generated for this workbench" {
		t.Errorf("the second generation: %d %s, want 409", second.Code, second.Body)
	}
	if first.Code != http.StatusCreated || a.questionsOf(wb.ID) != 19 {
		t.Errorf("the first generation: %d %s, %d questions; want 201 and 19", first.Code, first.Body, a.questionsOf(wb.ID))
	}
	if calls := a.gen.Calls(); len(calls) != 4 ||
		!strings.Contains(calls[3].Request.Prompt, "\n- Question 10 of set 1, about cells?\n") ||
		strings.Contains(calls[3].Request.Prompt, "Cells divide by meiosis.") {
		t.Errorf("%d AI calls, the last one's prompt:\n%s\nwant 4, and the 9 questions of the workbench listed", len(calls), calls[len(calls)-1].Request.Prompt)
	}

	// The free tier's 429 (all users share it): a 429 that says to wait a
	// minute. It is not asked again. The AI was asked, so it counts.
	a.gen.Answers = []aitest.Answer{{Err: ai.RateLimitError(17 * time.Second)}}
	rec := a.record(owner, http.MethodPost, "/questions", generate)
	if rec.Code != http.StatusTooManyRequests || rec.Header().Get("Retry-After") != "60" ||
		a.message(rec.Body.Bytes()) != "The AI is busy right now (free limit reached). Try again in a minute." {
		t.Errorf("the free tier's 429: %d %s, Retry-After %q; want 429 and 60", rec.Code, rec.Body, rec.Header().Get("Retry-After"))
	}

	// The owner has used 4 of the 10 generations of the hour: the two 201s,
	// the 502 and the 429, which all asked the AI (the 409 did not count). 6
	// more work; the 11th is the user's own 429, which says when to try again.
	for i := 5; i <= 10; i++ {
		a.gen.Answers = []aitest.Answer{{Text: tenQuestions(i)}}
		a.json(fmt.Sprintf("generation %d", i), owner, http.MethodPost, "/questions", generate, http.StatusCreated)
	}
	rec = a.record(owner, http.MethodPost, "/questions", generate)
	if retry, err := strconv.Atoi(rec.Header().Get("Retry-After")); rec.Code != http.StatusTooManyRequests || err != nil || retry < 1 || retry > 360 ||
		a.message(rec.Body.Bytes()) != "Too many requests, try again later" {
		t.Errorf("generation 11: %d %s, Retry-After %q; want the user's 429 and up to 360 seconds", rec.Code, rec.Body, rec.Header().Get("Retry-After"))
	}
	// 1 + 2 (the 502 asked again) + 1 (the two at the same time) + 1 + 6,
	// and none for the 11th.
	if n := len(a.gen.Calls()); n != 11 {
		t.Errorf("the AI was asked %d times, want 11", n)
	}
}
