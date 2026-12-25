package resource

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/aytan04/studya/internal/ai"
)

// expireRefusal moves the refusal of the resource into the past, as if
// refuseFor had gone by.
func (pt *procTest) expireRefusal(id int64) {
	pt.p.mu.Lock()
	defer pt.p.mu.Unlock()
	pt.p.refused[id] = time.Now().Add(-time.Second)
}

// A file that Gemini refuses is not uploaded again by EnsureGeminiFile: the
// next call is ErrRefused at once. refuseFor later, it is tried again.
func TestEnsureGeminiFileDoesNotRetryARefusedFile(t *testing.T) {
	pt := newProcTest(t)
	pt.gemini.UploadErrs = []error{errors.New("400 INVALID_ARGUMENT: unsupported file")}
	id := pt.add("application/pdf", statusDone, []byte("%PDF"))
	res := pt.repo.row(id).Resource
	ctx := context.Background()

	if _, err := pt.p.EnsureGeminiFile(ctx, res); err == nil || errors.Is(err, ErrRefused) {
		t.Fatalf("first call: err = %v, want Gemini's own error", err)
	}
	pt.p.mu.Lock()
	until := pt.p.refused[id]
	pt.p.mu.Unlock()
	if left := time.Until(until); left < refuseFor-time.Minute || left > refuseFor {
		t.Errorf("refused for %v more, want %v", left, refuseFor)
	}
	if _, err := pt.p.EnsureGeminiFile(ctx, res); !errors.Is(err, ErrRefused) {
		t.Fatalf("second call: err = %v, want ErrRefused", err)
	}
	if n := len(pt.gemini.Uploads()); n != 1 {
		t.Errorf("%d uploads, want 1: none after the refusal", n)
	}

	pt.expireRefusal(id)
	ref, err := pt.p.EnsureGeminiFile(ctx, res)
	if err != nil || ref.URI != "https://gemini.test/v1/files/fake-1" {
		t.Fatalf("after refuseFor: %+v, %v; want a new copy", ref, err)
	}
	if n := len(pt.gemini.Uploads()); n != 2 || pt.p.isRefused(id) {
		t.Errorf("%d uploads, refused %v; want 2, and the refusal forgotten", n, pt.p.isRefused(id))
	}
}

// A passing trouble (Gemini is down) is no refusal: the next call tries again.
func TestEnsureGeminiFileRetriesWhenGeminiWasDown(t *testing.T) {
	pt := newProcTest(t)
	pt.gemini.UploadErrs = []error{ai.ErrUnavailable}
	id := pt.add("application/pdf", statusDone, []byte("%PDF"))
	res := pt.repo.row(id).Resource
	if _, err := pt.p.EnsureGeminiFile(context.Background(), res); !errors.Is(err, ai.ErrUnavailable) {
		t.Fatalf("first call: err = %v, want ai.ErrUnavailable", err)
	}
	if _, err := pt.p.EnsureGeminiFile(context.Background(), res); err != nil {
		t.Errorf("second call: err = %v, want a new copy", err)
	}
}

// The sweeper's jobs skip a refused file too, until refuseFor has gone by.
func TestProcessTriesARefusedFileAgainLater(t *testing.T) {
	pt := newProcTest(t)
	pt.gemini.UploadErrs = []error{errors.New("400 INVALID_ARGUMENT: unsupported file")}
	id := pt.add("image/png", statusSkipped, []byte("\x89PNG\r\n\x1a\n...."))
	pt.process(id)
	pt.process(id) // as after the next sweep
	if n := len(pt.gemini.Uploads()); n != 1 {
		t.Fatalf("%d uploads, want 1", n)
	}
	pt.expireRefusal(id)
	pt.process(id)
	pt.wantCopy(id, true)
}
