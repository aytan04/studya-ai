package resource

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/aytan04/studya/internal/ai/aitest"
	"github.com/aytan04/studya/internal/db"
	"github.com/aytan04/studya/internal/extract/extracttest"
	"github.com/aytan04/studya/internal/storage"
)

// The processor's queries, on a real database (TEST_DATABASE_URL).
// ListResourcesToProcess and ResetStuckResources look at every row of the
// table, and the test database may hold rows of its own: so these tests look
// only at the rows they made, and roll back.

// extraction is how a resource's extraction stands in the database.
type extraction struct {
	status, html, reason string // "" for NULL
	started              bool   // processing_started_at is set
}

func readExtraction(t *testing.T, conn db.DBTX, id int64) extraction {
	t.Helper()
	var e extraction
	var html, reason *string
	var started *time.Time
	err := conn.QueryRow(context.Background(),
		"SELECT extraction_status, content_html, extraction_error, processing_started_at FROM resources WHERE id = $1", id,
	).Scan(&e.status, &html, &reason, &started)
	if err != nil {
		t.Fatal(err)
	}
	e.html, e.reason, e.started = deref(html), deref(reason), started != nil
	return e
}

func setStatus(t *testing.T, conn db.DBTX, id int64, status string) {
	t.Helper()
	if _, err := conn.Exec(context.Background(), "UPDATE resources SET extraction_status = $2 WHERE id = $1", id, status); err != nil {
		t.Fatal(err)
	}
}

func TestClaimFinishAndReleaseWithPostgres(t *testing.T) {
	tx := testTx(t)
	q := db.New(tx)
	ctx := context.Background()
	w := newRoleWorkspace(t, q)
	r := insertResource(t, q, w.ws, w.editor, "a.pdf", "1/a.pdf")

	got, err := q.ClaimResourceForExtraction(ctx, r.ID)
	if err != nil || got.ExtractionStatus != statusProcessing || got.FilePath != "1/a.pdf" ||
		got.MimeType != "application/pdf" || got.SizeBytes != 2048 || got.WorkspaceID != w.ws {
		t.Fatalf("ClaimResourceForExtraction = %+v, %v; want the resource, processing", got, err)
	}
	if e := readExtraction(t, tx, r.ID); e.status != statusProcessing || !e.started {
		t.Errorf("after the claim: %+v, want processing, with a start time", e)
	}
	// A second worker cannot take it.
	if _, err := q.ClaimResourceForExtraction(ctx, r.ID); !errors.Is(err, pgx.ErrNoRows) {
		t.Errorf("a second claim: %v, want no rows", err)
	}

	html := "<p>text</p>"
	n, err := q.FinishResourceExtraction(ctx, db.FinishResourceExtractionParams{ID: r.ID, ContentHtml: &html, ExtractionStatus: statusDone})
	if n != 1 || err != nil {
		t.Fatalf("FinishResourceExtraction = %d, %v; want 1 row", n, err)
	}
	if e := readExtraction(t, tx, r.ID); e != (extraction{status: statusDone, html: html}) {
		t.Errorf("after Finish: %+v, want done, its HTML, no reason, no start time", e)
	}
	// Only a 'processing' resource can be finished or given back.
	reason := reasonFailed
	n, err = q.FinishResourceExtraction(ctx, db.FinishResourceExtractionParams{ID: r.ID, ExtractionStatus: statusFailed, ExtractionError: &reason})
	if n != 0 || err != nil {
		t.Errorf("Finish of a done resource = %d, %v; want 0 rows", n, err)
	}
	if n, err := q.ReleaseResourceExtraction(ctx, r.ID); n != 0 || err != nil {
		t.Errorf("Release of a done resource = %d, %v; want 0 rows", n, err)
	}

	// A failed one keeps its reason; a released one is pending again.
	failed := insertResource(t, q, w.ws, w.editor, "b.pdf", "1/b.pdf")
	released := insertResource(t, q, w.ws, w.editor, "c.pdf", "1/c.pdf")
	for _, id := range []int64{failed.ID, released.ID} {
		if _, err := q.ClaimResourceForExtraction(ctx, id); err != nil {
			t.Fatal(err)
		}
	}
	unreadable := reasonUnreadable
	n, err = q.FinishResourceExtraction(ctx, db.FinishResourceExtractionParams{ID: failed.ID, ExtractionStatus: statusFailed, ExtractionError: &unreadable})
	if n != 1 || err != nil {
		t.Fatalf("Finish as failed = %d, %v", n, err)
	}
	if e := readExtraction(t, tx, failed.ID); e != (extraction{status: statusFailed, reason: unreadable}) {
		t.Errorf("the failed one: %+v", e)
	}
	if n, err := q.ReleaseResourceExtraction(ctx, released.ID); n != 1 || err != nil {
		t.Fatalf("Release = %d, %v", n, err)
	}
	if e := readExtraction(t, tx, released.ID); e != (extraction{status: statusPending}) {
		t.Errorf("the released one: %+v, want pending, no start time", e)
	}
}

func TestResetStuckResourcesWithPostgres(t *testing.T) {
	tx := testTx(t)
	q := db.New(tx)
	ctx := context.Background()
	w := newRoleWorkspace(t, q)
	stuck := insertResource(t, q, w.ws, w.editor, "a.pdf", "1/a.pdf")
	busy := insertResource(t, q, w.ws, w.editor, "b.pdf", "1/b.pdf")
	noStart := insertResource(t, q, w.ws, w.editor, "c.pdf", "1/c.pdf")
	for _, id := range []int64{stuck.ID, busy.ID} {
		if _, err := q.ClaimResourceForExtraction(ctx, id); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := tx.Exec(ctx, "UPDATE resources SET processing_started_at = now() - interval '11 minutes' WHERE id = $1", stuck.ID); err != nil {
		t.Fatal(err)
	}
	setStatus(t, tx, noStart.ID, statusProcessing) // processing, without a start time

	cutoff := time.Now().Add(-stuckAfter)
	if n, err := q.ResetStuckResources(ctx, &cutoff); err != nil || n < 2 {
		t.Fatalf("ResetStuckResources = %d, %v; want at least the 2 stuck ones", n, err)
	}
	for id, want := range map[int64]extraction{
		stuck.ID:   {status: statusPending},
		noStart.ID: {status: statusPending},
		busy.ID:    {status: statusProcessing, started: true},
	} {
		if e := readExtraction(t, tx, id); e != want {
			t.Errorf("resource %d: %+v, want %+v", id, e, want)
		}
	}
}

func TestListResourcesToProcessWithPostgres(t *testing.T) {
	tx := testTx(t)
	q := db.New(tx)
	ctx := context.Background()
	w := newRoleWorkspace(t, q)
	add := func(status string) int64 {
		r := insertResource(t, q, w.ws, w.editor, "a.pdf", "1/a.pdf")
		setStatus(t, tx, r.ID, status)
		return r.ID
	}
	done := add(statusDone)
	pending := add(statusPending) // newer than done, and still listed first
	failed := add(statusFailed)
	skipped := add(statusSkipped)
	processing := add(statusProcessing)
	old := add(statusDone)
	if _, err := tx.Exec(ctx, "UPDATE resources SET created_at = now() - interval '3 days' WHERE id = $1", old); err != nil {
		t.Fatal(err)
	}
	withCopy := add(statusDone)
	name, uri, expires := "files/x", "https://gemini.test/files/x", time.Now().Add(time.Hour)
	if _, err := q.SaveResourceGeminiFile(ctx, db.SaveResourceGeminiFileParams{
		ID: withCopy, GeminiFileName: &name, GeminiFileUri: &uri, GeminiExpiresAt: &expires,
	}); err != nil {
		t.Fatal(err)
	}
	mine := []int64{pending, done, failed, skipped, processing, old, withCopy}

	list := func(withGemini bool) []int64 {
		t.Helper()
		// A limit past every row the database may hold.
		ids, err := q.ListResourcesToProcess(ctx, db.ListResourcesToProcessParams{
			WithGemini: withGemini, Since: time.Now().Add(-geminiWindow), Limit: 1_000_000,
		})
		if err != nil {
			t.Fatal(err)
		}
		return slices.DeleteFunc(ids, func(id int64) bool { return !slices.Contains(mine, id) })
	}
	// The pending one first: the copies of many files must not fill the
	// limit before a text that waits.
	if got, want := list(true), []int64{pending, done, failed, skipped}; !slices.Equal(got, want) {
		t.Errorf("with Gemini: %v, want %v: the pending one, then the recent ones without a copy that no one works on, oldest first", got, want)
	}
	if got, want := list(false), []int64{pending}; !slices.Equal(got, want) {
		t.Errorf("without Gemini: %v, want %v", got, want)
	}
	ids, err := q.ListResourcesToProcess(ctx, db.ListResourcesToProcessParams{WithGemini: true, Since: time.Now().Add(-geminiWindow), Limit: 1})
	if err != nil || len(ids) != 1 {
		t.Errorf("with a limit of 1: %v, %v", ids, err)
	}
}

func TestSaveResourceGeminiFileWithPostgres(t *testing.T) {
	tx := testTx(t)
	q := db.New(tx)
	ctx := context.Background()
	w := newRoleWorkspace(t, q)
	r := insertResource(t, q, w.ws, w.editor, "a.pdf", "1/a.pdf")
	expires := time.Now().Add(47 * time.Hour).UTC().Truncate(time.Microsecond)
	save := func(old *string, name string) int64 {
		t.Helper()
		uri := "https://gemini.test/" + name
		n, err := q.SaveResourceGeminiFile(ctx, db.SaveResourceGeminiFileParams{
			ID: r.ID, OldName: old, GeminiFileName: &name, GeminiFileUri: &uri, GeminiExpiresAt: &expires,
		})
		if err != nil {
			t.Fatal(err)
		}
		return n
	}
	one, wrong := "files/one", "files/wrong"
	if n := save(nil, "files/one"); n != 1 {
		t.Errorf("the first copy: %d rows, want 1", n)
	}
	if n := save(nil, "files/two"); n != 0 {
		t.Errorf("a copy that saw none, when there is one now: %d rows, want 0", n)
	}
	if n := save(&wrong, "files/two"); n != 0 {
		t.Errorf("a copy that saw another one: %d rows, want 0", n)
	}
	if n := save(&one, "files/two"); n != 1 {
		t.Errorf("a copy that saw the current one: %d rows, want 1", n)
	}
	got, err := q.GetResourceForProcessing(ctx, r.ID)
	if err != nil || deref(got.GeminiFileName) != "files/two" || deref(got.GeminiFileUri) != "https://gemini.test/files/two" ||
		got.GeminiExpiresAt == nil || !got.GeminiExpiresAt.Equal(expires) || got.ExtractionStatus != statusPending {
		t.Errorf("GetResourceForProcessing = %+v, %v; want the second copy", got, err)
	}
	if _, err := q.GetResourceForProcessing(ctx, -1); !errors.Is(err, pgx.ErrNoRows) {
		t.Errorf("GetResourceForProcessing of no resource: %v, want no rows", err)
	}
}

// noSweep is the real repository without the sweeper's two queries, which
// look at every row of the table: the test database may hold rows that a
// test processor must not touch, like the files of the developer's own
// uploads, which it would not find in its temp folder.
type noSweep struct{ Repositories }

func (noSweep) ResetStuck(context.Context, time.Time) (int64, error) { return 0, nil }

func (noSweep) ListToProcess(context.Context, bool, time.Time, int32) ([]int64, error) {
	return nil, nil
}

// The day's "done when", on a real database: a PDF uploaded through the
// service has its text and its Gemini copy a moment later, from the
// processor's workers. On the pool: the workers run their own queries at the
// same time, which one transaction could not take.
func TestAnUploadedPDFIsProcessedWithPostgres(t *testing.T) {
	pool := testPool(t)
	q := db.New(pool)
	ctx := context.Background()
	owner := committedUser(t, pool) // its delete at the end deletes the workspace and the resource
	ws := newWorkspace(t, q, owner)
	files, err := storage.NewLocalStorage(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	gemini := &aitest.FakeFileStore{}
	logger := slog.New(slog.DiscardHandler)
	repo := NewRepository(pool)
	proc := NewProcessor(noSweep{repo}, files, gemini, logger, 2)
	proc.Start(ctx)
	defer func() {
		stopCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		_ = proc.Stop(stopCtx)
	}()
	svc := NewService(repo, files, proc, logger, testMaxBytes)

	res, err := svc.Upload(ctx, owner, ws, "cells.pdf", bytes.NewReader(extracttest.PDF("The cell\nis the unit of life.")))
	if err != nil || res.ExtractionStatus != statusPending {
		t.Fatalf("Upload = %+v, %v; want a pending resource", res, err)
	}
	waitFor(t, "the processor", func() bool {
		r, err := q.GetResourceForProcessing(ctx, res.ID)
		return err == nil && r.ExtractionStatus == statusDone && r.GeminiFileUri != nil
	})
	want := `<section data-page="1"><p>The cell<br>is the unit of life.</p></section>`
	if e := readExtraction(t, pool, res.ID); e != (extraction{status: statusDone, html: want}) {
		t.Errorf("the resource: %+v, want done with %q", e, want)
	}
	if ups := gemini.Uploads(); len(ups) != 1 || ups[0].DisplayName != "resource-"+strconv.FormatInt(res.ID, 10) {
		t.Errorf("uploads = %+v, want the PDF once", ups)
	}
}
