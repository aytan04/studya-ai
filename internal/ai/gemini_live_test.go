package ai

import (
	"cmp"
	"context"
	"errors"
	"log/slog"
	"os"
	"strings"
	"testing"
	"time"

	"google.golang.org/genai"
)

// TestLiveGeminiFiles talks to the real Gemini API. It runs only when
// GEMINI_API_KEY is set and RUN_GEMINI_TESTS=1, so the normal tests never use
// the network or the free tier's limits:
//
//	RUN_GEMINI_TESTS=1 go test -count=1 -run Live ./internal/ai/
//
// with GEMINI_API_KEY in the environment (source .env first). It uploads a
// tiny text file, checks that the file is ACTIVE, deletes it, and checks that
// it is gone. It asks the model nothing.
func TestLiveGeminiFiles(t *testing.T) {
	key := os.Getenv("GEMINI_API_KEY")
	if key == "" || os.Getenv("RUN_GEMINI_TESTS") != "1" {
		t.Skip("set GEMINI_API_KEY and RUN_GEMINI_TESTS=1 to test against the real Gemini API")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	g, err := NewGemini(ctx, key, cmp.Or(os.Getenv("GEMINI_MODEL"), "gemini-3.1-flash-lite"), slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatalf("NewGemini: %v", err)
	}

	f, err := g.Upload(ctx, strings.NewReader("The capital of Azerbaijan is Baku."), "text/plain", "studya-live-test")
	if err != nil {
		t.Fatalf("Upload: %v (%s)", err, ErrorClass(err))
	}
	deleted := false
	t.Cleanup(func() {
		if !deleted { // the test failed before its delete: do not leave the file
			_ = g.Delete(context.Background(), f.Name)
		}
	})
	if f.URI == "" || f.MIMEType != "text/plain" || time.Until(f.ExpiresAt) < 40*time.Hour {
		t.Errorf("the upload: %+v, want a URI, text/plain, and about 48 hours", f)
	}
	got, err := g.getFile(ctx, f.Name)
	if err != nil || got.State != genai.FileStateActive {
		t.Fatalf("the uploaded file: %v (%v), want it ACTIVE", got, err)
	}

	if err := g.Delete(ctx, f.Name); err != nil {
		t.Fatalf("Delete: %v (%s)", err, ErrorClass(err))
	}
	deleted = true
	if _, err := g.getFile(ctx, f.Name); !errors.Is(err, errFileGone) {
		t.Errorf("after Delete, getting the file gave %v, want it gone", err)
	}
}
