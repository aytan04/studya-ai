package question

import (
	"log/slog"
	"slices"
	"testing"

	"github.com/aytan04/studya/internal/ai/fakeai"
)

// The fake AI provider of development (AI_PROVIDER=fake) answers the real
// service, with its real prompt and schema, with questions that pass its
// rules: as many as asked, of the types and the difficulty asked, and a
// second generation in the same workbench repeats none of the first.
func TestTheFakeAIProviderWritesQuestionsTheServiceKeeps(t *testing.T) {
	for _, req := range []GenerateRequest{
		{}, // the defaults: 10 questions, every type, mixed
		{Count: 1, Types: []string{"true_false"}, Difficulty: "easy"},
		{Count: 20, Types: []string{"multiple_choice", "short_answer"}, Difficulty: "hard"},
	} {
		st := newSvcTest(t)
		st.svc = NewService(st.repo, st.files, &fakeai.Generator{}, st.locks, st.limits(), slog.New(slog.DiscardHandler))
		p, err := newPlan(req)
		if err != nil {
			t.Fatal(err)
		}
		seen := map[string]bool{}
		for round := 1; round <= 2; round++ {
			got, err := st.generate(editor, req)
			if err != nil || got.Requested != p.count || got.Created != p.count {
				t.Fatalf("%+v, generation %d: requested %d, created %d, %v; want %d of them", req, round, got.Requested, got.Created, err, p.count)
			}
			for _, q := range got.Questions {
				if !slices.Contains(p.types, Type(q.Type)) || (p.difficulty != mixed && q.Difficulty != p.difficulty) {
					t.Errorf("%+v: a %s question of difficulty %s, want %v and %s", req, q.Type, q.Difficulty, p.types, p.difficulty)
				}
				if seen[dedupKey(q.Text)] {
					t.Errorf("%+v, generation %d repeats %q", req, round, q.Text)
				}
				seen[dedupKey(q.Text)] = true
			}
		}
	}
}

// A regeneration with the fake gets one new question, of the old one's type
// and difficulty.
func TestTheFakeAIProviderRegenerates(t *testing.T) {
	rt := newRegenTest(t)
	rt.svc = NewService(rt.repo, rt.files, &fakeai.Generator{}, rt.locks, rt.limits(), slog.New(slog.DiscardHandler))
	got, err := rt.regenerate(editor, RegenerateRequest{})
	if err != nil || got.ID != rt.id || got.Type != rt.old.Type || got.Difficulty != rt.old.Difficulty || got.Text == rt.old.Text {
		t.Errorf("Regenerate = %+v, %v; want a new %s question of difficulty %s", got, err, rt.old.Type, rt.old.Difficulty)
	}
}
