package question

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/aytan04/studya/internal/ai"
	"github.com/aytan04/studya/internal/ai/aitest"
	"github.com/aytan04/studya/internal/db"
	"github.com/aytan04/studya/internal/resource"
	"github.com/aytan04/studya/internal/response"
	"github.com/aytan04/studya/internal/workbench"
	"github.com/aytan04/studya/internal/workspace"
)

// The fakes of the service tests: one workspace (7) with its users and
// workbenches, in memory.

const (
	owner    int64 = 1
	editor   int64 = 2
	member   int64 = 3
	outsider int64 = 4

	bench      int64 = 10 // a workbench of workspace 7
	otherBench int64 = 11 // another one
)

// fakeRepo is the Repository in memory.
type fakeRepo struct {
	mu        sync.Mutex
	roles     map[int64]workspace.Role      // the members of workspace 7, by user id
	benches   map[int64]bool                // the workbenches of workspace 7
	files     map[int64][]resource.Resource // the linked files, by workbench
	questions map[int64]db.Question         // by id
	nextID    int64
	fail      map[string]error // a method that fails, and its error
	calls     []string         // the methods called, in order
	saveCtx   context.Context  // the context CreateMany got
	saveErr   error            // that context's Err when CreateMany ran
}

func newFakeRepo() *fakeRepo {
	return &fakeRepo{
		roles:     map[int64]workspace.Role{owner: workspace.RoleOwner, editor: workspace.RoleEditor, member: workspace.RoleMember},
		benches:   map[int64]bool{bench: true, otherBench: true},
		files:     map[int64][]resource.Resource{},
		questions: map[int64]db.Question{},
		nextID:    100,
		fail:      map[string]error{},
	}
}

// called records a call of the method name, and returns its error, if any.
func (f *fakeRepo) called(name string) error {
	f.calls = append(f.calls, name)
	return f.fail[name]
}

func (f *fakeRepo) GetWorkbenchForUser(_ context.Context, workbenchID, userID int64) (db.GetWorkbenchForUserRow, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.called("GetWorkbenchForUser"); err != nil {
		return db.GetWorkbenchForUserRow{}, err
	}
	role, ok := f.roles[userID]
	if !ok || !f.benches[workbenchID] {
		return db.GetWorkbenchForUserRow{}, workbench.ErrNotFound
	}
	return db.GetWorkbenchForUserRow{ID: workbenchID, WorkspaceID: 7, Name: "Biology", Role: string(role)}, nil
}

func (f *fakeRepo) ListFilesForAI(_ context.Context, workbenchID int64) ([]resource.Resource, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.called("ListFilesForAI"); err != nil {
		return nil, err
	}
	return slices.Clone(f.files[workbenchID]), nil
}

// ListTexts gives the texts newest first, as the query does.
func (f *fakeRepo) ListTexts(_ context.Context, workbenchID int64) ([]string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.called("ListTexts"); err != nil {
		return nil, err
	}
	list := f.questionsOfLocked(workbenchID)
	texts := make([]string, 0, len(list))
	for i := len(list) - 1; i >= 0; i-- {
		texts = append(texts, list[i].Text)
	}
	return texts, nil
}

// CreateMany inserts the questions, only while the user may edit workspace
// 7, as LockWorkbench checks it.
func (f *fakeRepo) CreateMany(ctx context.Context, workbenchID, workspaceID, userID int64, qs []Question) ([]db.Question, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.saveCtx, f.saveErr = ctx, ctx.Err()
	if err := f.called("CreateMany"); err != nil {
		return nil, err
	}
	if workspaceID != 7 || !f.benches[workbenchID] || !f.roles[userID].Can(workspace.PermEdit) {
		return nil, workbench.ErrNotFound
	}
	rows := make([]db.Question, 0, len(qs))
	for _, q := range qs {
		rows = append(rows, f.insertLocked(workbenchID, q))
	}
	return rows, nil
}

func (f *fakeRepo) List(_ context.Context, workbenchID int64) ([]db.Question, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.called("List"); err != nil {
		return nil, err
	}
	return f.questionsOfLocked(workbenchID), nil
}

func (f *fakeRepo) GetForUser(_ context.Context, id, userID int64) (db.GetQuestionForUserRow, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.called("GetForUser"); err != nil {
		return db.GetQuestionForUserRow{}, err
	}
	q, ok := f.questions[id]
	role, member := f.roles[userID]
	if !ok || !member {
		return db.GetQuestionForUserRow{}, ErrNotFound
	}
	return db.GetQuestionForUserRow{ID: q.ID, WorkbenchID: q.WorkbenchID, Type: q.Type, Difficulty: q.Difficulty, Text: q.Text,
		Options: q.Options, CorrectAnswer: q.CorrectAnswer, Explanation: q.Explanation, CreatedAt: q.CreatedAt, UpdatedAt: q.UpdatedAt,
		WorkspaceID: 7, Role: string(role)}, nil
}

// Update and Delete find the question only while the user may edit, as the
// SQL checks it.
func (f *fakeRepo) Update(_ context.Context, id, userID int64, q Question) (db.Question, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.called("Update"); err != nil {
		return db.Question{}, err
	}
	row, ok := f.questions[id]
	if !ok || !f.roles[userID].Can(workspace.PermEdit) {
		return db.Question{}, ErrNotFound
	}
	row.Type, row.Difficulty, row.Text, row.Options = string(q.Type), q.Difficulty, q.Text, optionsJSON(q.Options)
	row.CorrectAnswer, row.Explanation, row.UpdatedAt = q.CorrectAnswer, q.Explanation, later(row.UpdatedAt)
	f.questions[id] = row
	return row, nil
}

// Replace writes the question in place, only while its updated_at is still
// updatedAt and the user may edit, as the SQL checks it.
func (f *fakeRepo) Replace(ctx context.Context, id, userID int64, updatedAt time.Time, q Question) (db.Question, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.saveCtx, f.saveErr = ctx, ctx.Err()
	if err := f.called("Replace"); err != nil {
		return db.Question{}, err
	}
	row, ok := f.questions[id]
	if !ok || !row.UpdatedAt.Equal(updatedAt) || !f.roles[userID].Can(workspace.PermEdit) {
		return db.Question{}, ErrNotFound
	}
	row.Type, row.Difficulty, row.Text, row.Options = string(q.Type), q.Difficulty, q.Text, optionsJSON(q.Options)
	row.CorrectAnswer, row.Explanation, row.UpdatedAt = q.CorrectAnswer, q.Explanation, later(row.UpdatedAt)
	f.questions[id] = row
	return row, nil
}

// GetWorkbenchForExport finds the workbenches of workspace 7, for its
// members.
func (f *fakeRepo) GetWorkbenchForExport(_ context.Context, workbenchID, userID int64) (db.GetWorkbenchForExportRow, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.called("GetWorkbenchForExport"); err != nil {
		return db.GetWorkbenchForExportRow{}, err
	}
	role, ok := f.roles[userID]
	if !ok || !f.benches[workbenchID] {
		return db.GetWorkbenchForExportRow{}, workbench.ErrNotFound
	}
	return db.GetWorkbenchForExportRow{ID: workbenchID, Name: "Hüceyrə bölünməsi", WorkspaceName: "Biologiya 9-cu sinif", Role: string(role)}, nil
}

// ListForExport gives the first limit questions of the workbench, by id,
// each with how many it has, as the query does.
func (f *fakeRepo) ListForExport(_ context.Context, workbenchID int64, limit int) ([]db.ListQuestionsForExportRow, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.called("ListForExport"); err != nil {
		return nil, err
	}
	all := f.questionsOfLocked(workbenchID)
	rows := []db.ListQuestionsForExportRow{}
	for _, q := range all[:min(limit, len(all))] {
		rows = append(rows, db.ListQuestionsForExportRow{ID: q.ID, WorkbenchID: q.WorkbenchID, Type: q.Type, Difficulty: q.Difficulty,
			Text: q.Text, Options: q.Options, CorrectAnswer: q.CorrectAnswer, Explanation: q.Explanation,
			CreatedAt: q.CreatedAt, UpdatedAt: q.UpdatedAt, Total: int64(len(all))})
	}
	return rows, nil
}

func (f *fakeRepo) Delete(_ context.Context, id, userID int64) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.called("Delete"); err != nil {
		return err
	}
	if _, ok := f.questions[id]; !ok || !f.roles[userID].Can(workspace.PermEdit) {
		return ErrNotFound
	}
	delete(f.questions, id)
	return nil
}

// questionsOf returns the workbench's questions, by id.
func (f *fakeRepo) questionsOf(workbenchID int64) []db.Question {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.questionsOfLocked(workbenchID)
}

func (f *fakeRepo) questionsOfLocked(workbenchID int64) []db.Question {
	list := []db.Question{}
	for _, q := range f.questions {
		if q.WorkbenchID == workbenchID {
			list = append(list, q)
		}
	}
	slices.SortFunc(list, func(a, b db.Question) int { return int(a.ID - b.ID) })
	return list
}

// add stores a question of the workbench, and returns its id.
func (f *fakeRepo) add(workbenchID int64, q Question) int64 {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.insertLocked(workbenchID, q).ID
}

func (f *fakeRepo) insertLocked(workbenchID int64, q Question) db.Question {
	f.nextID++
	now := time.Now()
	row := db.Question{ID: f.nextID, WorkbenchID: workbenchID, Type: string(q.Type), Difficulty: q.Difficulty, Text: q.Text,
		Options: optionsJSON(q.Options), CorrectAnswer: q.CorrectAnswer, Explanation: q.Explanation, CreatedAt: now, UpdatedAt: now}
	f.questions[row.ID] = row
	return row
}

// fakeFiles is the GeminiFiles: every file has a copy, but those in errs.
// It records which files it was asked for, the deadline of the last call's
// context, and the most calls that ran at the same time.
type fakeFiles struct {
	mu       sync.Mutex
	errs     map[int64]error         // the error for a resource id
	delays   map[int64]time.Duration // how long the copy of a resource takes
	asked    []int64
	deadline time.Time
	running  int
	most     int
}

func (f *fakeFiles) EnsureGeminiFile(ctx context.Context, res resource.Resource) (ai.FileRef, error) {
	f.mu.Lock()
	f.asked = append(f.asked, res.ID)
	f.deadline, _ = ctx.Deadline()
	f.running++
	f.most = max(f.most, f.running)
	delay, err := f.delays[res.ID], f.errs[res.ID]
	f.mu.Unlock()
	defer func() {
		f.mu.Lock()
		f.running--
		f.mu.Unlock()
	}()
	if delay > 0 {
		select {
		case <-time.After(delay):
		case <-ctx.Done():
			return ai.FileRef{}, ctx.Err()
		}
	}
	if err != nil {
		return ai.FileRef{}, err
	}
	return refOf(res), nil
}

// refOf is the FileRef that fakeFiles gives for res.
func refOf(res resource.Resource) ai.FileRef {
	return ai.FileRef{URI: fmt.Sprintf("https://gemini.test/files/%d", res.ID), MIMEType: res.MimeType}
}

// fakeLocker is the Locker in memory. attempts counts the calls of Lock,
// locked those that took the lock, and unlocks the locks given back; keys
// and ttls are what each call asked for.
type fakeLocker struct {
	mu       sync.Mutex
	held     map[string]bool
	err      error
	attempts int
	locked   int
	unlocks  int
	keys     []string
	ttls     []time.Duration
}

func (l *fakeLocker) Lock(_ context.Context, key string, ttl time.Duration) (func(), bool, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.attempts++
	l.keys, l.ttls = append(l.keys, key), append(l.ttls, ttl)
	if l.err != nil {
		return nil, false, l.err
	}
	if l.held[key] {
		return nil, false, nil
	}
	l.held[key] = true
	l.locked++
	return func() {
		l.mu.Lock()
		defer l.mu.Unlock()
		delete(l.held, key)
		l.unlocks++
	}, true, nil
}

// fakeCounter counts the requests of the users against one limit, and
// answers err.
type fakeCounter struct {
	mu    sync.Mutex
	users []int64
	err   error
}

func (c *fakeCounter) count(_ context.Context, userID int64) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.users = append(c.users, userID)
	return c.err
}

// spyGenerator is the FakeGenerator, which also records the deadline of each
// GenerateJSON call's context. It runs before, when it is set, as a call
// starts, and after once a call is answered.
type spyGenerator struct {
	*aitest.FakeGenerator
	deadlines []time.Time
	before    func()
	after     func()
}

func (g *spyGenerator) GenerateJSON(ctx context.Context, req ai.Request, schema *ai.Schema, out any) error {
	if g.before != nil {
		g.before()
	}
	deadline, _ := ctx.Deadline()
	g.deadlines = append(g.deadlines, deadline)
	err := g.FakeGenerator.GenerateJSON(ctx, req, schema, out)
	if g.after != nil {
		g.after()
	}
	return err
}

// syncBuffer is a bytes.Buffer that many goroutines may write to: the copies
// log from theirs.
type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

// svcTest is the Service on the fakes above. The workbench bench has one
// linked PDF that is done, and the AI answers every call with ten good
// questions. count counts the generations, regens the regenerations, and
// exports the PDF exports.
type svcTest struct {
	t       *testing.T
	repo    *fakeRepo
	files   *fakeFiles
	gen     *spyGenerator
	locks   *fakeLocker
	count   *fakeCounter
	regens  *fakeCounter
	exports *fakeCounter
	logs    *syncBuffer
	svc     *Service
}

func newSvcTest(t *testing.T) *svcTest {
	t.Helper()
	st := &svcTest{
		t:       t,
		repo:    newFakeRepo(),
		files:   &fakeFiles{},
		gen:     &spyGenerator{FakeGenerator: &aitest.FakeGenerator{Text: answerOf(goodQuestions(1, 10))}},
		locks:   &fakeLocker{held: map[string]bool{}},
		count:   &fakeCounter{},
		regens:  &fakeCounter{},
		exports: &fakeCounter{},
		logs:    &syncBuffer{},
	}
	st.repo.files[bench] = []resource.Resource{pdf(200, "done")}
	st.svc = NewService(st.repo, st.files, st.gen, st.locks, st.limits(), slog.New(slog.NewTextHandler(st.logs, nil)))
	return st
}

// limits are the service's limits on the counters of st.
func (st *svcTest) limits() Limits {
	return Limits{Generate: st.count.count, Regenerate: st.regens.count, Export: st.exports.count}
}

// generate asks for questions of bench as userID, with req's other values.
func (st *svcTest) generate(userID int64, req GenerateRequest) (GenerateResponse, error) {
	if req.WorkbenchID == 0 {
		req.WorkbenchID = bench
	}
	return st.svc.Generate(context.Background(), userID, req)
}

// answers sets the AI's next answers, in order.
func (st *svcTest) answers(answers ...aitest.Answer) {
	st.gen.Answers = answers
}

// wantStoppedBeforeTheLock checks that a generation stopped at its cheap
// checks: no lock was tried, nothing was counted, no copy was made, the AI
// was not asked, and nothing was saved.
func (st *svcTest) wantStoppedBeforeTheLock() {
	st.t.Helper()
	if st.locks.attempts != 0 || len(st.count.users) != 0 || len(st.files.asked) != 0 || len(st.gen.Calls()) != 0 ||
		slices.Contains(st.repo.calls, "CreateMany") {
		st.t.Errorf("locks %d, counted %v, copies %v, AI calls %d, calls %v; want none of them",
			st.locks.attempts, st.count.users, st.files.asked, len(st.gen.Calls()), st.repo.calls)
	}
}

// wantNothingSaved checks that a generation that failed after its lock saved
// nothing, and gave its lock back.
func (st *svcTest) wantNothingSaved() {
	st.t.Helper()
	if n := len(st.repo.questionsOf(bench)); n != 0 || slices.Contains(st.repo.calls, "CreateMany") {
		st.t.Errorf("%d questions saved (calls %v), want none", n, st.repo.calls)
	}
	if st.locks.locked != 1 || st.locks.unlocks != 1 {
		st.t.Errorf("%d locks taken, %d given back; want the one lock given back", st.locks.locked, st.locks.unlocks)
	}
}

// wantError fails the test unless err is an AppError with this status and
// message, and returns it.
func wantError(t *testing.T, err error, status int, message string) *response.AppError {
	t.Helper()
	e := response.FromError(err)
	if err == nil || e.Status != status || e.Message != message {
		t.Errorf("err = %v (%d %q), want %d %q", err, e.Status, e.Message, status, message)
	}
	return e
}

// pdf is a linked PDF with this id and extraction status.
func pdf(id int64, status string) resource.Resource {
	return resource.Resource{ID: id, WorkspaceID: 7, FilePath: fmt.Sprintf("7/%d.pdf", id), MimeType: "application/pdf",
		SizeBytes: 1000, ExtractionStatus: status}
}

// image is a linked PNG: its extraction is 'skipped'.
func image(id int64) resource.Resource {
	return resource.Resource{ID: id, WorkspaceID: 7, FilePath: fmt.Sprintf("7/%d.png", id), MimeType: "image/png",
		SizeBytes: 1000, ExtractionStatus: "skipped"}
}

// pdfs is n PDFs with this status, from the id first on.
func pdfs(n int, status string, first int64) []resource.Resource {
	list := make([]resource.Resource, 0, n)
	for i := range int64(n) {
		list = append(list, pdf(first+i, status))
	}
	return list
}

// goodQuestions returns n questions that follow the rules, numbered from
// first on, of the three types in turn, as Normalize leaves them.
func goodQuestions(first, n int) []Question {
	qs := make([]Question, 0, n)
	for i := first; i < first+n; i++ {
		text := fmt.Sprintf("Question %d about cells?", i)
		switch (i - 1) % 3 {
		case 0:
			qs = append(qs, Question{Type: MultipleChoice, Difficulty: "easy", Text: text,
				Options: []string{"Mitosis", "Meiosis", "Osmosis", "Fission"}, CorrectAnswer: "Mitosis", Explanation: "Chapter 1 says so."})
		case 1:
			qs = append(qs, Question{Type: TrueFalse, Difficulty: "medium", Text: text, Options: []string{"True", "False"},
				CorrectAnswer: "False", Explanation: "Chapter 2 says so."})
		default:
			qs = append(qs, Question{Type: ShortAnswer, Difficulty: "hard", Text: text, Options: []string{},
				CorrectAnswer: "The nucleus", Explanation: "Chapter 3 says so."})
		}
	}
	return qs
}

// answerOf is the AI's JSON answer with these questions.
func answerOf(qs []Question) string {
	b, err := json.Marshal(answer{Questions: qs})
	if err != nil {
		panic(err)
	}
	return string(b)
}

// broken is a question the AI wrote that breaks a rule: its text is too
// short.
func broken(n int) Question {
	return Question{Type: ShortAnswer, Difficulty: "easy", Text: fmt.Sprintf("Q%d?", n), CorrectAnswer: "Yes"}
}

// later is the updated_at of a row that changes now: always after t, as in
// Postgres. Two calls of time.Now in a row may give the same time.
func later(t time.Time) time.Time {
	if now := time.Now(); now.After(t) {
		return now
	}
	return t.Add(time.Microsecond)
}

// question returns the question with this id, as it is saved now.
func (f *fakeRepo) question(id int64) db.Question {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.questions[id]
}

// setRole gives the user role in workspace 7; "" takes them out of it.
func (f *fakeRepo) setRole(userID int64, role workspace.Role) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if role == "" {
		delete(f.roles, userID)
		return
	}
	f.roles[userID] = role
}
