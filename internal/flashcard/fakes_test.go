package flashcard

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

// The fakes of the service tests: workspace 7 with its owner, editor and
// member, and workspace 8, which only the owner is in, in memory.

const (
	owner    int64 = 1 // the owner of workspaces 7 and 8
	editor   int64 = 2 // an editor of workspace 7
	member   int64 = 3 // a member of workspace 7
	outsider int64 = 4 // in no workspace

	ws      int64 = 7
	otherWS int64 = 8

	bench      int64 = 10 // a workbench of workspace 7, with one PDF that is done
	otherBench int64 = 11 // a workbench of workspace 8
)

// fakeRepo is the Repository in memory.
type fakeRepo struct {
	mu        sync.Mutex
	roles     map[int64]map[int64]workspace.Role // the members of each workspace, by user id
	benches   map[int64]int64                    // the workspace of each workbench
	links     map[int64][]resource.Resource      // the files linked to each workbench
	resources []resource.Resource                // every resource, by id
	sets      map[int64]db.FlashcardSet
	cards     map[int64]db.Flashcard
	nextID    int64
	fail      map[string]error // a method that fails, and its error
	calls     []string         // the methods called, in order
	saveCtx   context.Context  // the context CreateSet got
	saveErr   error            // that context's Err when CreateSet ran
}

func newFakeRepo() *fakeRepo {
	return &fakeRepo{
		roles: map[int64]map[int64]workspace.Role{
			ws:      {owner: workspace.RoleOwner, editor: workspace.RoleEditor, member: workspace.RoleMember},
			otherWS: {owner: workspace.RoleOwner},
		},
		benches: map[int64]int64{bench: ws, otherBench: otherWS},
		links:   map[int64][]resource.Resource{bench: {pdf(200, ws, "done")}, otherBench: {pdf(300, otherWS, "done")}},
		resources: []resource.Resource{
			pdf(200, ws, "done"), pdf(201, ws, "done"), pdf(202, ws, "processing"), pdf(203, ws, "failed"),
			pdf(204, ws, "failed"), pdf(300, otherWS, "done"),
		},
		sets:   map[int64]db.FlashcardSet{},
		cards:  map[int64]db.Flashcard{},
		nextID: 1000,
		fail:   map[string]error{},
	}
}

// called records a call of the method name, and returns its error, if any.
func (f *fakeRepo) called(name string) error {
	f.calls = append(f.calls, name)
	return f.fail[name]
}

// canEditLocked reports whether the user may edit the set's workspace, as
// the queries check it in SQL.
func (f *fakeRepo) canEditLocked(setID, userID int64) bool {
	s, ok := f.sets[setID]
	return ok && f.roles[s.WorkspaceID][userID].Can(workspace.PermEdit)
}

func (f *fakeRepo) GetMembership(_ context.Context, workspaceID, userID int64) (workspace.Role, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.called("GetMembership"); err != nil {
		return "", err
	}
	role, ok := f.roles[workspaceID][userID]
	if !ok {
		return "", workspace.ErrNotMember
	}
	return role, nil
}

func (f *fakeRepo) GetWorkbenchForUser(_ context.Context, workbenchID, userID int64) (db.GetWorkbenchForUserRow, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.called("GetWorkbenchForUser"); err != nil {
		return db.GetWorkbenchForUserRow{}, err
	}
	workspaceID, ok := f.benches[workbenchID]
	role, member := f.roles[workspaceID][userID]
	if !ok || !member {
		return db.GetWorkbenchForUserRow{}, workbench.ErrNotFound
	}
	return db.GetWorkbenchForUserRow{ID: workbenchID, WorkspaceID: workspaceID, Name: "Cells", Role: string(role)}, nil
}

func (f *fakeRepo) ListWorkbenchFiles(_ context.Context, workbenchID int64) ([]resource.Resource, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.called("ListWorkbenchFiles"); err != nil {
		return nil, err
	}
	return slices.Clone(f.links[workbenchID]), nil
}

// ListResourceFiles gives the workspace's resources among ids, by id, as
// the query does.
func (f *fakeRepo) ListResourceFiles(_ context.Context, workspaceID int64, ids []int64) ([]resource.Resource, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.called("ListResourceFiles"); err != nil {
		return nil, err
	}
	var list []resource.Resource
	for _, r := range f.resources {
		if r.WorkspaceID == workspaceID && slices.Contains(ids, r.ID) {
			list = append(list, r)
		}
	}
	return list, nil
}

// CreateSet saves the set and its cards, only while the user may edit the
// workspace, as CreateFlashcardSet checks it.
func (f *fakeRepo) CreateSet(ctx context.Context, workspaceID, userID int64, title, description string, cards []Card) (db.FlashcardSet, []db.Flashcard, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.saveCtx, f.saveErr = ctx, ctx.Err()
	if err := f.called("CreateSet"); err != nil {
		return db.FlashcardSet{}, nil, err
	}
	if !f.roles[workspaceID][userID].Can(workspace.PermEdit) {
		return db.FlashcardSet{}, nil, workspace.ErrNotFound
	}
	f.nextID++
	now := time.Now()
	set := db.FlashcardSet{ID: f.nextID, WorkspaceID: workspaceID, Title: title, Description: description,
		CreatedByID: &userID, CreatedAt: now, UpdatedAt: now}
	f.sets[set.ID] = set
	rows := make([]db.Flashcard, 0, len(cards))
	for i, c := range cards {
		rows = append(rows, f.insertLocked(set.ID, c, int32(i))) //nolint:gosec // G115: a few cards
	}
	return set, rows, nil
}

func (f *fakeRepo) ListSets(_ context.Context, workspaceID int64) ([]db.ListFlashcardSetsRow, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.called("ListSets"); err != nil {
		return nil, err
	}
	var rows []db.ListFlashcardSetsRow
	for _, s := range f.sets {
		if s.WorkspaceID == workspaceID {
			rows = append(rows, f.rowLocked(s))
		}
	}
	slices.SortFunc(rows, func(a, b db.ListFlashcardSetsRow) int {
		if c := b.UpdatedAt.Compare(a.UpdatedAt); c != 0 {
			return c
		}
		return int(b.ID - a.ID)
	})
	return rows, nil
}

func (f *fakeRepo) GetSetForUser(_ context.Context, id, userID int64) (db.GetFlashcardSetForUserRow, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.called("GetSetForUser"); err != nil {
		return db.GetFlashcardSetForUserRow{}, err
	}
	s, ok := f.sets[id]
	role, member := f.roles[s.WorkspaceID][userID]
	if !ok || !member {
		return db.GetFlashcardSetForUserRow{}, ErrSetNotFound
	}
	r := f.rowLocked(s)
	return db.GetFlashcardSetForUserRow{ID: r.ID, WorkspaceID: r.WorkspaceID, Title: r.Title, Description: r.Description,
		CreatedByID: r.CreatedByID, CreatedAt: r.CreatedAt, UpdatedAt: r.UpdatedAt, Role: string(role), CardCount: r.CardCount}, nil
}

func (f *fakeRepo) Cards(_ context.Context, setID int64) ([]db.Flashcard, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.called("Cards"); err != nil {
		return nil, err
	}
	return f.cardsOfLocked(setID), nil
}

func (f *fakeRepo) UpdateSet(_ context.Context, id, userID int64, title, description string) (db.ListFlashcardSetsRow, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.called("UpdateSet"); err != nil {
		return db.ListFlashcardSetsRow{}, err
	}
	if !f.canEditLocked(id, userID) {
		return db.ListFlashcardSetsRow{}, ErrSetNotFound
	}
	s := f.sets[id]
	s.Title, s.Description, s.UpdatedAt = title, description, later(s.UpdatedAt)
	f.sets[id] = s
	return f.rowLocked(s), nil
}

func (f *fakeRepo) DeleteSet(_ context.Context, id, userID int64) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.called("DeleteSet"); err != nil {
		return err
	}
	if !f.canEditLocked(id, userID) {
		return ErrSetNotFound
	}
	delete(f.sets, id)
	for cardID, c := range f.cards {
		if c.SetID == id {
			delete(f.cards, cardID)
		}
	}
	return nil
}

func (f *fakeRepo) GetCardForUser(_ context.Context, id, userID int64) (db.GetFlashcardForUserRow, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.called("GetCardForUser"); err != nil {
		return db.GetFlashcardForUserRow{}, err
	}
	c, ok := f.cards[id]
	s := f.sets[c.SetID]
	role, member := f.roles[s.WorkspaceID][userID]
	if !ok || !member {
		return db.GetFlashcardForUserRow{}, ErrCardNotFound
	}
	return db.GetFlashcardForUserRow{ID: c.ID, SetID: c.SetID, Front: c.Front, Back: c.Back, Position: c.Position,
		CreatedAt: c.CreatedAt, UpdatedAt: c.UpdatedAt, WorkspaceID: s.WorkspaceID, Role: string(role)}, nil
}

// UpdateCard does what the query's transaction does, in memory.
func (f *fakeRepo) UpdateCard(_ context.Context, setID, cardID, userID int64, c Card, position *int) (db.Flashcard, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.called("UpdateCard"); err != nil {
		return db.Flashcard{}, err
	}
	if !f.canEditLocked(setID, userID) {
		return db.Flashcard{}, ErrSetNotFound
	}
	cards := f.cardsOfLocked(setID)
	if !slices.ContainsFunc(cards, func(x db.Flashcard) bool { return x.ID == cardID }) {
		return db.Flashcard{}, ErrCardNotFound
	}
	if slices.ContainsFunc(cards, func(x db.Flashcard) bool { return x.ID != cardID && textKey(x.Front) == textKey(c.Front) }) {
		return db.Flashcard{}, ErrDuplicateFront
	}
	card := f.cards[cardID]
	card.Front, card.Back, card.UpdatedAt = c.Front, c.Back, later(card.UpdatedAt)
	f.cards[cardID] = card
	if position != nil {
		ids := make([]int64, 0, len(cards))
		for _, x := range cards {
			ids = append(ids, x.ID)
		}
		for i, id := range moveTo(ids, cardID, *position) {
			x := f.cards[id]
			x.Position = int32(i) //nolint:gosec // G115: a few cards
			f.cards[id] = x
		}
	}
	return f.cards[cardID], nil
}

func (f *fakeRepo) DeleteCard(_ context.Context, setID, cardID, userID int64) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.called("DeleteCard"); err != nil {
		return err
	}
	if !f.canEditLocked(setID, userID) {
		return ErrSetNotFound
	}
	if c, ok := f.cards[cardID]; !ok || c.SetID != setID {
		return ErrCardNotFound
	}
	delete(f.cards, cardID)
	return nil
}

// AddCard does what the query's transaction does, in memory.
func (f *fakeRepo) AddCard(_ context.Context, setID, userID int64, c Card) (db.Flashcard, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.called("AddCard"); err != nil {
		return db.Flashcard{}, err
	}
	if !f.canEditLocked(setID, userID) {
		return db.Flashcard{}, ErrSetNotFound
	}
	cards := f.cardsOfLocked(setID)
	if len(cards) >= maxCards {
		return db.Flashcard{}, ErrSetFull
	}
	next := int32(0)
	for _, x := range cards {
		if textKey(x.Front) == textKey(c.Front) {
			return db.Flashcard{}, ErrDuplicateFront
		}
		next = max(next, x.Position+1)
	}
	return f.insertLocked(setID, c, next), nil
}

// add puts n cards at the end of a new set of workspace 7, and returns the
// set's id and the cards' ids, in order.
func (f *fakeRepo) add(n int) (int64, []int64) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.nextID++
	now := time.Now()
	set := db.FlashcardSet{ID: f.nextID, WorkspaceID: ws, Title: "Cell parts", CreatedAt: now, UpdatedAt: now}
	f.sets[set.ID] = set
	var ids []int64
	for i, c := range goodCards(1, n) {
		ids = append(ids, f.insertLocked(set.ID, c, int32(i)).ID) //nolint:gosec // G115: a few cards
	}
	return set.ID, ids
}

func (f *fakeRepo) insertLocked(setID int64, c Card, position int32) db.Flashcard {
	f.nextID++
	now := time.Now()
	row := db.Flashcard{ID: f.nextID, SetID: setID, Front: c.Front, Back: c.Back, Position: position, CreatedAt: now, UpdatedAt: now}
	f.cards[row.ID] = row
	return row
}

// cardsOfLocked are the set's cards, by position, then id.
func (f *fakeRepo) cardsOfLocked(setID int64) []db.Flashcard {
	var list []db.Flashcard
	for _, c := range f.cards {
		if c.SetID == setID {
			list = append(list, c)
		}
	}
	slices.SortFunc(list, func(a, b db.Flashcard) int {
		if a.Position != b.Position {
			return int(a.Position - b.Position)
		}
		return int(a.ID - b.ID)
	})
	return list
}

// cardsOf is cardsOfLocked, for a test.
func (f *fakeRepo) cardsOf(setID int64) []db.Flashcard {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.cardsOfLocked(setID)
}

// setCount is how many sets the repository holds.
func (f *fakeRepo) setCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.sets)
}

func (f *fakeRepo) rowLocked(s db.FlashcardSet) db.ListFlashcardSetsRow {
	return db.ListFlashcardSetsRow{ID: s.ID, WorkspaceID: s.WorkspaceID, Title: s.Title, Description: s.Description,
		CreatedByID: s.CreatedByID, CreatedAt: s.CreatedAt, UpdatedAt: s.UpdatedAt, CardCount: int64(len(f.cardsOfLocked(s.ID)))}
}

// fakeFiles is the GeminiFiles of the tests: the copy of a file is
// refOf(file), after delays[id], or errs[id] instead. It records which
// files were asked for, and the deadline of the last call's context.
type fakeFiles struct {
	mu       sync.Mutex
	errs     map[int64]error
	asked    []int64
	deadline time.Time
}

func (f *fakeFiles) EnsureGeminiFile(ctx context.Context, res resource.Resource) (ai.FileRef, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.asked = append(f.asked, res.ID)
	f.deadline, _ = ctx.Deadline()
	if err := f.errs[res.ID]; err != nil {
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

// fakeCounter counts the users' generations against "ai-generate", and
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
// GenerateJSON call's context. after runs once a call is answered.
type spyGenerator struct {
	*aitest.FakeGenerator
	deadlines []time.Time
	after     func()
}

func (g *spyGenerator) GenerateJSON(ctx context.Context, req ai.Request, schema *ai.Schema, out any) error {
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

// today is the clock of the service tests: a late evening in UTC, when it
// is the next day in Baku already.
var today = time.Date(2026, 12, 27, 22, 30, 0, 0, time.UTC)

// svcTest is the Service on the fakes above. The workbench bench has one
// linked PDF that is done, and the AI answers every call with a title, a
// description and 20 good cards. count counts the generations.
type svcTest struct {
	t     *testing.T
	repo  *fakeRepo
	files *fakeFiles
	gen   *spyGenerator
	locks *fakeLocker
	count *fakeCounter
	logs  *syncBuffer
	svc   *Service
}

func newSvcTest(t *testing.T) *svcTest {
	t.Helper()
	st := &svcTest{
		t:     t,
		repo:  newFakeRepo(),
		files: &fakeFiles{},
		gen:   &spyGenerator{FakeGenerator: &aitest.FakeGenerator{Text: answerOf("Cell biology", "The parts of a cell.", goodCards(1, 20))}},
		locks: &fakeLocker{held: map[string]bool{}},
		count: &fakeCounter{},
		logs:  &syncBuffer{},
	}
	st.svc = NewService(st.repo, st.files, st.gen, st.locks, Limits{Generate: st.count.count}, slog.New(slog.NewTextHandler(st.logs, nil)))
	st.svc.now = func() time.Time { return today }
	return st
}

// generate makes a set as userID, from the workbench bench when req names
// no files, in workspace 7 when it names none.
func (st *svcTest) generate(userID int64, req GenerateRequest) (GenerateResponse, error) {
	if req.WorkspaceID == 0 {
		req.WorkspaceID = ws
	}
	if req.WorkbenchID == 0 && req.ResourceIDs == nil {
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
		slices.Contains(st.repo.calls, "CreateSet") {
		st.t.Errorf("locks %d, counted %v, copies %v, AI calls %d, calls %v; want none of them",
			st.locks.attempts, st.count.users, st.files.asked, len(st.gen.Calls()), st.repo.calls)
	}
}

// wantNothingSaved checks that a generation that failed after its lock saved
// no set, and gave its lock back.
func (st *svcTest) wantNothingSaved() {
	st.t.Helper()
	if n := st.repo.setCount(); n != 0 || slices.Contains(st.repo.calls, "CreateSet") {
		st.t.Errorf("%d sets saved (calls %v), want none", n, st.repo.calls)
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

// pdf is a PDF of the workspace, with this id and extraction status.
func pdf(id, workspaceID int64, status string) resource.Resource {
	return resource.Resource{ID: id, WorkspaceID: workspaceID, FilePath: fmt.Sprintf("%d/%d.pdf", workspaceID, id),
		MimeType: "application/pdf", SizeBytes: 1000, ExtractionStatus: status}
}

// pdfs are n PDFs of workspace 7 with this status, from the id first on.
func pdfs(n int, status string, first int64) []resource.Resource {
	list := make([]resource.Resource, 0, n)
	for i := range int64(n) {
		list = append(list, pdf(first+i, ws, status))
	}
	return list
}

// goodCards returns n cards that follow the rules, numbered from first on,
// as NormalizeCard leaves them.
func goodCards(first, n int) []Card {
	cards := make([]Card, 0, n)
	for i := first; i < first+n; i++ {
		cards = append(cards, Card{Front: fmt.Sprintf("What does part %d of the cell do?", i), Back: fmt.Sprintf("Job %d.", i)})
	}
	return cards
}

// answerOf is the AI's JSON answer with this title, description and cards.
func answerOf(title, description string, cards []Card) string {
	b, err := json.Marshal(answer{Title: title, Description: description, Cards: cards})
	if err != nil {
		panic(err)
	}
	return string(b)
}

// later is the updated_at of a row that changes now: always after t, as in
// Postgres. Two calls of time.Now in a row may give the same time.
func later(t time.Time) time.Time {
	if now := time.Now(); now.After(t) {
		return now
	}
	return t.Add(time.Microsecond)
}
