package question

import (
	"cmp"
	"context"
	"log/slog"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/aytan04/studya/internal/ai"
)

// liveNotes is the tiny study text of TestLiveGenerate.
const liveNotes = `Photosynthesis is the process by which green plants make their own food.
It takes place in the chloroplasts, which hold the green pigment chlorophyll.
Plants take in carbon dioxide from the air and water from the soil.
With the energy of sunlight, they turn these into glucose, and they release oxygen.
The plant uses glucose for energy, and to build starch and cellulose.`

// TestLiveGenerate asks the real Gemini API for 3 questions about a tiny
// text file, with the real system instruction, prompt and schema, and checks
// that every question the model wrote follows the rules (Normalize). It runs
// only when GEMINI_API_KEY is set and RUN_GEMINI_TESTS=1, so the normal tests
// never use the free tier:
//
//	set -a; . ./.env; set +a
//	RUN_GEMINI_TESTS=1 go test -count=1 -run Live ./internal/question/
//
// It uses one upload and one call of the model, and deletes the file again.
// On a failure it names the rule that a question broke, never the question.
func TestLiveGenerate(t *testing.T) {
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
	f, err := g.Upload(ctx, strings.NewReader(liveNotes), "text/plain", "studya-live-questions")
	if err != nil {
		t.Fatalf("Upload: %v (%s)", err, ai.ErrorClass(err))
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if err := g.Delete(ctx, f.Name); err != nil {
			t.Errorf("Delete %s: %v (Gemini deletes it after 48 hours anyway)", f.Name, err)
		}
	})

	p, err := newPlan(GenerateRequest{WorkbenchID: 1, Count: 3})
	if err != nil {
		t.Fatal(err)
	}
	s := &Service{gen: g}
	var usage ai.Usage
	written, err := s.ask(ctx, p, []ai.FileRef{f.Ref()}, p.count, nil, &usage)
	if err != nil {
		t.Fatalf("the model's answer: %v (%s)", err, ai.ErrorClass(err))
	}
	if len(written) != p.count {
		t.Errorf("the model wrote %d questions, want %d", len(written), p.count)
	}
	for i, q := range written {
		if _, err := Normalize(q, p.types); err != nil {
			t.Errorf("question %d of the model breaks a rule: %v", i+1, err)
		}
	}
	t.Logf("tokens: %d in, %d out, %d thinking", usage.InputTokens, usage.OutputTokens, usage.ThinkingTokens)
}
