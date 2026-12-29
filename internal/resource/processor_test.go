package resource

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/getsentry/sentry-go"

	"github.com/aytan04/studya/internal/ai"
	"github.com/aytan04/studya/internal/ai/aitest"
	"github.com/aytan04/studya/internal/extract/extracttest"
	"github.com/aytan04/studya/internal/observability/sentrytest"
	"github.com/aytan04/studya/internal/storage"
	"github.com/aytan04/studya/internal/testutil"
)

// fakeProcessorRepo is the ProcessorRepository in memory, and keeps to the
// SQL: Claim takes only a pending row, Finish and Release only one that is
// 'processing', SaveGeminiFile only while the copy is the one the caller
// saw. Like a query, a method fails once its context has ended, and one
// named in fail returns that error instead. The workers' goroutines may use
// it at the same time.
type fakeProcessorRepo struct {
	mu    sync.Mutex
	rows  map[int64]*fakeProcRow
	fail  map[string]error
	lists []listCall // what ListToProcess was asked, in order
}

type fakeProcRow struct {
	Resource
	html      *string
	reason    *string
	startedAt *time.Time
	createdAt time.Time
}

type listCall struct {
	withGemini bool
	since      time.Time
}

var _ ProcessorRepository = (*fakeProcessorRepo)(nil)

func (f *fakeProcessorRepo) GetForProcessing(ctx context.Context, id int64) (Resource, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return Resource{}, err
	}
	if err := f.fail["GetForProcessing"]; err != nil {
		return Resource{}, err
	}
	r, ok := f.rows[id]
	if !ok {
		return Resource{}, ErrNotFound
	}
	return r.Resource, nil
}

func (f *fakeProcessorRepo) Claim(ctx context.Context, id int64) (Resource, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return Resource{}, err
	}
	if err := f.fail["Claim"]; err != nil {
		return Resource{}, err
	}
	r, ok := f.rows[id]
	if !ok || r.ExtractionStatus != statusPending {
		return Resource{}, ErrNotFound
	}
	now := time.Now()
	r.ExtractionStatus, r.startedAt = statusProcessing, &now
	return r.Resource, nil
}

func (f *fakeProcessorRepo) Finish(ctx context.Context, id int64, html *string, status string, reason *string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	r, ok := f.rows[id]
	if !ok || r.ExtractionStatus != statusProcessing {
		return ErrNotFound
	}
	r.ExtractionStatus, r.html, r.reason, r.startedAt = status, html, reason, nil
	return nil
}

func (f *fakeProcessorRepo) Release(ctx context.Context, id int64) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	r, ok := f.rows[id]
	if !ok || r.ExtractionStatus != statusProcessing {
		return ErrNotFound
	}
	r.ExtractionStatus, r.startedAt = statusPending, nil
	return nil
}

func (f *fakeProcessorRepo) SaveGeminiFile(ctx context.Context, id int64, oldName *string, file ai.UploadedFile) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return false, err
	}
	if err := f.fail["SaveGeminiFile"]; err != nil {
		return false, err
	}
	r, ok := f.rows[id]
	if !ok || !samePtr(r.GeminiFileName, oldName) {
		return false, nil
	}
	f.setCopy(r, file)
	return true, nil
}

// setCopy records file as the row's Gemini copy. Hold f.mu.
func (f *fakeProcessorRepo) setCopy(r *fakeProcRow, file ai.UploadedFile) {
	name, uri, expires := file.Name, file.URI, file.ExpiresAt
	r.GeminiFileName, r.GeminiFileUri, r.GeminiExpiresAt = &name, &uri, &expires
}

func (f *fakeProcessorRepo) ResetStuck(ctx context.Context, startedBefore time.Time) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	var n int64
	for _, r := range f.rows {
		if r.ExtractionStatus == statusProcessing && (r.startedAt == nil || r.startedAt.Before(startedBefore)) {
			r.ExtractionStatus, r.startedAt = statusPending, nil
			n++
		}
	}
	return n, nil
}

func (f *fakeProcessorRepo) ListToProcess(ctx context.Context, withGemini bool, since time.Time, limit int32) ([]int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	f.lists = append(f.lists, listCall{withGemini, since})
	var pending, noCopy []int64
	for id, r := range f.rows {
		switch {
		case r.ExtractionStatus == statusPending:
			pending = append(pending, id)
		case withGemini && r.GeminiFileUri == nil && r.createdAt.After(since) &&
			slices.Contains([]string{statusDone, statusFailed, statusSkipped}, r.ExtractionStatus):
			noCopy = append(noCopy, id)
		}
	}
	// Like the query: the pending ones first, each part oldest first.
	slices.Sort(pending)
	slices.Sort(noCopy)
	ids := append(pending, noCopy...)
	return ids[:min(len(ids), int(limit))], nil
}

// row is a copy of the row, for the test to look at.
func (f *fakeProcessorRepo) row(id int64) fakeProcRow {
	f.mu.Lock()
	defer f.mu.Unlock()
	return *f.rows[id]
}

func samePtr(a, b *string) bool {
	return (a == nil && b == nil) || (a != nil && b != nil && *a == *b)
}

// syncBuffer is a bytes.Buffer that many goroutines may write to: the
// workers log at the same time.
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

// procTest is a Processor on fakes: the repository above, a LocalStorage in
// a temp folder and an aitest.FakeFileStore. Its logs go to logs.
type procTest struct {
	t      *testing.T
	repo   *fakeProcessorRepo
	files  *storage.LocalStorage
	gemini *aitest.FakeFileStore
	logs   *syncBuffer
	p      *Processor
	nextID int64
}

func newProcTest(t *testing.T) *procTest {
	t.Helper()
	files, err := storage.NewLocalStorage(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	pt := &procTest{
		t:      t,
		repo:   &fakeProcessorRepo{rows: map[int64]*fakeProcRow{}, fail: map[string]error{}},
		files:  files,
		gemini: &aitest.FakeFileStore{},
		logs:   &syncBuffer{},
		nextID: 100,
	}
	pt.p = NewProcessor(pt.repo, files, pt.gemini, pt.logger(), 2)
	return pt
}

func (pt *procTest) logger() *slog.Logger {
	return slog.New(slog.NewTextHandler(pt.logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
}

// add saves data as a new file of type mime, adds its row with status, and
// returns its id.
func (pt *procTest) add(mime, status string, data []byte) int64 {
	pt.t.Helper()
	pt.nextID++
	ext := map[string]string{"application/pdf": ".pdf", "text/plain": ".txt", "image/png": ".png"}[mime]
	key := storage.NewKey(7, ext)
	if _, err := pt.files.Save(context.Background(), key, bytes.NewReader(data), 1<<20); err != nil {
		pt.t.Fatal(err)
	}
	pt.repo.mu.Lock()
	defer pt.repo.mu.Unlock()
	pt.repo.rows[pt.nextID] = &fakeProcRow{
		Resource: Resource{
			ID: pt.nextID, WorkspaceID: 7, FilePath: key, MimeType: mime,
			SizeBytes: int64(len(data)), ExtractionStatus: status,
		},
		createdAt: time.Now(),
	}
	return pt.nextID
}

// process runs one job, as a worker does.
func (pt *procTest) process(id int64) {
	pt.p.process(context.Background(), id)
}

// wantExtraction checks the row's extraction: its status, HTML and reason
// ("" for none).
func (pt *procTest) wantExtraction(id int64, status, html, reason string) {
	pt.t.Helper()
	r := pt.repo.row(id)
	if r.ExtractionStatus != status || deref(r.html) != html || deref(r.reason) != reason || r.startedAt != nil {
		pt.t.Errorf("resource %d: status %q, html %q, reason %q, started %v\nwant %q, %q, %q, no start time",
			id, r.ExtractionStatus, deref(r.html), deref(r.reason), r.startedAt, status, html, reason)
	}
}

// wantCopy checks whether the row has a Gemini copy.
func (pt *procTest) wantCopy(id int64, want bool) {
	pt.t.Helper()
	r := pt.repo.row(id)
	if got := r.GeminiFileUri != nil; got != want || (got && (r.GeminiFileName == nil || r.GeminiExpiresAt == nil)) {
		pt.t.Errorf("resource %d: Gemini copy %v (%v, %v, %v), want %v", id, got, r.GeminiFileName, r.GeminiFileUri, r.GeminiExpiresAt, want)
	}
}

// stop stops the processor, which waits for its background deletes.
func (pt *procTest) stop() {
	pt.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := pt.p.Stop(ctx); err != nil {
		pt.t.Fatalf("Stop: %v", err)
	}
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

func TestProcessPDF(t *testing.T) {
	pt := newProcTest(t)
	data := extracttest.PDF("Cell biology\nThe cell is the unit of life.")
	id := pt.add("application/pdf", statusPending, data)

	pt.process(id)

	pt.wantExtraction(id, statusDone, `<section data-page="1"><p>Cell biology<br>The cell is the unit of life.</p></section>`, "")
	pt.wantCopy(id, true)
	ups := pt.gemini.Uploads()
	if len(ups) != 1 || ups[0].MIMEType != "application/pdf" || ups[0].DisplayName != "resource-"+strconv.FormatInt(id, 10) ||
		!bytes.Equal(ups[0].Data, data) {
		t.Errorf("uploads = %+v, want the PDF, labelled with the resource's id", ups)
	}
	if name := deref(pt.repo.row(id).GeminiFileName); name != ups[0].File.Name {
		t.Errorf("the row's copy is %q, want the uploaded %q", name, ups[0].File.Name)
	}
	logs := pt.logs.String()
	for _, want := range []string{"a resource's text is extracted", "resource_id=" + strconv.FormatInt(id, 10), "a resource's AI copy is made"} {
		if !strings.Contains(logs, want) {
			t.Errorf("the logs lack %q:\n%s", want, logs)
		}
	}
	if strings.Contains(logs, "Cell biology") || strings.Contains(logs, "unit of life") {
		t.Errorf("the logs hold the file's text:\n%s", logs)
	}
}

func TestProcessText(t *testing.T) {
	pt := newProcTest(t)
	id := pt.add("text/plain", statusPending, []byte("# Notes\nFirst\n\nSecond <b>"))
	pt.process(id)
	pt.wantExtraction(id, statusDone, "<p># Notes<br>First</p><p>Second &lt;b&gt;</p>", "")
	pt.wantCopy(id, true)
}

// An image has no text: it only gets its Gemini copy, and stays 'skipped'.
func TestProcessImage(t *testing.T) {
	pt := newProcTest(t)
	id := pt.add("image/png", statusSkipped, []byte("\x89PNG\r\n\x1a\n...."))
	pt.process(id)
	pt.wantExtraction(id, statusSkipped, "", "")
	pt.wantCopy(id, true)
	if ups := pt.gemini.Uploads(); len(ups) != 1 || ups[0].MIMEType != "image/png" {
		t.Errorf("uploads = %+v, want the image", ups)
	}
}

// A file without text, like a PDF of scanned pages, is done all the same,
// with no HTML and no error: Gemini can still read it, through its copy.
func TestProcessFileWithoutText(t *testing.T) {
	pt := newProcTest(t)
	scanned := pt.add("application/pdf", statusPending, extracttest.PDF("", ""))
	empty := pt.add("text/plain", statusPending, []byte(" \n\t "))
	pt.process(scanned)
	pt.process(empty)
	pt.wantExtraction(scanned, statusDone, "", "")
	pt.wantExtraction(empty, statusDone, "", "")
	if r := pt.repo.row(scanned); r.html != nil {
		t.Errorf("the scanned PDF's content_html is %q, want NULL", *r.html)
	}
	pt.wantCopy(scanned, true)
	if logs := pt.logs.String(); strings.Count(logs, "has_text=false") != 2 {
		t.Errorf("the logs do not say twice that there was no text:\n%s", logs)
	}
}

func TestProcessUnreadablePDF(t *testing.T) {
	pt := newProcTest(t)
	id := pt.add("application/pdf", statusPending, []byte("%PDF-1.4 this is not a PDF at all"))
	pt.process(id)
	pt.wantExtraction(id, statusFailed, "", "This file could not be read")
	if logs := pt.logs.String(); !strings.Contains(logs, "a resource's file could not be read") {
		t.Errorf("the logs lack the warning:\n%s", logs)
	}
}

// slowStorage gives its files one byte at a time, slowly.
type slowStorage struct{ storage.Storage }

func (s slowStorage) Open(ctx context.Context, key string) (io.ReadCloser, error) {
	rc, err := s.Storage.Open(ctx, key)
	if err != nil {
		return nil, err
	}
	return struct {
		io.Reader
		io.Closer
	}{&slowReader{r: rc}, rc}, nil
}

type slowReader struct{ r io.Reader }

func (s *slowReader) Read(p []byte) (int, error) {
	time.Sleep(10 * time.Millisecond)
	return s.r.Read(p[:1])
}

func TestProcessThatTakesTooLong(t *testing.T) {
	pt := newProcTest(t)
	id := pt.add("text/plain", statusPending, bytes.Repeat([]byte("a"), 1000))
	pt.p.files = slowStorage{pt.files}
	pt.p.jobTimeout = 50 * time.Millisecond

	pt.process(id)

	pt.wantExtraction(id, statusFailed, "", "Processing took too long")
	// The job's time is up: the Gemini copy is left to the sweeper.
	if ups := pt.gemini.Uploads(); len(ups) != 0 {
		t.Errorf("%d uploads after the timeout, want none", len(ups))
	}
}

func TestProcessWhenTheFileIsMissing(t *testing.T) {
	pt := newProcTest(t)
	id := pt.add("text/plain", statusPending, []byte("text"))
	if err := pt.files.Delete(context.Background(), pt.repo.row(id).FilePath); err != nil {
		t.Fatal(err)
	}
	pt.process(id)
	pt.wantExtraction(id, statusFailed, "", "Processing failed")
	if logs := pt.logs.String(); !strings.Contains(logs, "level=ERROR") || !strings.Contains(logs, "no file under this key") {
		t.Errorf("the logs lack the error:\n%s", logs)
	}
}

// panicStorage panics when a file is opened.
type panicStorage struct{ storage.Storage }

func (panicStorage) Open(context.Context, string) (io.ReadCloser, error) {
	panic("the disk driver panicked")
}

// A panic while a Gemini copy is made is caught too, though that work runs in
// a goroutine of singleflight's: the file is not tried again for refuseFor,
// and the processor goes on.
func TestProcessRecoversFromAPanicInTheGeminiStep(t *testing.T) {
	events := sentrytest.Start(t)
	pt := newProcTest(t)
	id := pt.add("image/png", statusSkipped, []byte("\x89PNG\r\n\x1a\n...."))
	pt.p.files = panicStorage{pt.files}
	pt.process(id)
	pt.wantExtraction(id, statusSkipped, "", "")
	pt.wantCopy(id, false)
	if !pt.p.isRefused(id) {
		t.Error("the file that panicked would be tried again")
	}
	logs := pt.logs.String()
	for _, want := range []string{"making a Gemini copy panicked", "the disk driver panicked", "stack="} {
		if !strings.Contains(logs, want) {
			t.Errorf("the logs lack %q:\n%s", want, logs)
		}
	}
	if e := events.One(t); e.Tags["component"] != "processor" || e.Message != "the disk driver panicked" {
		t.Errorf("the event: tags %v, message %q", e.Tags, e.Message)
	}
}

// A panic fails the resource, its stack goes to the log, and the processor
// goes on.
func TestProcessRecoversFromAPanic(t *testing.T) {
	events := sentrytest.Start(t)
	pt := newProcTest(t)
	id := pt.add("text/plain", statusPending, []byte("text"))
	pt.p.files = panicStorage{pt.files}
	pt.process(id)
	pt.wantExtraction(id, statusFailed, "", "Processing failed")
	logs := pt.logs.String()
	for _, want := range []string{"processing a resource panicked", "the disk driver panicked", "stack="} {
		if !strings.Contains(logs, want) {
			t.Errorf("the logs lack %q:\n%s", want, logs)
		}
	}
	if e := events.One(t); e.Tags["component"] != "processor" || e.Message != "the disk driver panicked" {
		t.Errorf("the event: tags %v, message %q", e.Tags, e.Message)
	}

	pt.p.files = pt.files
	next := pt.add("text/plain", statusPending, []byte("text"))
	pt.process(next)
	pt.wantExtraction(next, statusDone, "<p>text</p>", "")
}

// Without a key the text is extracted all the same, and Gemini is not asked.
func TestProcessWithoutAKey(t *testing.T) {
	pt := newProcTest(t)
	noKey, err := ai.NewGemini(context.Background(), "", "gemini-3.1-flash-lite", pt.logger())
	if err != nil {
		t.Fatal(err)
	}
	pt.p = NewProcessor(pt.repo, pt.files, noKey, pt.logger(), 2)
	id := pt.add("application/pdf", statusPending, extracttest.PDF("Hello"))
	pt.process(id)
	pt.wantExtraction(id, statusDone, `<section data-page="1"><p>Hello</p></section>`, "")
	pt.wantCopy(id, false)
	if logs := pt.logs.String(); strings.Contains(logs, "level=WARN") || strings.Contains(logs, "level=ERROR") {
		t.Errorf("a missing key is logged at each job:\n%s", logs)
	}
}

// When Gemini is down, the text is saved all the same, and the next try
// makes the copy.
func TestProcessKeepsTheTextWhenGeminiIsDown(t *testing.T) {
	pt := newProcTest(t)
	pt.gemini.UploadErrs = []error{ai.ErrUnavailable}
	id := pt.add("text/plain", statusPending, []byte("text"))

	pt.process(id)
	pt.wantExtraction(id, statusDone, "<p>text</p>", "")
	pt.wantCopy(id, false)
	if !strings.Contains(pt.logs.String(), "error_class=unavailable") {
		t.Errorf("the logs lack the error class:\n%s", pt.logs.String())
	}
	if pt.p.geminiPaused() || pt.p.isRefused(id) {
		t.Error("a server error paused Gemini, or refused the file")
	}

	pt.process(id) // as after the next sweep
	pt.wantCopy(id, true)
}

// A 429 pauses every Gemini step for the wait it names: the next file is not
// sent, and the sweeper looks for no missing copies until then.
func TestProcessPausesGeminiAfterA429(t *testing.T) {
	pt := newProcTest(t)
	pt.gemini.UploadErrs = []error{ai.RateLimitError(3 * time.Minute)}
	first := pt.add("text/plain", statusPending, []byte("one"))
	second := pt.add("text/plain", statusPending, []byte("two"))

	pt.process(first)
	pt.process(second)
	pt.wantExtraction(second, statusDone, "<p>two</p>", "")
	if ups := pt.gemini.Uploads(); len(ups) != 1 {
		t.Errorf("%d uploads, want 1: none after the 429", len(ups))
	}
	if left := time.Until(pt.p.pausedUntil); left < 2*time.Minute || left > 3*time.Minute {
		t.Errorf("paused for %v more, want the 429's 3 minutes", left)
	}

	pt.p.sweepOnce(context.Background())
	if calls := pt.repo.lists; len(calls) != 1 || calls[0].withGemini {
		t.Errorf("ListToProcess calls = %+v, want one without the Gemini copies", calls)
	}
}

// A 429 that names no wait pauses for rateLimitPause.
func TestProcessPausesGeminiAfterA429WithoutWait(t *testing.T) {
	pt := newProcTest(t)
	pt.gemini.UploadErrs = []error{ai.ErrRateLimited}
	pt.process(pt.add("text/plain", statusPending, []byte("one")))
	if left := time.Until(pt.p.pausedUntil); left < rateLimitPause-10*time.Second || left > rateLimitPause {
		t.Errorf("paused for %v more, want %v", left, rateLimitPause)
	}
}

// A key that Gemini refuses pauses the Gemini steps for longer, with an
// error in the log: the server is misconfigured.
func TestProcessPausesGeminiWhenTheKeyIsRefused(t *testing.T) {
	events := sentrytest.Start(t)
	pt := newProcTest(t)
	pt.gemini.UploadErrs = []error{ai.ErrBadAPIKey}
	id := pt.add("text/plain", statusPending, []byte("text"))
	pt.process(id)
	pt.wantExtraction(id, statusDone, "<p>text</p>", "")
	if left := time.Until(pt.p.pausedUntil); left < badConfigPause-time.Minute {
		t.Errorf("paused for %v more, want %v", left, badConfigPause)
	}
	if logs := pt.logs.String(); !strings.Contains(logs, "level=ERROR") || !strings.Contains(logs, "check GEMINI_API_KEY") {
		t.Errorf("the logs lack the error:\n%s", logs)
	}
	// So does Sentry: someone must fix the server.
	if e := events.One(t); e.Tags["component"] != "processor" || !errorsIn(e, ai.ErrBadAPIKey.Error()) {
		t.Errorf("the event: tags %v, exceptions %+v", e.Tags, e.Exception)
	}
}

// errorsIn reports whether one of the event's exceptions reads text.
func errorsIn(e *sentry.Event, text string) bool {
	for _, x := range e.Exception {
		if x.Value == text {
			return true
		}
	}
	return false
}

// A file that Gemini refuses is not sent again; the others are.
func TestProcessDoesNotRetryAFileGeminiRefuses(t *testing.T) {
	pt := newProcTest(t)
	pt.gemini.UploadErrs = []error{errors.New("400 INVALID_ARGUMENT: unsupported file")}
	refused := pt.add("text/plain", statusPending, []byte("one"))
	pt.process(refused)
	pt.process(refused) // as after the next sweep
	other := pt.add("text/plain", statusPending, []byte("two"))
	pt.process(other)

	if ups := pt.gemini.Uploads(); len(ups) != 2 || string(ups[1].Data) != "two" {
		t.Errorf("uploads = %d, want the refused file once and the other one", len(ups))
	}
	pt.wantCopy(refused, false)
	pt.wantCopy(other, true)
}

// A job leaves alone what is not its work: a resource another worker has, one
// that is gone, one that another worker claimed first.
func TestProcessLeavesOtherJobsAlone(t *testing.T) {
	pt := newProcTest(t)
	busy := pt.add("text/plain", statusProcessing, []byte("text"))
	pt.process(busy)
	pt.process(999) // no such resource
	pt.wantExtraction(busy, statusProcessing, "", "")
	pt.wantCopy(busy, false)

	claimed := pt.add("text/plain", statusPending, []byte("text"))
	pt.repo.fail["Claim"] = ErrNotFound
	pt.process(claimed)
	pt.wantExtraction(claimed, statusPending, "", "")
	if ups := pt.gemini.Uploads(); len(ups) != 0 {
		t.Errorf("%d uploads, want none", len(ups))
	}
	if logs := pt.logs.String(); strings.Contains(logs, "level=ERROR") {
		t.Errorf("a gone or taken resource is logged as an error:\n%s", logs)
	}
}

// racingStore records another server's copy on the row while it uploads, as
// if that server was first.
type racingStore struct {
	*aitest.FakeFileStore
	repo  *fakeProcessorRepo
	id    int64
	other ai.UploadedFile
}

func (s racingStore) Upload(ctx context.Context, r io.Reader, mimeType, displayName string) (ai.UploadedFile, error) {
	f, err := s.FakeFileStore.Upload(ctx, r, mimeType, displayName)
	s.repo.mu.Lock()
	s.repo.setCopy(s.repo.rows[s.id], s.other)
	s.repo.mu.Unlock()
	return f, err
}

// Of two uploads at the same moment, the one recorded first wins: the other
// deletes its copy again, and uses the winner's.
func TestNewCopyLosesTheRace(t *testing.T) {
	pt := newProcTest(t)
	id := pt.add("text/plain", statusSkipped, []byte("text"))
	other := ai.UploadedFile{Name: "files/other", URI: "https://gemini.test/v1/files/other", MIMEType: "text/plain", ExpiresAt: time.Now().Add(47 * time.Hour)}
	pt.p.gemini = racingStore{FakeFileStore: pt.gemini, repo: pt.repo, id: id, other: other}

	ref, err := pt.p.EnsureGeminiFile(context.Background(), pt.repo.row(id).Resource)
	if err != nil || ref.URI != other.URI {
		t.Fatalf("EnsureGeminiFile = %+v, %v; want the winner's copy", ref, err)
	}
	pt.stop() // waits for the background delete
	if got := pt.gemini.Deleted(); !slices.Equal(got, []string{"files/fake-1"}) {
		t.Errorf("deleted %v, want the losing copy files/fake-1", got)
	}
	if name := deref(pt.repo.row(id).GeminiFileName); name != "files/other" {
		t.Errorf("the row's copy is %q, want the winner's", name)
	}
}

func TestEnsureGeminiFile(t *testing.T) {
	ctx := context.Background()
	t.Run("a copy that lasts", func(t *testing.T) {
		pt := newProcTest(t)
		id := pt.add("application/pdf", statusDone, []byte("%PDF"))
		pt.repo.setCopy(pt.repo.rows[id], ai.UploadedFile{Name: "files/a", URI: "https://gemini.test/a", ExpiresAt: time.Now().Add(2 * time.Hour)})
		ref, err := pt.p.EnsureGeminiFile(ctx, pt.repo.row(id).Resource)
		if err != nil || ref != (ai.FileRef{URI: "https://gemini.test/a", MIMEType: "application/pdf"}) {
			t.Errorf("EnsureGeminiFile = %+v, %v; want the copy it has", ref, err)
		}
		if ups := pt.gemini.Uploads(); len(ups) != 0 {
			t.Errorf("%d uploads, want none", len(ups))
		}
	})
	t.Run("a copy that expires within the hour", func(t *testing.T) {
		pt := newProcTest(t)
		id := pt.add("application/pdf", statusDone, []byte("%PDF"))
		pt.repo.setCopy(pt.repo.rows[id], ai.UploadedFile{Name: "files/old", URI: "https://gemini.test/old", ExpiresAt: time.Now().Add(30 * time.Minute)})
		ref, err := pt.p.EnsureGeminiFile(ctx, pt.repo.row(id).Resource)
		if err != nil || ref.URI != "https://gemini.test/v1/files/fake-1" {
			t.Errorf("EnsureGeminiFile = %+v, %v; want a new copy", ref, err)
		}
		if name := deref(pt.repo.row(id).GeminiFileName); name != "files/fake-1" {
			t.Errorf("the row's copy is %q, want the new one", name)
		}
		pt.stop()
		// A prompt may still be using the old copy: it is left to expire.
		if got := pt.gemini.Deleted(); len(got) != 0 {
			t.Errorf("deleted %v, want the old copy left alone", got)
		}
	})
	t.Run("no key", func(t *testing.T) {
		pt := newProcTest(t)
		noKey, _ := ai.NewGemini(ctx, "", "m", pt.logger())
		p := NewProcessor(pt.repo, pt.files, noKey, pt.logger(), 1)
		id := pt.add("application/pdf", statusDone, []byte("%PDF"))
		if _, err := p.EnsureGeminiFile(ctx, pt.repo.row(id).Resource); !errors.Is(err, ai.ErrNotConfigured) {
			t.Errorf("err = %v, want ai.ErrNotConfigured", err)
		}
	})
	t.Run("a resource that is gone", func(t *testing.T) {
		pt := newProcTest(t)
		if _, err := pt.p.EnsureGeminiFile(ctx, Resource{ID: 999, MimeType: "application/pdf"}); !errors.Is(err, ErrNotFound) {
			t.Errorf("err = %v, want ErrNotFound", err)
		}
	})
	t.Run("many callers at once", func(t *testing.T) {
		pt := newProcTest(t)
		// A slow upload, so that every caller comes while it runs.
		pt.p.gemini = slowStore{pt.gemini}
		id := pt.add("application/pdf", statusDone, []byte("%PDF"))
		res := pt.repo.row(id).Resource
		var wg sync.WaitGroup
		refs := make([]ai.FileRef, 10)
		for i := range refs {
			wg.Go(func() {
				ref, err := pt.p.EnsureGeminiFile(ctx, res)
				if err != nil {
					t.Error(err)
				}
				refs[i] = ref
			})
		}
		wg.Wait()
		if ups := pt.gemini.Uploads(); len(ups) != 1 {
			t.Errorf("%d uploads, want 1 for all the callers", len(ups))
		}
		for _, ref := range refs {
			if ref != refs[0] {
				t.Errorf("callers got %+v and %+v, want the same copy", refs[0], ref)
			}
		}
	})
}

// slowStore uploads like its FakeFileStore, after a pause.
type slowStore struct{ *aitest.FakeFileStore }

func (s slowStore) Upload(ctx context.Context, r io.Reader, mimeType, displayName string) (ai.UploadedFile, error) {
	time.Sleep(100 * time.Millisecond)
	return s.FakeFileStore.Upload(ctx, r, mimeType, displayName)
}

// drain takes every id from the queue.
func drain(p *Processor) []int64 {
	var ids []int64
	for {
		select {
		case id := <-p.queue:
			ids = append(ids, id)
		default:
			slices.Sort(ids)
			return ids
		}
	}
}

func TestSweep(t *testing.T) {
	pt := newProcTest(t)
	old := time.Now().Add(-11 * time.Minute)
	recent := time.Now().Add(-time.Minute)
	pending := pt.add("text/plain", statusPending, []byte("a"))
	stuck := pt.add("text/plain", statusProcessing, []byte("b"))
	pt.repo.rows[stuck].startedAt = &old
	busy := pt.add("text/plain", statusProcessing, []byte("c"))
	pt.repo.rows[busy].startedAt = &recent
	noCopy := pt.add("text/plain", statusDone, []byte("d"))
	image := pt.add("image/png", statusSkipped, []byte("e"))
	oldNoCopy := pt.add("text/plain", statusDone, []byte("f"))
	pt.repo.rows[oldNoCopy].createdAt = time.Now().Add(-3 * 24 * time.Hour)
	withCopy := pt.add("text/plain", statusDone, []byte("g"))
	pt.repo.setCopy(pt.repo.rows[withCopy], ai.UploadedFile{Name: "files/g", URI: "u", ExpiresAt: time.Now().Add(time.Hour)})

	pt.p.sweepOnce(context.Background())

	if got, want := drain(pt.p), []int64{pending, stuck, noCopy, image}; !slices.Equal(got, want) {
		t.Errorf("queued %v, want %v: the pending, the stuck one, and the recent files without a copy", got, want)
	}
	if s := pt.repo.row(stuck).ExtractionStatus; s != statusPending {
		t.Errorf("the stuck resource is %q, want pending again", s)
	}
	if s := pt.repo.row(busy).ExtractionStatus; s != statusProcessing {
		t.Errorf("the busy resource is %q, want it left to its worker", s)
	}
	if calls := pt.repo.lists; len(calls) != 1 || time.Since(calls[0].since) < geminiWindow-time.Minute {
		t.Errorf("ListToProcess calls = %+v, want one since %v ago", calls, geminiWindow)
	}
}

// Without a key, the sweeper queues only the text to extract.
func TestSweepWithoutAKey(t *testing.T) {
	pt := newProcTest(t)
	noKey, _ := ai.NewGemini(context.Background(), "", "m", pt.logger())
	pt.p = NewProcessor(pt.repo, pt.files, noKey, pt.logger(), 1)
	pending := pt.add("text/plain", statusPending, []byte("a"))
	pt.add("image/png", statusSkipped, []byte("b"))
	pt.p.sweepOnce(context.Background())
	if got := drain(pt.p); !slices.Equal(got, []int64{pending}) {
		t.Errorf("queued %v, want only %d", got, pending)
	}
}

func TestEnqueue(t *testing.T) {
	pt := newProcTest(t)
	pt.p.Enqueue(1)
	pt.p.Enqueue(1)
	if got := drain(pt.p); !slices.Equal(got, []int64{1}) {
		t.Errorf("queued %v, want 1 once", got)
	}

	// A full queue does not make Enqueue wait: the sweeper finds the rest.
	pt = newProcTest(t)
	done := make(chan struct{})
	go func() {
		for id := range int64(queueSize + 10) {
			pt.p.Enqueue(id)
		}
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Enqueue waited on a full queue")
	}
	if n := len(drain(pt.p)); n != queueSize {
		t.Errorf("%d queued, want %d", n, queueSize)
	}

	pt.stop()
	pt.p.Enqueue(5)
	if got := drain(pt.p); len(got) != 0 {
		t.Errorf("queued %v after Stop, want nothing", got)
	}
}

// waitFor waits until cond holds, for 5 seconds at most.
func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("waited 5 seconds for %s", what)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// The real loop: the sweeper's first run finds a pending resource, Enqueue
// brings another, and the workers do both; Stop waits for them.
func TestStartAndStop(t *testing.T) {
	pt := newProcTest(t)
	early := pt.add("text/plain", statusPending, []byte("found by the first sweep"))
	pt.p.Start(context.Background())
	late := pt.add("application/pdf", statusPending, extracttest.PDF("Hello"))
	pt.p.Enqueue(late)

	waitFor(t, "both resources", func() bool {
		return pt.repo.row(early).ExtractionStatus == statusDone && pt.repo.row(late).ExtractionStatus == statusDone
	})
	pt.stop()
	pt.wantCopy(early, true)
	pt.wantCopy(late, true)
}

// Once Stop has returned, no goroutine of the Processor is left: no worker,
// no sweeper, no copy still being deleted. (extract.FromPDF's own goroutine
// may outlive a job that timed out, until the PDF library is done: the
// library takes no context. No job times out here.)
func TestStopLeavesNoGoroutine(t *testing.T) {
	check := testutil.GoroutineCheck(t, "github.com/aytan04/studya/internal/resource.(*Processor)")
	pt := newProcTest(t)
	id := pt.add("application/pdf", statusPending, extracttest.PDF("Hello"))
	pt.p.Start(context.Background())
	pt.p.Enqueue(id)
	pt.p.DeleteCopies(context.Background(), []string{"files/a", "files/b"}, "resource_id", id)
	waitFor(t, "the job", func() bool { return pt.repo.row(id).ExtractionStatus == statusDone })
	pt.stop()
	check()
}

// A worker forgets an id once its job is done, so the sweeper can queue it
// again: here, to make the Gemini copy that failed the first time.
func TestAResourceCanBeQueuedAgainAfterItsJob(t *testing.T) {
	pt := newProcTest(t)
	pt.gemini.UploadErrs = []error{ai.ErrUnavailable}
	id := pt.add("text/plain", statusPending, []byte("text"))
	pt.p.Start(context.Background())
	pt.p.Enqueue(id)
	waitFor(t, "the job's end", func() bool {
		pt.p.mu.Lock()
		defer pt.p.mu.Unlock()
		return pt.repo.row(id).ExtractionStatus == statusDone && !pt.p.queued[id]
	})
	pt.p.Enqueue(id) // as the next sweep does
	waitFor(t, "the Gemini copy", func() bool { return pt.repo.row(id).GeminiFileUri != nil })
	pt.stop()
}

// When Stop runs out of time, it cancels the running job, which gives its
// resource back: pending again, for the next start.
func TestStopGivesBackARunningJob(t *testing.T) {
	pt := newProcTest(t)
	pt.p.files = slowStorage{pt.files}
	id := pt.add("text/plain", statusPending, bytes.Repeat([]byte("a"), 10_000))
	pt.p.Start(context.Background())
	pt.p.Enqueue(id)
	waitFor(t, "the job to start", func() bool { return pt.repo.row(id).ExtractionStatus == statusProcessing })

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if err := pt.p.Stop(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("Stop = %v, want context.DeadlineExceeded", err)
	}
	pt.wantExtraction(id, statusPending, "", "")
}

// Each copy that is deleted is logged, with the args: the log shows that the
// Gemini file is gone.
func TestDeleteCopiesLogsEachCopy(t *testing.T) {
	pt := newProcTest(t)
	pt.p.DeleteCopies(context.Background(), []string{"files/a", "files/b"}, "resource_id", 12)
	pt.stop()
	logs := pt.logs.String()
	for _, want := range []string{"file=files/a", "file=files/b"} {
		if !strings.Contains(logs, `msg="a Gemini copy is deleted" resource_id=12 `+want) {
			t.Errorf("the logs lack the delete of %s:\n%s", want, logs)
		}
	}
}

func TestDeleteCopies(t *testing.T) {
	pt := newProcTest(t)
	pt.gemini.DeleteErr = errors.New("503")
	pt.p.DeleteCopies(context.Background(), []string{"files/a", "files/b"}, "workspace_id", 7)
	pt.stop()
	if got := pt.gemini.Deleted(); !slices.Equal(got, []string{"files/a", "files/b"}) {
		t.Errorf("deleted %v, want both", got)
	}
	logs := pt.logs.String()
	if strings.Count(logs, "a Gemini copy was not deleted") != 2 || !strings.Contains(logs, "workspace_id=7") {
		t.Errorf("the logs lack the warnings, with the args:\n%s", logs)
	}
	if strings.Contains(logs, "a Gemini copy is deleted") {
		t.Errorf("a copy that was not deleted is logged as deleted:\n%s", logs)
	}

	// After Stop, and without a key, nothing is deleted. (A second Stop
	// waits for a delete that should not have started.)
	pt.p.DeleteCopies(context.Background(), []string{"files/c"})
	pt.stop()
	noKey, _ := ai.NewGemini(context.Background(), "", "m", pt.logger())
	p := NewProcessor(pt.repo, pt.files, noKey, pt.logger(), 1)
	p.DeleteCopies(context.Background(), []string{"files/d"})
	if got := pt.gemini.Deleted(); len(got) != 2 {
		t.Errorf("deleted %v, want nothing more", got)
	}
}

func TestLiveCopy(t *testing.T) {
	now := time.Now()
	name := "files/a"
	later, earlier := now.Add(time.Minute), now.Add(-time.Minute)
	for _, c := range []struct {
		name    *string
		expires *time.Time
		want    bool
	}{
		{&name, &later, true},
		{&name, nil, true}, // no time recorded: delete it, to be safe
		{&name, &earlier, false},
		{nil, &later, false},
	} {
		if got, ok := liveCopy(c.name, c.expires, now); ok != c.want || (ok && got != name) {
			t.Errorf("liveCopy(%v, %v) = %q, %v; want %v", c.name, c.expires, got, ok, c.want)
		}
	}
}
