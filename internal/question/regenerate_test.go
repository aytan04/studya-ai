package question

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aytan04/studya/internal/ai"
	"github.com/aytan04/studya/internal/ai/aierr"
	"github.com/aytan04/studya/internal/ai/aitest"
	"github.com/aytan04/studya/internal/db"
	"github.com/aytan04/studya/internal/resource"
	"github.com/aytan04/studya/internal/response"
	"github.com/aytan04/studya/internal/workspace"
)

// The question that the regeneration tests replace, the two others of its
// workbench, and the new question that the AI writes.
var (
	oldQuestion = Question{Type: MultipleChoice, Difficulty: "medium", Text: "Hüceyrə necə bölünür?",
		Options: []string{"Mitoz", "Meyoz", "Osmos", "Diffuziya"}, CorrectAnswer: "Mitoz", Explanation: "Birinci fəsil."}
	firstOther = Question{Type: ShortAnswer, Difficulty: "easy", Text: "Hansı orqanoid hüceyrəyə enerji verir?",
		Options: []string{}, CorrectAnswer: "Mitoxondri"}
	lastOther = Question{Type: TrueFalse, Difficulty: "hard", Text: "Bakı Azərbaycanın paytaxtıdır.",
		Options: []string{"True", "False"}, CorrectAnswer: "True"}
	newQuestion = Question{Type: MultipleChoice, Difficulty: "medium", Text: "Mitozdan sonra neçə hüceyrə olur?",
		Options: []string{"İki", "Dörd", "Bir", "Səkkiz"}, CorrectAnswer: "İki", Explanation: "İkinci fəsil."}
)

const msgChanged = "This question was changed while it was being regenerated. Please try again."

// regenTest is a svcTest whose workbench holds three questions, in this
// order: firstOther, oldQuestion (the one to regenerate) and lastOther. The
// AI answers every call with newQuestion.
type regenTest struct {
	*svcTest
	id  int64       // oldQuestion's
	old db.Question // oldQuestion as it was saved
}

func newRegenTest(t *testing.T) regenTest {
	t.Helper()
	st := newSvcTest(t)
	st.repo.add(bench, firstOther)
	id := st.repo.add(bench, oldQuestion)
	st.repo.add(bench, lastOther)
	st.gen.Text = answerOf([]Question{newQuestion})
	return regenTest{svcTest: st, id: id, old: st.repo.question(id)}
}

// regenerate regenerates oldQuestion as userID.
func (rt regenTest) regenerate(userID int64, req RegenerateRequest) (QuestionResponse, error) {
	return rt.svc.Regenerate(context.Background(), userID, rt.id, req)
}

// wantOldKept checks that oldQuestion is still exactly as it was saved.
func (rt regenTest) wantOldKept() {
	rt.t.Helper()
	if got := rt.repo.question(rt.id); !reflect.DeepEqual(got, rt.old) {
		rt.t.Errorf("the question changed:\n%+v\nwant it as it was:\n%+v", got, rt.old)
	}
}

// wantStoppedBeforeTheLock checks that a regeneration stopped at its cheap
// checks: no lock was tried, nothing was counted, no copy was made, the AI
// was not asked, and the question is as it was.
func (rt regenTest) wantStoppedBeforeTheLock() {
	rt.t.Helper()
	if rt.locks.attempts != 0 || len(rt.regens.users) != 0 || len(rt.files.asked) != 0 || len(rt.gen.Calls()) != 0 {
		rt.t.Errorf("locks %d, counted %v, copies %v, AI calls %d; want none of them",
			rt.locks.attempts, rt.regens.users, rt.files.asked, len(rt.gen.Calls()))
	}
	rt.wantOldKept()
}

// The AI's new question takes the old one's place: the same id, in the same
// place among the workbench's questions, with the old one's type and
// difficulty. The AI is asked once, for one question, with the old question
// to replace, in its language, and the workbench's questions not to repeat,
// the old one first. The lock of the question is taken for 2 minutes and
// given back, the user's regeneration is counted once, and the log has the
// tokens but no text.
func TestRegenerateReplacesTheQuestionInPlace(t *testing.T) {
	rt := newRegenTest(t)
	rt.gen.Answers = []aitest.Answer{{Text: answerOf([]Question{newQuestion}), Usage: ai.Usage{InputTokens: 1500, OutputTokens: 90, ThinkingTokens: 10}}}
	got, err := rt.regenerate(editor, RegenerateRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if got.ID != rt.id || got.WorkbenchID != bench || got.Type != "multiple_choice" || got.Difficulty != "medium" ||
		got.Text != newQuestion.Text || !slices.Equal(got.Options, newQuestion.Options) || got.CorrectAnswer != "İki" ||
		got.Explanation != newQuestion.Explanation || !got.CreatedAt.Equal(rt.old.CreatedAt.UTC()) || !got.UpdatedAt.After(rt.old.UpdatedAt) {
		t.Errorf("Regenerate = %+v", got)
	}
	saved := rt.repo.questionsOf(bench)
	if len(saved) != 3 || saved[0].Text != firstOther.Text || saved[1].ID != rt.id || saved[1].Text != newQuestion.Text ||
		saved[2].Text != lastOther.Text {
		t.Errorf("the workbench holds %d questions, the second %d %q; want 3, the new one in the old one's place", len(saved), saved[1].ID, saved[1].Text)
	}

	calls := rt.gen.Calls()
	if len(calls) != 1 {
		t.Fatalf("%d AI calls, want 1", len(calls))
	}
	req := calls[0].Request
	for _, want := range []string{
		"Write 1 question about the attached materials.\n",
		"Type: multiple_choice only.\n",
		"Difficulty: medium. Every question is medium.\n",
		"Language: the language of the old question below.\n",
		"Replace this question with a NEW one. It may test another idea from the materials, or the same idea in a clearly different way.\n" +
			"Old question:\n\"\"\"\nHüceyrə necə bölünür?\n\"\"\"\n",
		"Do not repeat these questions:\n- Hüceyrə necə bölünür?\n- Bakı Azərbaycanın paytaxtıdır.\n- Hansı orqanoid hüceyrəyə enerji verir?\n",
	} {
		if !strings.Contains(req.Prompt, want) {
			t.Errorf("the prompt lacks %q:\n%s", want, req.Prompt)
		}
	}
	if strings.Contains(req.Prompt, "Teacher's extra wishes") || strings.Contains(req.Prompt, "language of the materials") {
		t.Errorf("the prompt holds wishes, or the materials' language:\n%s", req.Prompt)
	}
	if req.System != systemInstruction || !slices.Equal(req.FileURIs, []ai.FileRef{refOf(pdf(200, "done"))}) || req.Usage == nil {
		t.Errorf("the AI was asked %+v", req)
	}
	q := calls[0].Schema.Fields[0].Schema.Items
	if !slices.Equal(q.Fields[0].Schema.Enum, []string{"multiple_choice"}) || !slices.Equal(q.Fields[1].Schema.Enum, []string{"medium"}) {
		t.Errorf("the schema allows the types %v and difficulties %v; want only the old question's", q.Fields[0].Schema.Enum, q.Fields[1].Schema.Enum)
	}

	if want := []string{fmt.Sprintf("ai:regen:question:%d", rt.id)}; !slices.Equal(rt.locks.keys, want) ||
		!slices.Equal(rt.locks.ttls, []time.Duration{2 * time.Minute}) || rt.locks.unlocks != 1 {
		t.Errorf("locks %v for %v, %d given back; want %v for 2 minutes, given back", rt.locks.keys, rt.locks.ttls, rt.locks.unlocks, want)
	}
	if !slices.Equal(rt.regens.users, []int64{editor}) || len(rt.count.users) != 0 || len(rt.exports.users) != 0 {
		t.Errorf("counted %v regenerations, %v generations, %v exports; want only the editor's regeneration",
			rt.regens.users, rt.count.users, rt.exports.users)
	}

	logs := rt.logs.String()
	if want := fmt.Sprintf(`msg="question regenerated" question_id=%d workbench_id=10 files=1 written=1 dropped=map[] unusable_answers=0 `+
		`retried=false retry_skipped=false input_tokens=1500 output_tokens=90 thinking_tokens=10 duration=`, rt.id); !strings.Contains(logs, want) {
		t.Errorf("the log lacks %q:\n%s", want, logs)
	}
	for _, secret := range []string{"Hüceyrə", "Mitoz", "İki", "Write 1 question"} {
		if strings.Contains(logs, secret) {
			t.Errorf("the log holds %q:\n%s", secret, logs)
		}
	}

	// The owner may regenerate too.
	another := newQuestion
	another.Text = "Mitoz neçə mərhələdən ibarətdir?"
	rt.gen.Answers = []aitest.Answer{{Text: answerOf([]Question{another})}}
	if got, err := rt.regenerate(owner, RegenerateRequest{}); err != nil || got.ID != rt.id || got.Text != another.Text {
		t.Errorf("the owner: %+v, %v", got, err)
	}
}

// What the request asks for reaches the AI and the question: another type,
// another difficulty, and the teacher's wishes.
func TestRegenerateTakesWhatTheRequestAsks(t *testing.T) {
	rt := newRegenTest(t)
	tf := Question{Type: TrueFalse, Difficulty: "hard", Text: "Mitozdan sonra iki hüceyrə olur.", Options: []string{"True", "False"},
		CorrectAnswer: "true", Explanation: "İkinci fəsil."}
	rt.gen.Text = answerOf([]Question{tf})
	got, err := rt.regenerate(editor, RegenerateRequest{Type: "true_false", Difficulty: "hard", Instructions: "  İkinci fəslə bax.\n"})
	if err != nil {
		t.Fatal(err)
	}
	if got.ID != rt.id || got.Type != "true_false" || got.Difficulty != "hard" || got.CorrectAnswer != "True" ||
		!slices.Equal(got.Options, []string{"True", "False"}) {
		t.Errorf("Regenerate = %+v, want the true_false question, normalized", got)
	}
	if saved := rt.repo.question(rt.id); saved.Type != "true_false" || saved.Difficulty != "hard" || saved.Text != tf.Text {
		t.Errorf("saved %+v, want the true_false question", saved)
	}
	call := rt.gen.Calls()[0]
	for _, want := range []string{"Type: true_false only.\n", "Difficulty: hard. Every question is hard.\n",
		"Teacher's extra wishes (only about the topics or the focus):\n\"\"\"\nİkinci fəslə bax.\n\"\"\"\n"} {
		if !strings.Contains(call.Request.Prompt, want) {
			t.Errorf("the prompt lacks %q:\n%s", want, call.Request.Prompt)
		}
	}
	q := call.Schema.Fields[0].Schema.Items
	if !slices.Equal(q.Fields[0].Schema.Enum, []string{"true_false"}) || !slices.Equal(q.Fields[1].Schema.Enum, []string{"hard"}) {
		t.Errorf("the schema allows %v, %v; want true_false, hard", q.Fields[0].Schema.Enum, q.Fields[1].Schema.Enum)
	}
}

// An answer that cannot be saved is asked for once more; the second answer's
// question is saved. A repeat of the workbench's questions counts as one in
// any case, with or without punctuation, and with ı for I.
func TestRegenerateRetriesOnce(t *testing.T) {
	asMC := func(text string) Question {
		q := newQuestion
		q.Text = text
		return q
	}
	threeOptions := newQuestion
	threeOptions.Options = []string{"İki", "Dörd", "Bir"}
	asTF := newQuestion
	asTF.Type, asTF.Options, asTF.CorrectAnswer = TrueFalse, []string{"True", "False"}, "True"
	tests := []struct {
		name    string
		first   aitest.Answer
		dropped string // the rule in the log; "" for an answer that is not JSON
	}{
		{"the old question again", aitest.Answer{Text: answerOf([]Question{asMC("HÜCEYRƏ NECƏ BÖLÜNÜR")})}, "already_exists:1"},
		{"another question of the workbench, in capitals", aitest.Answer{Text: answerOf([]Question{asMC("BAKI AZƏRBAYCANIN PAYTAXTIDIR?")})}, "already_exists:1"},
		{"a multiple-choice question with 3 options", aitest.Answer{Text: answerOf([]Question{threeOptions})}, "mc_option_count:1"},
		{"a question that is too short", aitest.Answer{Text: answerOf([]Question{asMC("Nə?")})}, "text_length:1"},
		{"a question of another type", aitest.Answer{Text: answerOf([]Question{asTF})}, "type:1"},
		{"an answer that is not JSON", aitest.Answer{Text: "Sorry, I cannot."}, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rt := newRegenTest(t)
			rt.gen.Answers = []aitest.Answer{tt.first, {Text: answerOf([]Question{newQuestion})}}
			got, err := rt.regenerate(editor, RegenerateRequest{})
			if err != nil || got.Text != newQuestion.Text || got.ID != rt.id {
				t.Fatalf("Regenerate = %+v, %v; want the second answer's question", got, err)
			}
			calls := rt.gen.Calls()
			if len(calls) != 2 {
				t.Fatalf("%d AI calls, want 2", len(calls))
			}
			if p := calls[1].Request.Prompt; !strings.HasPrefix(p, "Write 1 question about") || !strings.Contains(p, "Do not repeat these questions:\n- Hüceyrə necə bölünür?\n") {
				t.Errorf("the retry's prompt:\n%s\nwant one question, the old one first not to repeat", p)
			}
			logs := rt.logs.String()
			if !strings.Contains(logs, "retried=true") || !strings.Contains(logs, "dropped=map["+tt.dropped+"]") {
				t.Errorf("the log lacks retried=true and dropped=map[%s]:\n%s", tt.dropped, logs)
			}
			if len(rt.regens.users) != 1 {
				t.Errorf("counted %v, want the regeneration once", rt.regens.users)
			}
		})
	}
}

// Two answers that cannot be saved: 502, and the old question stays exactly
// as it was. There is no third call.
func TestRegenerateGivesUpAfterOneRetry(t *testing.T) {
	rt := newRegenTest(t)
	rt.gen.Answers = []aitest.Answer{
		{Text: answerOf([]Question{broken(1)})},
		{Text: answerOf([]Question{oldQuestion})},
		{Text: answerOf([]Question{newQuestion})}, // never asked for
	}
	_, err := rt.regenerate(editor, RegenerateRequest{})
	wantError(t, err, http.StatusBadGateway, msgUnusable)
	rt.wantOldKept()
	if n := len(rt.gen.Calls()); n != 2 || slices.Contains(rt.repo.calls, "Replace") || rt.locks.unlocks != 1 {
		t.Errorf("%d AI calls, calls %v, %d locks given back; want 2, no save, the lock given back", n, rt.repo.calls, rt.locks.unlocks)
	}
	if logs := rt.logs.String(); !strings.Contains(logs, `msg="question regeneration failed"`) || !strings.Contains(logs, "error_class=invalid_output") {
		t.Errorf("the log lacks the failed regeneration:\n%s", logs)
	}
}

// The child-row check comes first: a member may not regenerate (403); for an
// outsider, or an id that is not there, the question is not found (404).
// Nothing else happens.
func TestRegenerateChecksAccessFirst(t *testing.T) {
	tests := []struct {
		name    string
		userID  int64
		id      func(rt regenTest) int64
		status  int
		message string
	}{
		{"a member", member, func(rt regenTest) int64 { return rt.id }, http.StatusForbidden, "You don't have permission to do this"},
		{"an outsider", outsider, func(rt regenTest) int64 { return rt.id }, http.StatusNotFound, "Question not found"},
		{"a question that is not there", editor, func(rt regenTest) int64 { return rt.id + 1000 }, http.StatusNotFound, "Question not found"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rt := newRegenTest(t)
			_, err := rt.svc.Regenerate(context.Background(), tt.userID, tt.id(rt), RegenerateRequest{})
			wantError(t, err, tt.status, tt.message)
			rt.wantStoppedBeforeTheLock()
		})
	}
}

// The workbench's linked files are checked as for a generation, before the
// lock.
func TestRegenerateChecksTheFiles(t *testing.T) {
	tests := []struct {
		name    string
		files   []resource.Resource
		status  int
		message string
	}{
		{"no linked file", nil, http.StatusBadRequest, "Link at least one resource to this workbench first"},
		{"a file still processing", []resource.Resource{pdf(200, "done"), pdf(201, "processing")}, http.StatusConflict,
			"Some files are still being processed. Try again in a moment."},
		{"only failed files", []resource.Resource{pdf(200, "failed")}, http.StatusBadRequest, "None of the linked files could be read"},
		{"eleven files", pdfs(11, "done", 200), http.StatusBadRequest, "Question generation uses at most 10 files. Unlink some files first."},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rt := newRegenTest(t)
			rt.repo.files[bench] = tt.files
			_, err := rt.regenerate(editor, RegenerateRequest{})
			wantError(t, err, tt.status, tt.message)
			rt.wantStoppedBeforeTheLock()
		})
	}
}

// No file has a copy for the AI: 400, and the AI is not asked.
func TestRegenerateWhenNoFileHasACopy(t *testing.T) {
	rt := newRegenTest(t)
	rt.files.errs = map[int64]error{200: errors.New("Gemini refused the file")}
	_, err := rt.regenerate(editor, RegenerateRequest{})
	wantError(t, err, http.StatusBadRequest, "None of the linked files could be read")
	if len(rt.gen.Calls()) != 0 {
		t.Error("the AI was asked without a file")
	}
	rt.wantOldKept()
}

// One regeneration per question at a time: a second one, as from a double
// click, gets 409 before it is counted. Another question of the workbench,
// and a generation of the workbench, have locks of their own.
func TestRegenerateOneAtATimePerQuestion(t *testing.T) {
	rt := newRegenTest(t)
	rt.locks.held[fmt.Sprintf("ai:regen:question:%d", rt.id)] = true
	_, err := rt.regenerate(editor, RegenerateRequest{})
	wantError(t, err, http.StatusConflict, "This question is already being regenerated")
	if len(rt.regens.users) != 0 || len(rt.files.asked) != 0 || len(rt.gen.Calls()) != 0 {
		t.Errorf("counted %v, copies %v, AI calls %d: want none", rt.regens.users, rt.files.asked, len(rt.gen.Calls()))
	}
	rt.wantOldKept()

	other := rt.repo.questionsOf(bench)[0].ID // firstOther, a short_answer question of easy difficulty
	rt.gen.Text = answerOf([]Question{{Type: ShortAnswer, Difficulty: "easy", Text: "Hüceyrənin mərkəzində nə var?", CorrectAnswer: "Nüvə"}})
	rt.locks.held[generationLockKey(bench)] = true
	if _, err := rt.svc.Regenerate(context.Background(), editor, other, RegenerateRequest{}); err != nil {
		t.Errorf("another question, while the workbench generates: %v", err)
	}
}

// Two regenerations of one question at the same time, as from a double
// click, on the real RedisLocker: the one that takes the lock runs (200),
// and the other gets the 409 at once, without being counted or asking the
// AI.
func TestTwoRegenerationsAtTheSameTime(t *testing.T) {
	rt := newRegenTest(t)
	locker, mr, _ := newTestLocker(t)
	svc := NewService(rt.repo, rt.files, rt.gen, locker, rt.limits(), rt.svc.logger)
	started, release := make(chan struct{}), make(chan struct{})
	releaseAll := sync.OnceFunc(func() { close(release) })
	defer releaseAll()
	var calls atomic.Int32
	rt.gen.before = func() {
		// Only the first call waits: with a lock that lets both through, the
		// second must not wait too, or the test would hang, not fail.
		if calls.Add(1) == 1 {
			close(started)
			<-release // the first regeneration holds the lock, and waits here
		}
	}

	first := make(chan error, 1)
	go func() {
		_, err := svc.Regenerate(context.Background(), editor, rt.id, RegenerateRequest{})
		first <- err
	}()
	select {
	case <-started:
	case err := <-first:
		t.Fatalf("the first regeneration ended before it asked the AI: %v", err)
	}
	_, err := svc.Regenerate(context.Background(), owner, rt.id, RegenerateRequest{})
	wantError(t, err, http.StatusConflict, "This question is already being regenerated")
	releaseAll()
	if err := <-first; err != nil {
		t.Fatalf("the first regeneration: %v", err)
	}
	if got := rt.repo.question(rt.id); got.Text != newQuestion.Text || len(rt.gen.Calls()) != 1 || !slices.Equal(rt.regens.users, []int64{editor}) {
		t.Errorf("the question %q, %d AI calls, counted %v; want the new question, 1 call, only the editor", got.Text, len(rt.gen.Calls()), rt.regens.users)
	}
	if mr.Exists(fmt.Sprintf("ai:regen:question:%d", rt.id)) {
		t.Error("the lock was not given back")
	}
}

// Redis down: no lock, so no regeneration (503), and nothing counted.
func TestRegenerateWhenTheLockFails(t *testing.T) {
	rt := newRegenTest(t)
	rt.locks.err = errors.New("dial tcp: connection refused")
	_, err := rt.regenerate(editor, RegenerateRequest{})
	wantError(t, err, http.StatusServiceUnavailable, "Service temporarily unavailable")
	if len(rt.regens.users) != 0 || len(rt.gen.Calls()) != 0 {
		t.Errorf("counted %v, AI calls %d: want none", rt.regens.users, len(rt.gen.Calls()))
	}
}

// Over the "ai-regenerate" limit: 429, counted once the lock is taken; the
// lock is given back, and the AI is not asked.
func TestRegenerateCountsTheUsersRegenerations(t *testing.T) {
	rt := newRegenTest(t)
	rt.regens.err = &response.AppError{Status: http.StatusTooManyRequests, Message: "Too many requests, try again later", RetryAfter: time.Minute}
	_, err := rt.regenerate(editor, RegenerateRequest{})
	if e := wantError(t, err, http.StatusTooManyRequests, "Too many requests, try again later"); e.RetryAfter != time.Minute {
		t.Errorf("RetryAfter %v, want a minute", e.RetryAfter)
	}
	if rt.locks.locked != 1 || rt.locks.unlocks != 1 || !slices.Equal(rt.regens.users, []int64{editor}) ||
		len(rt.files.asked) != 0 || len(rt.gen.Calls()) != 0 {
		t.Errorf("locked %d, unlocked %d, counted %v, copies %v, AI calls %d; want the lock given back, nothing else",
			rt.locks.locked, rt.locks.unlocks, rt.regens.users, rt.files.asked, len(rt.gen.Calls()))
	}
	rt.wantOldKept()
}

// The AI's errors have the answers of every AI route (aierr.Map), and the
// old question stays.
func TestRegenerateMapsTheAIErrors(t *testing.T) {
	tests := []struct {
		name       string
		err        error
		status     int
		message    string
		retryAfter time.Duration
	}{
		{"no key", ai.ErrNotConfigured, http.StatusServiceUnavailable, msgNoKey, 0},
		{"a 429", ai.RateLimitError(17 * time.Second), http.StatusTooManyRequests, msgBusy, aierr.RetryAfter},
		{"an outage", ai.ErrUnavailable, http.StatusServiceUnavailable, msgUnavailable, 0},
		{"the end of the budget", context.DeadlineExceeded, http.StatusGatewayTimeout, msgTooLong, 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rt := newRegenTest(t)
			rt.gen.Answers = []aitest.Answer{{Err: tt.err}}
			_, err := rt.regenerate(editor, RegenerateRequest{})
			if e := wantError(t, err, tt.status, tt.message); e.RetryAfter != tt.retryAfter {
				t.Errorf("RetryAfter %v, want %v", e.RetryAfter, tt.retryAfter)
			}
			rt.wantOldKept()
			if len(rt.gen.Calls()) != 1 || rt.locks.unlocks != 1 {
				t.Errorf("%d AI calls, %d locks given back; want 1, 1", len(rt.gen.Calls()), rt.locks.unlocks)
			}
		})
	}
}

// While the AI writes, the question may change: an edit (PATCH) wins, and
// the regeneration gets 409; a delete is a 404; a role taken away a 403 or
// a 404. The new question is not saved over any of them.
func TestRegenerateWhenTheQuestionChangesMeanwhile(t *testing.T) {
	edited := Question{Type: ShortAnswer, Difficulty: "easy", Text: "Hüceyrə nədən ibarətdir?", Options: []string{}, CorrectAnswer: "Orqanoidlərdən"}
	tests := []struct {
		name     string
		meantime func(t *testing.T, rt regenTest)
		status   int
		message  string
	}{
		{"an edit", func(t *testing.T, rt regenTest) {
			if _, err := rt.repo.Update(context.Background(), rt.id, owner, edited); err != nil {
				t.Error(err)
			}
		}, http.StatusConflict, msgChanged},
		{"a delete", func(t *testing.T, rt regenTest) {
			if err := rt.repo.Delete(context.Background(), rt.id, owner); err != nil {
				t.Error(err)
			}
		}, http.StatusNotFound, "Question not found"},
		{"the editor becomes a member", func(_ *testing.T, rt regenTest) { rt.repo.setRole(editor, workspace.RoleMember) },
			http.StatusForbidden, "You don't have permission to do this"},
		{"the editor leaves the workspace", func(_ *testing.T, rt regenTest) { rt.repo.setRole(editor, "") },
			http.StatusNotFound, "Question not found"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rt := newRegenTest(t)
			rt.gen.after = func() { tt.meantime(t, rt) }
			_, err := rt.regenerate(editor, RegenerateRequest{})
			wantError(t, err, tt.status, tt.message)
			if got := rt.repo.question(rt.id); got.Text == newQuestion.Text {
				t.Error("the new question was saved")
			}
			if tt.name == "an edit" {
				if got := rt.repo.question(rt.id); got.Text != edited.Text || got.Type != "short_answer" {
					t.Errorf("the question is %+v, want the edit kept", got)
				}
			}
			if logs := rt.logs.String(); !strings.Contains(logs, `msg="question regeneration failed"`) || !strings.Contains(logs, "written=1") {
				t.Errorf("the log lacks the regeneration: its tokens are spent all the same:\n%s", logs)
			}
		})
	}
}

// A client that goes away once the AI has answered still gets the question
// saved: its quota is spent.
func TestRegenerateSavesWhenTheClientHasGone(t *testing.T) {
	rt := newRegenTest(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	rt.gen.after = cancel
	if _, err := rt.svc.Regenerate(ctx, editor, rt.id, RegenerateRequest{}); err != nil {
		t.Fatal(err)
	}
	if rt.repo.saveErr != nil || rt.repo.question(rt.id).Text != newQuestion.Text {
		t.Errorf("the save's context: %v, the question %q; want a live context, the new question", rt.repo.saveErr, rt.repo.question(rt.id).Text)
	}
}

// The copies and the AI's answers share generateBudget; the save has its own
// saveTimeout.
func TestRegenerateHasATimeBudget(t *testing.T) {
	rt := newRegenTest(t)
	start := time.Now()
	if _, err := rt.regenerate(editor, RegenerateRequest{}); err != nil {
		t.Fatal(err)
	}
	for i, deadline := range append([]time.Time{rt.files.deadline}, rt.gen.deadlines...) {
		if left := deadline.Sub(start); left > generateBudget+time.Second || left < generateBudget-5*time.Second {
			t.Errorf("step %d had until %v from the start, want %v", i, left, generateBudget)
		}
	}
	if deadline, ok := rt.repo.saveCtx.Deadline(); !ok || deadline.Sub(start) > saveTimeout+time.Second {
		t.Errorf("the save had until %v (%v), want its own %v", deadline.Sub(start), ok, saveTimeout)
	}
}

// A server without a model: 503, and the question stays.
func TestRegenerateWithoutAModel(t *testing.T) {
	rt := newRegenTest(t)
	svc := NewService(rt.repo, rt.files, nil, rt.locks, rt.limits(), rt.svc.logger)
	_, err := svc.Regenerate(context.Background(), editor, rt.id, RegenerateRequest{})
	wantError(t, err, http.StatusServiceUnavailable, msgNoKey)
	rt.wantOldKept()
}
