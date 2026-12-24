package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/aytan04/studya/internal/ai"
	"github.com/aytan04/studya/internal/ai/aitest"
)

// These tests run check on fakes: they never talk to Gemini. The real check
// is `go run ./cmd/aicheck`.

func TestCheck(t *testing.T) {
	files := &aitest.FakeFileStore{}
	gen := &aitest.FakeGenerator{Text: " Baku.\n"}
	var out bytes.Buffer
	if err := check(context.Background(), &out, files, gen, "gemini-x"); err != nil {
		t.Fatalf("check: %v\n%s", err, out.String())
	}

	ups := files.Uploads()
	if len(ups) != 1 || string(ups[0].Data) != testFile || ups[0].MIMEType != "text/plain" {
		t.Fatalf("uploads = %+v, want the test file once, as text/plain", ups)
	}
	calls := gen.Calls()
	if len(calls) != 1 || calls[0].Request.Prompt != question ||
		!slices.Equal(calls[0].Request.FileURIs, []ai.FileRef{ups[0].File.Ref()}) {
		t.Errorf("calls = %+v, want the question with the uploaded file", calls)
	}
	if deleted := files.Deleted(); !slices.Equal(deleted, []string{ups[0].File.Name}) {
		t.Errorf("deleted %v, want the test file", deleted)
	}
	for _, want := range []string{"Model:  gemini-x", "Upload: files/fake-1 is ACTIVE", "Answer: Baku. (", "Time:   ",
		"OK: GEMINI_API_KEY and GEMINI_MODEL work.", "Delete: files/fake-1 is deleted"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("the output lacks %q:\n%s", want, out.String())
		}
	}
}

// An answer that is not "Baku" fails the check, but the file is deleted all
// the same, as after a question that fails, or Ctrl+C.
func TestCheckDeletesTheFileAfterAFailure(t *testing.T) {
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	for _, tt := range []struct {
		label string
		gen   *aitest.FakeGenerator
		ctx   context.Context
		want  string
	}{
		{"a wrong answer", &aitest.FakeGenerator{Text: "Paris"}, context.Background(), `not "Baku"`},
		{"a question that fails", &aitest.FakeGenerator{Err: ai.RateLimitError(30 * time.Second)}, context.Background(),
			"free tier limit reached, wait a minute (Gemini asks to wait 30s)"},
		{"Ctrl+C", &aitest.FakeGenerator{Text: "Baku"}, cancelled, "stopped"},
	} {
		files := &uploadIgnoresCtx{FakeFileStore: &aitest.FakeFileStore{}}
		var out bytes.Buffer
		err := check(tt.ctx, &out, files, tt.gen, "gemini-x")
		if err == nil || !strings.Contains(err.Error(), tt.want) {
			t.Errorf("%s: err = %v, want one that says %q", tt.label, err, tt.want)
		}
		if deleted := files.Deleted(); len(deleted) != 1 {
			t.Errorf("%s: deleted %v, want the test file", tt.label, deleted)
		}
	}
}

// uploadIgnoresCtx uploads even with a context that has ended, so a test can
// end the context between the upload and the question.
type uploadIgnoresCtx struct{ *aitest.FakeFileStore }

func (u *uploadIgnoresCtx) Upload(_ context.Context, r io.Reader, mimeType, displayName string) (ai.UploadedFile, error) {
	return u.FakeFileStore.Upload(context.Background(), r, mimeType, displayName)
}

// A failed upload leaves nothing to delete, and asks nothing.
func TestCheckWhenTheUploadFails(t *testing.T) {
	files := &aitest.FakeFileStore{UploadErrs: []error{fmt.Errorf("upload: %w", ai.ErrBadAPIKey)}}
	gen := &aitest.FakeGenerator{Text: "Baku"}
	var out bytes.Buffer
	err := check(context.Background(), &out, files, gen, "gemini-x")
	if err == nil || !strings.HasPrefix(err.Error(), "check GEMINI_API_KEY") {
		t.Errorf("err = %v, want the hint about the key", err)
	}
	if len(gen.Calls()) != 0 || len(files.Deleted()) != 0 {
		t.Errorf("after a failed upload: %d questions, deleted %v; want none", len(gen.Calls()), files.Deleted())
	}
}

// Each kind of error gets a sentence that says what to do, then its class.
func TestExplain(t *testing.T) {
	for _, tt := range []struct {
		err  error
		want string
	}{
		{ai.ErrNotConfigured, "GEMINI_API_KEY is empty: put your key from Google AI Studio in .env"},
		{ai.ErrRateLimited, "free tier limit reached, wait a minute [rate_limited: "},
		{ai.RateLimitError(time.Minute), "free tier limit reached, wait a minute (Gemini asks to wait 1m0s) [rate_limited: "},
		{ai.ErrBadAPIKey, "check GEMINI_API_KEY: Gemini refuses it [bad_api_key: "},
		{ai.ErrBadModel, "check GEMINI_MODEL: Gemini has no such model for this key [bad_model: "},
		{ai.ErrUnavailable, "Gemini is down or too slow right now: try again later [unavailable: "},
		{context.Canceled, "stopped [canceled: "},
		{errors.New("400 INVALID_ARGUMENT"), "Gemini refused the request [other: call: 400 INVALID_ARGUMENT]"},
	} {
		if got := explain(fmt.Errorf("call: %w", tt.err)).Error(); !strings.HasPrefix(got, tt.want) {
			t.Errorf("explain(%v) = %q, want it to start with %q", tt.err, got, tt.want)
		}
	}
}
