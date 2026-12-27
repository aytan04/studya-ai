package flashcard

import (
	"log/slog"
	"testing"

	"github.com/aytan04/studya/internal/ai/fakeai"
)

// The fake AI provider of development (AI_PROVIDER=fake) answers the real
// service, with its real prompt and schema, with cards that pass its rules:
// as many as asked, with a title.
func TestTheFakeAIProviderWritesCardsTheServiceKeeps(t *testing.T) {
	for _, req := range []GenerateRequest{
		{},          // the defaults: 20 cards
		{Count: 5},  // the fewest
		{Count: 50}, // the most: more than the fake's bank holds
	} {
		st := newSvcTest(t)
		st.svc = NewService(st.repo, st.files, &fakeai.Generator{}, st.locks, Limits{Generate: st.count.count}, slog.New(slog.DiscardHandler))
		p, err := newPlan(req)
		if err != nil {
			t.Fatal(err)
		}
		got, err := st.generate(editor, req)
		if err != nil || got.Requested != p.count || got.Created != p.count || got.Set.Title != "Cell biology basics" || got.Set.Description == "" {
			t.Fatalf("%+v: requested %d, created %d, title %q, %v; want %d cards and the fake's title", req, got.Requested, got.Created, got.Set.Title, err, p.count)
		}
	}
}
