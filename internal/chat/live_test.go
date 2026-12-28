package chat

import (
	"cmp"
	"context"
	"log/slog"
	"os"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/aytan04/studya/internal/ai"
)

// TestLiveTutor asks the real Gemini API one question through the tutor,
// with the real instruction and the real settings, and no files: "Say
// hello in one word". It checks that the answer came in at least one
// chunk, and was saved whole, complete. It runs only when GEMINI_API_KEY is
// set and RUN_GEMINI_TESTS=1, so the normal tests never use the free tier:
//
//	set -a; . ./.env; set +a
//	RUN_GEMINI_TESTS=1 go test -count=1 -run Live ./internal/chat/
//
// It makes one call of the model. It logs only how many chunks and
// characters came, never the answer; on a failure also the tutor's log,
// which says why (a key that Gemini refuses: error_class=bad_api_key).
func TestLiveTutor(t *testing.T) {
	key := os.Getenv("GEMINI_API_KEY")
	if key == "" || os.Getenv("RUN_GEMINI_TESTS") != "1" {
		t.Skip("set GEMINI_API_KEY and RUN_GEMINI_TESTS=1 to test against the real Gemini API")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	g, err := ai.NewGemini(ctx, key, cmp.Or(os.Getenv("GEMINI_MODEL"), "gemini-3.1-flash-lite"), slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatalf("NewGemini: %v", err)
	}
	tt := newTutorTest(t)
	tt.repo.files[bench] = nil // the fake's file URIs mean nothing to Gemini
	tt.tutor = NewTutor(tt.repo, tt.files, g, tt.locks, nil, tt.out, tt.tutor.logger)
	if err := tt.tutor.SendMessage(ctx, member, tt.chatID, "Say hello in one word", "live"); err != nil {
		t.Fatal(err)
	}
	chunks, a := tt.out.chunks(), tt.answerOf(t)
	if len(chunks) == 0 || strings.TrimSpace(a.Content) == "" || a.Content != strings.Join(chunks, "") || a.Status != "complete" {
		t.Errorf("%d chunks, a saved answer of %d characters, %q (%s); want at least one chunk, all of them saved, complete",
			len(chunks), utf8.RuneCountInString(a.Content), a.Status, a.ErrorCode)
		// The tutor's log says why: the error's class and the API's own
		// message, and never a text.
		t.Logf("the tutor's log:\n%s", tt.logs)
	}
	t.Logf("%d chunks, %d characters", len(chunks), utf8.RuneCountInString(a.Content))
}
