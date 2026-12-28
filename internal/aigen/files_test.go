package aigen

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aytan04/studya/internal/ai"
	"github.com/aytan04/studya/internal/resource"
	"github.com/aytan04/studya/internal/response"
)

// wantAppError fails the test unless err is an AppError with this status
// and message.
func wantAppError(t *testing.T, err error, status int, message string) {
	t.Helper()
	var e *response.AppError
	if !errors.As(err, &e) || e.Status != status || e.Message != message {
		t.Fatalf("got %v, want %d %q", err, status, message)
	}
}

// file is a resource with only what the code reads: its id and status.
func file(id int64, status string) resource.Resource {
	return resource.Resource{ID: id, ExtractionStatus: status}
}

// files are n done files, with the ids 1 to n.
func files(n int) []resource.Resource {
	list := make([]resource.Resource, 0, n)
	for i := range n {
		list = append(list, file(int64(i+1), "done"))
	}
	return list
}

func ids(list []resource.Resource) []int64 {
	out := []int64{}
	for _, f := range list {
		out = append(out, f.ID)
	}
	return out
}

// messages are the 400s of the tests: each names its case, so that a test
// sees which one came.
var messages = FileMessages{None: "no file", Unreadable: "none can be read", TooMany: "too many"}

const stillProcessing = "Some files are still being processed. Try again in a moment."

func TestUsableFiles(t *testing.T) {
	tests := []struct {
		name    string
		files   []resource.Resource
		want    []int64 // the ids returned, in order
		status  int     // of the error; 0: none
		message string
	}{
		{"no file", nil, nil, http.StatusBadRequest, "no file"},
		{"an empty list", []resource.Resource{}, nil, http.StatusBadRequest, "no file"},
		{"done and skipped (an image) are read, failed is left out",
			[]resource.Resource{file(1, "done"), file(2, "skipped"), file(3, "failed")}, []int64{1, 2}, 0, ""},
		{"the order stays", []resource.Resource{file(3, "done"), file(1, "skipped"), file(2, "done")}, []int64{3, 1, 2}, 0, ""},
		{"a file still pending", []resource.Resource{file(1, "done"), file(2, "pending")}, nil, http.StatusConflict, stillProcessing},
		{"a file still processing, after a failed one",
			[]resource.Resource{file(1, "failed"), file(2, "processing")}, nil, http.StatusConflict, stillProcessing},
		{"only failed files", []resource.Resource{file(1, "failed"), file(2, "failed")}, nil, http.StatusBadRequest, "none can be read"},
		{"MaxFiles files that can be read, and a failed one", append(files(MaxFiles), file(99, "failed")),
			ids(files(MaxFiles)), 0, ""},
		{"one file more than MaxFiles", files(MaxFiles + 1), nil, http.StatusBadRequest, "too many"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := UsableFiles(tt.files, messages)
			if tt.status != 0 {
				wantAppError(t, err, tt.status, tt.message)
				if got != nil {
					t.Errorf("got the files %v with the error", ids(got))
				}
				return
			}
			if err != nil || !slices.Equal(ids(got), tt.want) {
				t.Errorf("UsableFiles = %v, %v; want %v", ids(got), err, tt.want)
			}
		})
	}
}

// fakeFiles is a GeminiFiles in memory. The copy of file id is
// "gemini://<id>", after delays[id]; errs[id] gives that file an error
// instead.
type fakeFiles struct {
	delays map[int64]time.Duration
	errs   map[int64]error

	mu      sync.Mutex
	running int // copies being made now
	most    int // the most copies made at the same time
	asked   []int64
}

func (f *fakeFiles) EnsureGeminiFile(ctx context.Context, res resource.Resource) (ai.FileRef, error) {
	f.mu.Lock()
	f.running++
	f.most = max(f.most, f.running)
	f.asked = append(f.asked, res.ID)
	f.mu.Unlock()
	defer func() {
		f.mu.Lock()
		f.running--
		f.mu.Unlock()
	}()
	if d := f.delays[res.ID]; d > 0 {
		timer := time.NewTimer(d)
		defer timer.Stop()
		select {
		case <-timer.C:
		case <-ctx.Done():
			return ai.FileRef{}, ctx.Err()
		}
	}
	if err := f.errs[res.ID]; err != nil {
		return ai.FileRef{}, err
	}
	return refOf(res.ID), nil
}

func refOf(id int64) ai.FileRef {
	return ai.FileRef{URI: fmt.Sprintf("gemini://%d", id), MIMEType: "application/pdf"}
}

func refsOf(list ...int64) []ai.FileRef {
	refs := []ai.FileRef{}
	for _, id := range list {
		refs = append(refs, refOf(id))
	}
	return refs
}

// logger writes the log to a buffer, as text.
func logger() (*slog.Logger, *bytes.Buffer) {
	logs := &bytes.Buffer{}
	return slog.New(slog.NewTextHandler(logs, nil)), logs
}

// The copies come back in the files' order, though they end in another, and
// at most CopyWorkers are made at the same time.
func TestCopiesKeepTheOrder(t *testing.T) {
	f := &fakeFiles{delays: map[int64]time.Duration{}}
	list := files(10)
	for i, r := range list {
		f.delays[r.ID] = time.Duration(10-i) * 5 * time.Millisecond // the last file is the fastest
	}
	log, _ := logger()
	refs, err := Copies(context.Background(), f, list, log)
	if err != nil || !slices.Equal(refs, refsOf(1, 2, 3, 4, 5, 6, 7, 8, 9, 10)) {
		t.Fatalf("Copies = %v, %v; want the 10 copies in order", refs, err)
	}
	if f.most != CopyWorkers {
		t.Errorf("at most %d copies at the same time, want %d", f.most, CopyWorkers)
	}
}

// A file whose copy fails for a reason of its own is left out, with a
// warning that names it; the others are used.
func TestCopiesLeaveOutAFileThatFails(t *testing.T) {
	f := &fakeFiles{errs: map[int64]error{
		2: resource.ErrNotFound,                                  // deleted a moment ago
		3: fmt.Errorf("copy: %w", resource.ErrRefused),           // Gemini refused it a moment ago
		4: errors.New("Error 400, Message: the file is invalid"), // Gemini refuses it now
	}}
	log, logs := logger()
	refs, err := Copies(context.Background(), f, files(5), log)
	if err != nil || !slices.Equal(refs, refsOf(1, 5)) {
		t.Fatalf("Copies = %v, %v; want the copies of files 1 and 5", refs, err)
	}
	lines := strings.Split(strings.TrimSpace(logs.String()), "\n")
	if len(lines) != 3 {
		t.Fatalf("%d log lines, want 3 warnings:\n%s", len(lines), logs)
	}
	for _, id := range []string{"2", "3", "4"} {
		i := slices.IndexFunc(lines, func(l string) bool { return strings.Contains(l, "resource_id="+id+" ") })
		if i < 0 || !strings.Contains(lines[i], "level=WARN") || !strings.Contains(lines[i], "error_class=other") {
			t.Errorf("no warning for file %s:\n%s", id, logs)
		}
	}
}

// When every copy fails for a reason of its own, the list is empty, and it
// is no error: the feature answers its own 400.
func TestCopiesWithNoFileLeft(t *testing.T) {
	f := &fakeFiles{errs: map[int64]error{1: resource.ErrNotFound, 2: resource.ErrRefused}}
	log, _ := logger()
	refs, err := Copies(context.Background(), f, files(2), log)
	if err != nil || refs == nil || len(refs) != 0 {
		t.Errorf("Copies = %#v, %v; want an empty list", refs, err)
	}
}

// An error that would hit every file stops the copies, and comes back as it
// is, for aierr.Map. Nothing is logged: the feature logs the error.
func TestCopiesStop(t *testing.T) {
	for _, stop := range []error{ai.ErrNotConfigured, ai.ErrRateLimited, ai.ErrUnavailable, ai.ErrBadAPIKey, ai.ErrBadModel,
		context.Canceled, context.DeadlineExceeded} {
		t.Run(stop.Error(), func(t *testing.T) {
			f := &fakeFiles{errs: map[int64]error{2: fmt.Errorf("upload: %w", stop)}}
			log, logs := logger()
			refs, err := Copies(context.Background(), f, files(3), log)
			if !errors.Is(err, stop) || refs != nil {
				t.Errorf("Copies = %v, %v; want %v", refs, err, stop)
			}
			if logs.Len() != 0 {
				t.Errorf("got log %q, want none", logs)
			}
		})
	}
}

// Once one copy stops them all, the copies still running are cancelled:
// none of them waits for its end.
func TestCopiesStopTheOthersAtOnce(t *testing.T) {
	f := &fakeFiles{
		errs:   map[int64]error{1: ai.ErrRateLimited},
		delays: map[int64]time.Duration{2: 30 * time.Second, 3: 30 * time.Second},
	}
	log, _ := logger()
	start := time.Now()
	if _, err := Copies(context.Background(), f, files(3), log); !errors.Is(err, ai.ErrRateLimited) {
		t.Fatalf("Copies = %v, want ai.ErrRateLimited", err)
	}
	if took := time.Since(start); took > 10*time.Second {
		t.Errorf("Copies took %v: the other copies were not cancelled", took)
	}
}

// stopsGeneration knows the errors that would hit every file, also wrapped,
// and no other.
func TestStopsGeneration(t *testing.T) {
	for _, err := range []error{ai.ErrNotConfigured, ai.ErrRateLimited, ai.ErrUnavailable, ai.ErrBadAPIKey, ai.ErrBadModel,
		context.Canceled, context.DeadlineExceeded, fmt.Errorf("copy file 3: %w", ai.ErrRateLimited)} {
		if !stopsGeneration(err) {
			t.Errorf("stopsGeneration(%v) = false, want true", err)
		}
	}
	for _, err := range []error{resource.ErrNotFound, resource.ErrRefused, ai.ErrInvalidOutput, ai.ErrTruncated,
		errors.New("Error 400, Message: the file is invalid")} {
		if stopsGeneration(err) {
			t.Errorf("stopsGeneration(%v) = true, want false", err)
		}
	}
}

// CopiesOrSkip never stops: an error that would stop Copies leaves out only
// its own file, the others are made, in the files' order, and it counts the
// files it left out.
func TestCopiesOrSkip(t *testing.T) {
	f := &fakeFiles{errs: map[int64]error{
		2: ai.ErrRateLimited,
		4: fmt.Errorf("upload: %w", context.DeadlineExceeded),
		5: resource.ErrNotFound,
	}}
	log, logs := logger()
	refs, skipped := CopiesOrSkip(context.Background(), f, files(6), log)
	if !slices.Equal(refs, refsOf(1, 3, 6)) || skipped != 3 {
		t.Errorf("CopiesOrSkip = %v, %d; want 1, 3, 6 and 3 left out", refs, skipped)
	}
	if n := strings.Count(logs.String(), "a file is left out of the AI request"); n != 3 {
		t.Errorf("%d warnings, want one for each file left out:\n%s", n, logs)
	}
	refs, skipped = CopiesOrSkip(context.Background(), f, nil, log)
	if len(refs) != 0 || skipped != 0 {
		t.Errorf("no files: %v, %d", refs, skipped)
	}
}

// A ctx that ends while the copies are being made leaves out the ones not
// made yet, and keeps the ones made.
func TestCopiesOrSkipWithAnEndedContext(t *testing.T) {
	f := &fakeFiles{delays: map[int64]time.Duration{2: 30 * time.Second}}
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	log, _ := logger()
	start := time.Now()
	refs, skipped := CopiesOrSkip(ctx, f, files(3), log)
	if !slices.Equal(refs, refsOf(1, 3)) || skipped != 1 || time.Since(start) > 10*time.Second {
		t.Errorf("CopiesOrSkip = %v, %d after %v; want 1 and 3, 1 left out, at once", refs, skipped, time.Since(start))
	}
}
