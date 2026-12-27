package flashcard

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
const liveNotes = `The cell is the smallest unit of life. Every living thing is made of one cell or more.
The cell membrane controls what goes into the cell and what comes out of it.
The nucleus holds the DNA, which carries the instructions of the cell.
Mitochondria release the energy of food: they make ATP.
Ribosomes make proteins. The cell wall of a plant cell is made of cellulose.`

// TestLiveGenerate asks the real Gemini API for 5 flashcards about a tiny
// text file, with the real system instruction, prompt and schema, and checks
// that every card the model wrote can be saved (NormalizeCard, and no front
// twice), and that the set has a title and a description. It runs only when
// GEMINI_API_KEY is set and RUN_GEMINI_TESTS=1, so the normal tests never
// use the free tier:
//
//	set -a; . ./.env; set +a
//	RUN_GEMINI_TESTS=1 go test -count=1 -run Live ./internal/flashcard/
//
// It uses one upload and one call of the model, and deletes the file again.
// On a failure it names the rules that cards broke, never the cards.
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
	f, err := g.Upload(ctx, strings.NewReader(liveNotes), "text/plain", "studya-live-flashcards")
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

	p, err := newPlan(GenerateRequest{Count: 5})
	if err != nil {
		t.Fatal(err)
	}
	s := &Service{gen: g}
	var usage ai.Usage
	got, err := s.ask(ctx, p, []ai.FileRef{f.Ref()}, p.count, nil, &usage)
	if err != nil {
		t.Fatalf("the model's answer: %v (%s)", err, ai.ErrorClass(err))
	}
	if len(got.Cards) != p.count {
		t.Errorf("the model wrote %d cards, want %d", len(got.Cards), p.count)
	}
	dropped := map[string]int{}
	if kept := accept(got.Cards, map[string]bool{}, p.count, dropped); len(kept) != len(got.Cards) {
		t.Errorf("%d of the model's %d cards cannot be saved; the rules they broke: %v", len(got.Cards)-len(kept), len(got.Cards), dropped)
	}
	if strings.TrimSpace(got.Title) == "" || strings.TrimSpace(got.Description) == "" {
		t.Errorf("the set has a title of %d characters and a description of %d; want both", length(got.Title), length(got.Description))
	}
	t.Logf("tokens: %d in, %d out, %d thinking", usage.InputTokens, usage.OutputTokens, usage.ThinkingTokens)
}
