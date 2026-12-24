package server

import (
	"bytes"
	"context"
	"fmt"
	"image"
	"image/png"
	"log/slog"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aytan04/studya/internal/ai"
	"github.com/aytan04/studya/internal/ai/aitest"
	"github.com/aytan04/studya/internal/extract/extracttest"
	"github.com/aytan04/studya/internal/resource"
)

// The Day 11 check list (HOW I WILL CHECK IT), in code: the app of
// checklist_test.go, with the Processor's workers on a fake Gemini. Its
// sweeper is left out (noSweep): the test database may hold rows of its own,
// which these tests must not touch. Step 8, the restart, is in the resource
// package's TestProcessorWithPostgres.

// noSweep is the real repository without the sweeper's two queries, which
// look at every row of the table.
type noSweep struct{ resource.Repositories }

func (noSweep) ResetStuck(context.Context, time.Time) (int64, error) { return 0, nil }

func (noSweep) ListToProcess(context.Context, bool, time.Time, int32) ([]int64, error) {
	return nil, nil
}

// noKey is a fake Gemini that says it has no key, as ai.Gemini does without
// GEMINI_API_KEY.
type noKey struct{ *aitest.FakeFileStore }

func (noKey) Configured() bool { return false }

// lockedBuffer is a bytes.Buffer that the workers and the requests may write
// to at the same time.
type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

// processing is the check list's app with a started Processor on gemini,
// which is stopped when the test ends. The app's logs go to the buffer.
func processing(t *testing.T, gemini ai.FileStore) (checklist, *lockedBuffer) {
	t.Helper()
	logs := &lockedBuffer{}
	c := newChecklistWith(t, func(d *Deps) {
		d.Logger = slog.New(slog.NewTextHandler(logs, nil))
		proc := resource.NewProcessor(noSweep{resource.NewRepository(d.DB)}, d.Storage, gemini, d.Logger, 2)
		proc.Start(context.Background())
		t.Cleanup(func() {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			_ = proc.Stop(ctx)
		})
		d.Processor = proc
	})
	return c, logs
}

// content polls GET /resources/:id/content as the frontend does, until the
// extraction is over and done says so; for 10 seconds at most.
func (c checklist) content(userID, id int64, done func(resource.ContentResponse) bool) resource.ContentResponse {
	c.t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		status, body := c.send(userID, http.MethodGet, fmt.Sprintf("/resources/%d/content", id), "", nil)
		if status != http.StatusOK {
			c.t.Fatalf("GET /resources/%d/content: %d %s", id, status, body)
		}
		var got resource.ContentResponse
		c.data(body, &got)
		if got.ExtractionStatus != "pending" && got.ExtractionStatus != "processing" && done(got) {
			return got
		}
		if time.Now().After(deadline) {
			c.t.Fatalf("resource %d after 10 seconds: %+v", id, got)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// waitUntil waits until cond holds, for 5 seconds at most.
func waitUntil(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("waited 5 seconds for %s", what)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// geminiName is the name of the resource's Gemini copy, from the database.
func (c checklist) geminiName(id int64) string {
	c.t.Helper()
	var name *string
	if err := c.pool.QueryRow(context.Background(), "SELECT gemini_file_name FROM resources WHERE id = $1", id).Scan(&name); err != nil || name == nil {
		c.t.Fatalf("the Gemini copy of resource %d: %v, %v", id, name, err)
	}
	return *name
}

func TestDay11ChecklistWithPostgres(t *testing.T) {
	gemini := &aitest.FakeFileStore{}
	c, logs := processing(t, gemini)
	ctx := context.Background()
	a, b, outsider := c.user(), c.user(), c.user()
	var ws struct{ ID int64 }
	c.data(c.json("A creates a workspace", a, http.MethodPost, "/workspaces", `{"name":"Biology"}`, http.StatusCreated), &ws)
	if _, err := c.pool.Exec(ctx, "INSERT INTO workspace_members (workspace_id, user_id, role) VALUES ($1, $2, 'member')", ws.ID, b); err != nil {
		t.Fatal(err)
	}
	aiReady := func(r resource.ContentResponse) bool { return r.AIReady }

	// 3 and 4. A PDF with text: a moment later it is done, its HTML holds the
	// text, and the AI features can use it.
	var pdf resource.ResourceResponse
	notes := string(extracttest.WritePDF("Photosynthesis\nPlants make sugar from light."))
	c.data(c.upload("A uploads a PDF", a, ws.ID, "notes.pdf", notes, http.StatusCreated), &pdf)
	got := c.content(a, pdf.ID, aiReady)
	if want := `<section data-page="1"><p>Photosynthesis<br>Plants make sugar from light.</p></section>`; got.HTML == nil ||
		*got.HTML != want || got.ExtractionStatus != "done" || !got.HasText || got.ExtractionError != nil {
		t.Errorf("the PDF: %+v, want done with its text", got)
	}

	// 5. Its row holds the Gemini copy, which lasts about 48 hours.
	var uri string
	var expires time.Time
	if err := c.pool.QueryRow(ctx, "SELECT gemini_file_uri, gemini_expires_at FROM resources WHERE id = $1", pdf.ID).Scan(&uri, &expires); err != nil ||
		uri == "" || time.Until(expires) < 46*time.Hour {
		t.Errorf("the PDF's Gemini copy: %q until %v (%v), want one that lasts about 48 hours", uri, expires, err)
	}

	// 6. A scanned PDF: done, with no text, and the AI features can use it.
	var scanned resource.ResourceResponse
	c.data(c.upload("A uploads a scanned PDF", a, ws.ID, "scan.pdf", string(extracttest.ScannedPDF()), http.StatusCreated), &scanned)
	if got := c.content(a, scanned.ID, aiReady); got.ExtractionStatus != "done" || got.HasText || got.HTML != nil {
		t.Errorf("the scanned PDF: %+v, want done, without text", got)
	}

	// 7. A text file is done with its text; a PNG is skipped, and the AI
	// features can use it.
	var txt, img resource.ResourceResponse
	var pngBuf bytes.Buffer
	if err := png.Encode(&pngBuf, image.NewRGBA(image.Rect(0, 0, 1, 1))); err != nil {
		t.Fatal(err)
	}
	c.data(c.upload("A uploads a text file", a, ws.ID, "notes.txt", "Cells\nare small.", http.StatusCreated), &txt)
	c.data(c.upload("A uploads a PNG", a, ws.ID, "cell.png", pngBuf.String(), http.StatusCreated), &img)
	if got := c.content(a, txt.ID, aiReady); got.ExtractionStatus != "done" || got.HTML == nil || *got.HTML != "<p>Cells<br>are small.</p>" {
		t.Errorf("the text file: %+v, want done with its text", got)
	}
	if got := c.content(a, img.ID, aiReady); got.ExtractionStatus != "skipped" || got.HasText || got.HTML != nil {
		t.Errorf("the PNG: %+v, want skipped, without text", got)
	}

	// B, a member, sees the content too, in exactly the frontend's fields;
	// for C, an outsider, the file does not exist.
	status, body := c.send(b, http.MethodGet, fmt.Sprintf("/resources/%d/content", pdf.ID), "", nil)
	var fields map[string]any
	c.data(body, &fields)
	want := []string{"aiReady", "extractionError", "extractionStatus", "hasText", "html", "id", "mimeType", "originalName"}
	if keys := slices.Sorted(maps.Keys(fields)); status != http.StatusOK || !slices.Equal(keys, want) {
		t.Errorf("B: got %d with the fields %v, want 200 with %v", status, keys, want)
	}
	if status, body := c.send(outsider, http.MethodGet, fmt.Sprintf("/resources/%d/content", pdf.ID), "", nil); status != http.StatusNotFound ||
		c.message(body) != "Resource not found" {
		t.Errorf("C: got %d %s, want 404 Resource not found", status, body)
	}

	// 10. A deletes the PDF: its Gemini copy is deleted, and the log says so.
	pdfCopy := c.geminiName(pdf.ID)
	c.json("A deletes the PDF", a, http.MethodDelete, fmt.Sprintf("/resources/%d", pdf.ID), "", http.StatusOK)
	waitUntil(t, "the delete of the PDF's copy", func() bool { return slices.Contains(gemini.Deleted(), pdfCopy) })
	// The log comes just after the delete.
	line := fmt.Sprintf(`msg="a Gemini copy is deleted" resource_id=%d file=%s`, pdf.ID, pdfCopy)
	waitUntil(t, "the log line "+line, func() bool { return strings.Contains(logs.String(), line) })

	// A deletes the workspace: the Gemini copies of all its files are deleted,
	// and so are the files.
	copies := []string{c.geminiName(scanned.ID), c.geminiName(txt.ID), c.geminiName(img.ID)}
	c.json("A deletes the workspace", a, http.MethodDelete, fmt.Sprintf("/workspaces/%d", ws.ID), "", http.StatusOK)
	waitUntil(t, "the deletes of the workspace's copies", func() bool {
		deleted := gemini.Deleted()
		return !slices.ContainsFunc(copies, func(name string) bool { return !slices.Contains(deleted, name) })
	})
	if left := c.filesOf(ws.ID); len(left) != 0 {
		t.Errorf("the workspace's folder still holds %v", left)
	}
}

// 9. Without a key, a PDF is done with its text all the same, and the AI
// features cannot use it.
func TestDay11WithoutAKeyWithPostgres(t *testing.T) {
	gemini := &aitest.FakeFileStore{}
	c, _ := processing(t, noKey{gemini})
	a := c.user()
	var ws struct{ ID int64 }
	c.data(c.json("A creates a workspace", a, http.MethodPost, "/workspaces", `{"name":"Biology"}`, http.StatusCreated), &ws)
	var pdf resource.ResourceResponse
	c.data(c.upload("A uploads a PDF", a, ws.ID, "notes.pdf", string(extracttest.WritePDF("Cells")), http.StatusCreated), &pdf)
	got := c.content(a, pdf.ID, func(resource.ContentResponse) bool { return true })
	if got.ExtractionStatus != "done" || got.HTML == nil || *got.HTML != `<section data-page="1"><p>Cells</p></section>` || got.AIReady {
		t.Errorf("the PDF: %+v, want done with its text, not ready for AI", got)
	}
	if ups := gemini.Uploads(); len(ups) != 0 {
		t.Errorf("%d uploads to Gemini without a key, want none", len(ups))
	}
}
