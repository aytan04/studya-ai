package resource

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"path"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aytan04/studya/internal/ai"
	"github.com/aytan04/studya/internal/ai/aitest"
	"github.com/aytan04/studya/internal/database"
	"github.com/aytan04/studya/internal/db"
	"github.com/aytan04/studya/internal/extract/extracttest"
	"github.com/aytan04/studya/internal/storage"
)

// The processor on the real repository and Postgres (TEST_DATABASE_URL),
// with the files in a temp folder and a fake Gemini. TEST_DATABASE_URL is
// often the developer's own database, and the sweeper's queries look at every
// row of the table. So no test here lets the sweeper loose on rows that are
// not its own: a test that sweeps runs in a transaction that is rolled back,
// and a test with goroutines works on the pool, on rows it commits and
// deletes, without the sweeper's queries (noSweep).

// pgProc is what these tests work on: a user and their workspace on conn (a
// transaction, or the pool), and a LocalStorage in a temp folder.
type pgProc struct {
	t     *testing.T
	conn  database.Conn
	q     *db.Queries
	files *storage.LocalStorage
	logs  *syncBuffer
	user  int64
	ws    int64
}

func newPgProc(t *testing.T, conn database.Conn, user int64) *pgProc {
	t.Helper()
	files, err := storage.NewLocalStorage(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	q := db.New(conn)
	return &pgProc{t: t, conn: conn, q: q, files: files, logs: &syncBuffer{}, user: user, ws: newWorkspace(t, q, user)}
}

// inTx is a pgProc in a transaction that is rolled back when the test ends.
func inTx(t *testing.T) *pgProc {
	t.Helper()
	tx := testTx(t)
	return newPgProc(t, tx, newUser(t, db.New(tx)))
}

// onPool is a pgProc on the pool: what it makes is committed, and deleted
// with its user when the test ends.
func onPool(t *testing.T) *pgProc {
	t.Helper()
	pool := testPool(t)
	return newPgProc(t, pool, committedUser(t, pool))
}

// add saves data as the file name in the workspace, and inserts its row with
// the type mime and status, as an upload does. It returns the row's id.
func (pp *pgProc) add(name, mime, status string, data []byte) int64 {
	pp.t.Helper()
	ctx := context.Background()
	key := storage.NewKey(pp.ws, path.Ext(name))
	if _, err := pp.files.Save(ctx, key, bytes.NewReader(data), 1<<26); err != nil {
		pp.t.Fatal(err)
	}
	row, err := pp.q.CreateResource(ctx, db.CreateResourceParams{
		WorkspaceID: pp.ws, UploadedByID: pp.user, OriginalName: name, FilePath: key,
		MimeType: mime, SizeBytes: int64(len(data)), ExtractionStatus: status,
	})
	if err != nil {
		pp.t.Fatal(err)
	}
	return row.ID
}

// processor is a Processor on repo, the temp folder and gemini, which logs to
// pp.logs.
func (pp *pgProc) processor(repo ProcessorRepository, gemini ai.FileStore) *Processor {
	return NewProcessor(repo, pp.files, gemini, slog.New(slog.NewTextHandler(pp.logs, nil)), 2)
}

// stored reads the resource back, with its Gemini copy.
func (pp *pgProc) stored(id int64) Resource {
	pp.t.Helper()
	res, err := NewRepository(pp.conn).GetForProcessing(context.Background(), id)
	if err != nil {
		pp.t.Fatal(err)
	}
	return res
}

// htmlIsNull reports whether the resource's content_html is NULL.
func (pp *pgProc) htmlIsNull(id int64) bool {
	pp.t.Helper()
	var null bool
	if err := pp.conn.QueryRow(context.Background(), "SELECT content_html IS NULL FROM resources WHERE id = $1", id).Scan(&null); err != nil {
		pp.t.Fatal(err)
	}
	return null
}

// noKeyStore is a FakeFileStore that says it has no key, as ai.Gemini does
// without GEMINI_API_KEY: the test sees that it is never called.
type noKeyStore struct{ *aitest.FakeFileStore }

func (noKeyStore) Configured() bool { return false }

// One job on each kind of file, on the real database.
func TestProcessorWithPostgres(t *testing.T) {
	ctx := context.Background()
	const cellsHTML = `<section data-page="1"><p>Cell biology<br>The cell is the unit of life.</p></section>`
	cells := extracttest.WritePDF("Cell biology\nThe cell is the unit of life.")

	t.Run("a pending PDF is done, with its text and its Gemini copy", func(t *testing.T) {
		pp := inTx(t)
		gemini := &aitest.FakeFileStore{}
		id := pp.add("cells.pdf", "application/pdf", statusPending, cells)
		pp.processor(NewRepository(pp.conn), gemini).process(ctx, id)
		if e := readExtraction(t, pp.conn, id); e != (extraction{status: statusDone, html: cellsHTML}) {
			t.Errorf("the row: %+v, want done with the PDF's text", e)
		}
		res, ups := pp.stored(id), gemini.Uploads()
		if len(ups) != 1 || deref(res.GeminiFileName) != ups[0].File.Name || deref(res.GeminiFileUri) != ups[0].File.URI ||
			res.GeminiExpiresAt == nil || time.Until(*res.GeminiExpiresAt) < 46*time.Hour {
			t.Errorf("the Gemini copy: %v, %v, %v; uploads %d; want the upload's, for 47 hours",
				res.GeminiFileName, res.GeminiFileUri, res.GeminiExpiresAt, len(ups))
		}
	})

	t.Run("Gemini fails: the text is done all the same, with no Gemini copy", func(t *testing.T) {
		pp := inTx(t)
		gemini := &aitest.FakeFileStore{UploadErrs: []error{ai.ErrUnavailable}}
		id := pp.add("cells.pdf", "application/pdf", statusPending, cells)
		pp.processor(NewRepository(pp.conn), gemini).process(ctx, id)
		if e := readExtraction(t, pp.conn, id); e != (extraction{status: statusDone, html: cellsHTML}) {
			t.Errorf("the row: %+v, want done with the PDF's text", e)
		}
		if res := pp.stored(id); res.GeminiFileName != nil || res.GeminiFileUri != nil || res.GeminiExpiresAt != nil {
			t.Errorf("the Gemini copy: %v, %v, %v; want none", res.GeminiFileName, res.GeminiFileUri, res.GeminiExpiresAt)
		}
	})

	t.Run("a broken PDF fails, with its reason", func(t *testing.T) {
		pp := inTx(t)
		id := pp.add("broken.pdf", "application/pdf", statusPending, []byte("%PDF-1.4\nthis is not really a PDF\n"))
		pp.processor(NewRepository(pp.conn), &aitest.FakeFileStore{}).process(ctx, id)
		if e := readExtraction(t, pp.conn, id); e != (extraction{status: statusFailed, reason: "This file could not be read"}) {
			t.Errorf("the row: %+v, want failed, with the reason", e)
		}
	})

	t.Run("a scanned PDF is done, without text, with its Gemini copy", func(t *testing.T) {
		pp := inTx(t)
		id := pp.add("scan.pdf", "application/pdf", statusPending, extracttest.ScannedPDF())
		pp.processor(NewRepository(pp.conn), &aitest.FakeFileStore{}).process(ctx, id)
		if e := readExtraction(t, pp.conn, id); e != (extraction{status: statusDone}) || !pp.htmlIsNull(id) {
			t.Errorf("the row: %+v, want done, with content_html NULL", e)
		}
		if res := pp.stored(id); res.GeminiFileUri == nil {
			t.Error("the scanned PDF has no Gemini copy")
		}
	})

	t.Run("an image gets its Gemini copy, and stays skipped", func(t *testing.T) {
		pp := inTx(t)
		gemini := &aitest.FakeFileStore{}
		id := pp.add("cell.png", "image/png", statusSkipped, []byte(pngFile))
		pp.processor(NewRepository(pp.conn), gemini).process(ctx, id)
		if e := readExtraction(t, pp.conn, id); e != (extraction{status: statusSkipped}) {
			t.Errorf("the row: %+v, want skipped", e)
		}
		if ups := gemini.Uploads(); len(ups) != 1 || ups[0].MIMEType != "image/png" || pp.stored(id).GeminiFileUri == nil {
			t.Errorf("uploads %+v; want the image, recorded as the row's copy", ups)
		}
	})

	t.Run("without a key: no Gemini call, and the text is done", func(t *testing.T) {
		pp := inTx(t)
		store := noKeyStore{&aitest.FakeFileStore{}}
		id := pp.add("cells.pdf", "application/pdf", statusPending, cells)
		pp.processor(NewRepository(pp.conn), store).process(ctx, id)
		if e := readExtraction(t, pp.conn, id); e != (extraction{status: statusDone, html: cellsHTML}) {
			t.Errorf("the row: %+v, want done with the PDF's text", e)
		}
		if len(store.Uploads()) != 0 || pp.stored(id).GeminiFileUri != nil {
			t.Errorf("Gemini was called %d times, want never", len(store.Uploads()))
		}
	})

	t.Run("a row stuck in processing for 11 minutes is taken again by the sweeper", func(t *testing.T) {
		pp := inTx(t)
		id := pp.add("cells.pdf", "application/pdf", statusPending, cells)
		// A server claimed it, and stopped 11 minutes ago.
		if _, err := pp.q.ClaimResourceForExtraction(ctx, id); err != nil {
			t.Fatal(err)
		}
		if _, err := pp.conn.Exec(ctx, "UPDATE resources SET processing_started_at = now() - interval '11 minutes' WHERE id = $1", id); err != nil {
			t.Fatal(err)
		}
		p := pp.processor(NewRepository(pp.conn), &aitest.FakeFileStore{})
		p.sweepOnce(ctx)
		if e := readExtraction(t, pp.conn, id); e.status != statusPending {
			t.Fatalf("after the sweep: %+v, want pending again", e)
		}
		// The database may hold more work than the queue takes: then the
		// next sweeps queue the rest.
		if queued := drain(p); !slices.Contains(queued, id) && len(queued) < queueSize {
			t.Errorf("the sweep queued %v, not the resource %d", queued, id)
		}
		p.process(ctx, id)
		if e := readExtraction(t, pp.conn, id); e != (extraction{status: statusDone, html: cellsHTML}) {
			t.Errorf("the row: %+v, want done with the PDF's text", e)
		}
	})
}

// meetRepo is the real repository, but each processor's first read of the row
// waits until the other processors have read it too, as two servers may: then
// only the claim decides who works on it. It counts the claims that took the
// row.
type meetRepo struct {
	Repositories
	first  *sync.Once      // this processor's own
	meet   *sync.WaitGroup // all of them
	claims *atomic.Int32
}

func (m meetRepo) GetForProcessing(ctx context.Context, id int64) (Resource, error) {
	res, err := m.Repositories.GetForProcessing(ctx, id)
	m.first.Do(func() {
		m.meet.Done()
		met := make(chan struct{})
		go func() {
			m.meet.Wait()
			close(met)
		}()
		select {
		case <-met:
		case <-time.After(5 * time.Second): // a bug elsewhere: the test must not hang
		}
	})
	return res, err
}

func (m meetRepo) Claim(ctx context.Context, id int64) (Resource, error) {
	res, err := m.Repositories.Claim(ctx, id)
	if err == nil {
		m.claims.Add(1)
	}
	return res, err
}

// The same resource for two processors (two servers) at the same moment:
// both read it as pending, and the claim lets only one of them work on it.
func TestTheSameResourceTwiceWithPostgres(t *testing.T) {
	ctx := context.Background()
	pp := onPool(t)
	id := pp.add("cells.pdf", "application/pdf", statusPending, extracttest.WritePDF("Cells"))
	var meet sync.WaitGroup
	meet.Add(2)
	var claims atomic.Int32
	stores := []*aitest.FakeFileStore{{}, {}}
	var wg sync.WaitGroup
	for _, store := range stores {
		repo := meetRepo{Repositories: NewRepository(pp.conn), first: &sync.Once{}, meet: &meet, claims: &claims}
		p := pp.processor(repo, store)
		wg.Go(func() { p.process(ctx, id) })
	}
	wg.Wait()

	if n := claims.Load(); n != 1 {
		t.Errorf("%d claims took the row, want 1", n)
	}
	if n := strings.Count(pp.logs.String(), "a resource's text is extracted"); n != 1 {
		t.Errorf("the text was extracted %d times, want once", n)
	}
	if e := readExtraction(t, pp.conn, id); e != (extraction{status: statusDone, html: `<section data-page="1"><p>Cells</p></section>`}) {
		t.Errorf("the row: %+v, want done with its text", e)
	}
	if n := len(stores[0].Uploads()) + len(stores[1].Uploads()); n != 1 {
		t.Errorf("%d uploads to Gemini, want 1", n)
	}
}

// pausedStorage opens each file only after a pause, and tells when the first
// open began: a test can stop the processor while a job runs.
type pausedStorage struct {
	storage.Storage
	pause  time.Duration
	opened chan struct{}
	once   *sync.Once
}

func (s pausedStorage) Open(ctx context.Context, key string) (io.ReadCloser, error) {
	s.once.Do(func() { close(s.opened) })
	time.Sleep(s.pause)
	return s.Storage.Open(ctx, key)
}

// Stop waits for the job that runs, and the job finishes all its work: the
// text, and the Gemini copy.
func TestStopWaitsForARunningJobWithPostgres(t *testing.T) {
	pp := onPool(t)
	id := pp.add("cells.pdf", "application/pdf", statusPending, extracttest.WritePDF("Cells"))
	files := pausedStorage{Storage: pp.files, pause: 300 * time.Millisecond, opened: make(chan struct{}), once: &sync.Once{}}
	p := NewProcessor(noSweep{NewRepository(pp.conn)}, files, &aitest.FakeFileStore{}, slog.New(slog.DiscardHandler), 1)
	p.Start(context.Background())
	p.Enqueue(id)
	select {
	case <-files.opened:
	case <-time.After(5 * time.Second):
		t.Fatal("the job did not start")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := p.Stop(ctx); err != nil {
		t.Fatalf("Stop = %v, want it to wait for the job", err)
	}
	if e := readExtraction(t, pp.conn, id); e != (extraction{status: statusDone, html: `<section data-page="1"><p>Cells</p></section>`}) {
		t.Errorf("after Stop: %+v, want done: the job finished first", e)
	}
	if pp.stored(id).GeminiFileUri == nil {
		t.Error("after Stop, the resource has no Gemini copy: Stop did not wait for the job's last step")
	}
}

// EnsureGeminiFile on the real database: a copy that lasts is used as it is;
// one that expires within the hour is replaced, and the row records the new
// one; ten callers at once make one upload.
func TestEnsureGeminiFileWithPostgres(t *testing.T) {
	ctx := context.Background()
	setCopy := func(pp *pgProc, id int64, name string, expires time.Time) {
		pp.t.Helper()
		if _, err := pp.conn.Exec(ctx, "UPDATE resources SET gemini_file_name = $2, gemini_file_uri = $3, gemini_expires_at = $4 WHERE id = $1",
			id, name, "https://gemini.test/v1/"+name, expires); err != nil {
			pp.t.Fatal(err)
		}
	}
	cells := extracttest.WritePDF("Cells")

	t.Run("a copy that lasts: no upload", func(t *testing.T) {
		pp := inTx(t)
		gemini := &aitest.FakeFileStore{}
		id := pp.add("cells.pdf", "application/pdf", statusDone, cells)
		setCopy(pp, id, "files/old", time.Now().Add(2*time.Hour))
		ref, err := pp.processor(NewRepository(pp.conn), gemini).EnsureGeminiFile(ctx, pp.stored(id))
		if err != nil || ref.URI != "https://gemini.test/v1/files/old" || len(gemini.Uploads()) != 0 {
			t.Errorf("EnsureGeminiFile = %+v, %v, with %d uploads; want the copy it has, no upload", ref, err, len(gemini.Uploads()))
		}
	})

	t.Run("a copy that expires in 30 minutes: a new one, recorded", func(t *testing.T) {
		pp := inTx(t)
		gemini := &aitest.FakeFileStore{}
		id := pp.add("cells.pdf", "application/pdf", statusDone, cells)
		setCopy(pp, id, "files/old", time.Now().Add(30*time.Minute))
		ref, err := pp.processor(NewRepository(pp.conn), gemini).EnsureGeminiFile(ctx, pp.stored(id))
		if err != nil || ref.URI != "https://gemini.test/v1/files/fake-1" {
			t.Fatalf("EnsureGeminiFile = %+v, %v; want the new copy", ref, err)
		}
		res := pp.stored(id)
		if deref(res.GeminiFileName) != "files/fake-1" || deref(res.GeminiFileUri) != ref.URI ||
			res.GeminiExpiresAt == nil || time.Until(*res.GeminiExpiresAt) < 46*time.Hour {
			t.Errorf("the row: %v, %v, %v; want the new copy, for 47 hours", res.GeminiFileName, res.GeminiFileUri, res.GeminiExpiresAt)
		}
	})

	t.Run("ten callers at once: one upload", func(t *testing.T) {
		pp := inTx(t)
		gemini := &aitest.FakeFileStore{}
		id := pp.add("cells.pdf", "application/pdf", statusDone, cells)
		// A slow upload, so that every caller comes while it runs.
		p := pp.processor(NewRepository(pp.conn), slowStore{gemini})
		res := pp.stored(id)
		refs := make([]ai.FileRef, 10)
		var wg sync.WaitGroup
		for i := range refs {
			wg.Go(func() {
				ref, err := p.EnsureGeminiFile(ctx, res)
				if err != nil {
					t.Error(err)
				}
				refs[i] = ref
			})
		}
		wg.Wait()
		if ups := gemini.Uploads(); len(ups) != 1 {
			t.Errorf("%d uploads, want 1 for the ten callers", len(ups))
		}
		for _, ref := range refs {
			if ref != refs[0] || ref.URI == "" {
				t.Errorf("callers got %+v and %+v, want the same copy", refs[0], ref)
			}
		}
		if deref(pp.stored(id).GeminiFileUri) != refs[0].URI {
			t.Error("the row does not record the copy the callers got")
		}
	})
}
