package fakeai

import (
	"context"
	"errors"
	"io"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/aytan04/studya/internal/ai"
)

// questionSchema has the shape of package question's answer: the
// question package's own test runs the fake on the real one.
func questionSchema(types, levels []string) *ai.Schema {
	text := &ai.Schema{Type: ai.TypeString}
	item := &ai.Schema{Type: ai.TypeObject, Fields: []ai.Field{
		{Name: "type", Schema: &ai.Schema{Type: ai.TypeString, Enum: types}},
		{Name: "difficulty", Schema: &ai.Schema{Type: ai.TypeString, Enum: levels}},
		{Name: "text", Schema: text},
		{Name: "options", Schema: &ai.Schema{Type: ai.TypeArray, Items: text}},
		{Name: "correctAnswer", Schema: text},
		{Name: "explanation", Schema: text},
	}}
	return &ai.Schema{Type: ai.TypeObject, Fields: []ai.Field{{Name: "questions", Schema: &ai.Schema{Type: ai.TypeArray, Items: item}}}}
}

// ask runs GenerateJSON with no wait, and returns the questions.
func ask(t *testing.T, prompt string, types, levels []string) []question {
	t.Helper()
	var got struct{ Questions []question }
	if err := (&Generator{}).GenerateJSON(context.Background(), ai.Request{Prompt: prompt}, questionSchema(types, levels), &got); err != nil {
		t.Fatal(err)
	}
	return got.Questions
}

// The count comes from the prompt; the types and the levels take turns, in
// the order the schema gives them; every question follows its type's rules.
func TestQuestionsAsAsked(t *testing.T) {
	for _, tt := range []struct {
		prompt        string
		types, levels []string
		want          int
	}{
		{"Write 7 questions about the attached materials.", []string{"true_false", "multiple_choice"}, []string{"easy", "medium", "hard"}, 7},
		{"Write 1 question about the attached materials.", []string{"short_answer"}, []string{"hard"}, 1},
		{"Write 99 questions about the attached materials.", []string{"multiple_choice"}, []string{"medium"}, 20},
		{"Tell me about cells.", nil, nil, 5}, // no count, no enum: five, of every type, medium
	} {
		got := ask(t, tt.prompt, tt.types, tt.levels)
		types, levels := tt.types, tt.levels
		if types == nil {
			types = allTypes
		}
		if levels == nil {
			levels = []string{"medium"}
		}
		if len(got) != tt.want {
			t.Fatalf("%q: %d questions, want %d", tt.prompt, len(got), tt.want)
		}
		texts := map[string]bool{}
		for i, q := range got {
			if q.Type != types[i%len(types)] || q.Difficulty != levels[i%len(levels)] {
				t.Errorf("%q, question %d: %s and %s, want %s and %s", tt.prompt, i, q.Type, q.Difficulty, types[i%len(types)], levels[i%len(levels)])
			}
			if texts[q.Text] {
				t.Errorf("%q: the text %q comes twice", tt.prompt, q.Text)
			}
			texts[q.Text] = true
			if len(q.Text) < 10 || q.Explanation == "" {
				t.Errorf("%q, question %d: %+v", tt.prompt, i, q)
			}
			switch q.Type {
			case "multiple_choice":
				if len(q.Options) != 4 || !slices.Contains(q.Options, q.CorrectAnswer) {
					t.Errorf("%q, question %d: %+v, want 4 options with the answer among them", tt.prompt, i, q)
				}
			case "true_false":
				if !slices.Equal(q.Options, []string{"True", "False"}) || (q.CorrectAnswer != "True" && q.CorrectAnswer != "False") {
					t.Errorf("%q, question %d: %+v", tt.prompt, i, q)
				}
			case "short_answer":
				if len(q.Options) != 0 || q.CorrectAnswer == "" {
					t.Errorf("%q, question %d: %+v", tt.prompt, i, q)
				}
			}
		}
	}
}

// A question that the prompt lists, as one not to repeat, is left out; once
// the bank has given all of a type, the next ones are numbered.
func TestQuestionsRepeatNone(t *testing.T) {
	first := ask(t, "Write 1 question about the attached materials.", []string{"true_false"}, nil)[0]
	prompt := "Write 7 questions about the attached materials.\n\nDo not repeat these questions:\n- " + first.Text + "\n"
	got := ask(t, prompt, []string{"true_false"}, nil)
	var texts []string
	for _, q := range got {
		texts = append(texts, q.Text)
	}
	if slices.Contains(texts, first.Text) {
		t.Errorf("the questions repeat %q, which the prompt lists: %q", first.Text, texts)
	}
	// The bank holds 6 true_false questions: one is listed, and 5 are left.
	if numbered := texts[5:]; len(numbered) != 2 || !strings.HasSuffix(numbered[0], " (2)") || !strings.HasSuffix(numbered[1], " (2)") {
		t.Errorf("the 6th and 7th: %q, want numbered (2)", numbered)
	}
}

// A type that the bank does not know still gets questions, which differ.
func TestQuestionsOfAnUnknownType(t *testing.T) {
	got := ask(t, "Write 3 questions about the attached materials.", []string{"essay"}, nil)
	if len(got) != 3 || got[0].Type != "essay" || got[0].Text == got[1].Text {
		t.Errorf("got %+v", got)
	}
}

// Any other schema gets a value of its shape.
func TestOtherSchemasGetTheirShape(t *testing.T) {
	schema := &ai.Schema{Type: ai.TypeObject, Fields: []ai.Field{
		{Name: "title", Schema: &ai.Schema{Type: ai.TypeString}},
		{Name: "level", Schema: &ai.Schema{Type: ai.TypeString, Enum: []string{"easy", "hard"}}},
		{Name: "cards", Schema: &ai.Schema{Type: ai.TypeArray, Items: &ai.Schema{Type: ai.TypeObject, Fields: []ai.Field{
			{Name: "front", Schema: &ai.Schema{Type: ai.TypeString}},
			{Name: "points", Schema: &ai.Schema{Type: ai.TypeInteger}},
			{Name: "weight", Schema: &ai.Schema{Type: ai.TypeNumber}},
			{Name: "done", Schema: &ai.Schema{Type: ai.TypeBoolean}},
		}}}},
	}}
	var got struct {
		Title, Level string
		Cards        []struct {
			Front  string
			Points int
			Weight float64
			Done   bool
		}
	}
	if err := (&Generator{}).GenerateJSON(context.Background(), ai.Request{}, schema, &got); err != nil {
		t.Fatal(err)
	}
	if got.Title == "" || got.Level != "easy" || len(got.Cards) != 1 || got.Cards[0].Front == "" ||
		got.Cards[0].Points != 1 || got.Cards[0].Weight != 1 || !got.Cards[0].Done {
		t.Errorf("got %+v", got)
	}
}

// A schema with a mistake is refused, as Gemini refuses it; an answer that
// does not fit out is ai.ErrInvalidOutput.
func TestGenerateJSONErrors(t *testing.T) {
	var out any
	if err := (&Generator{}).GenerateJSON(context.Background(), ai.Request{}, &ai.Schema{Type: ai.TypeArray}, &out); err == nil {
		t.Error("an array without its items: no error")
	}
	var wrong struct{ Questions string }
	err := (&Generator{}).GenerateJSON(context.Background(), ai.Request{}, questionSchema(nil, nil), &wrong)
	if !errors.Is(err, ai.ErrInvalidOutput) {
		t.Errorf("an answer that does not fit: %v, want ai.ErrInvalidOutput", err)
	}
}

// Each answer waits for Delay, and stops when the context ends.
func TestGeneratorWaits(t *testing.T) {
	g := &Generator{Delay: 50 * time.Millisecond}
	start := time.Now()
	text, err := g.GenerateText(context.Background(), ai.Request{Prompt: "Hi"})
	if err != nil || !strings.Contains(text, "AI_PROVIDER=fake") || time.Since(start) < 50*time.Millisecond {
		t.Errorf("GenerateText = %q, %v after %v; want the made-up text after 50ms", text, err, time.Since(start))
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
	defer cancel()
	g.Delay = time.Minute
	start = time.Now()
	var out any
	if err := g.GenerateJSON(ctx, ai.Request{}, questionSchema(nil, nil), &out); !errors.Is(err, context.DeadlineExceeded) || time.Since(start) > 5*time.Second {
		t.Errorf("GenerateJSON = %v after %v; want the context's error at once", err, time.Since(start))
	}
	if _, err := (&Generator{}).GenerateText(ctx, ai.Request{}); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("GenerateText with no delay, on an ended context: %v", err)
	}
}

// The file store reads each file to its end and keeps none: each upload
// gets a name of its own, for 47 hours.
func TestFileStore(t *testing.T) {
	store := NewFileStore()
	r := strings.NewReader("The cell is the unit of life.")
	first, err := store.Upload(context.Background(), r, "text/plain", "cells.txt")
	if err != nil {
		t.Fatal(err)
	}
	if rest, _ := io.ReadAll(r); len(rest) != 0 || first.MIMEType != "text/plain" || !strings.HasPrefix(first.Name, "files/fake-") ||
		first.URI != "https://fake.invalid/"+first.Name || time.Until(first.ExpiresAt) < 46*time.Hour {
		t.Errorf("Upload = %+v, left %q unread", first, rest)
	}
	second, err := store.Upload(context.Background(), strings.NewReader("x"), "text/plain", "x.txt")
	if err != nil || second.Name == first.Name {
		t.Errorf("a second upload: %+v, %v; want a name of its own", second, err)
	}
	if err := store.Delete(context.Background(), first.Name); err != nil {
		t.Errorf("Delete = %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := store.Upload(ctx, strings.NewReader("x"), "text/plain", "x.txt"); !errors.Is(err, context.Canceled) {
		t.Errorf("an upload on an ended context: %v", err)
	}
}

// cardSchema has the shape of package flashcard's answer: the flashcard
// package's own test runs the fake on the real one.
func cardSchema() *ai.Schema {
	text := &ai.Schema{Type: ai.TypeString}
	card := &ai.Schema{Type: ai.TypeObject, Fields: []ai.Field{{Name: "front", Schema: text}, {Name: "back", Schema: text}}}
	return &ai.Schema{Type: ai.TypeObject, Fields: []ai.Field{
		{Name: "title", Schema: text},
		{Name: "description", Schema: text},
		{Name: "cards", Schema: &ai.Schema{Type: ai.TypeArray, Items: card}},
	}}
}

// The count of cards comes from the prompt; after the bank's cards come
// numbered ones; every card has a front and a back of its own, and the set
// a title and a description.
func TestCardsAsAsked(t *testing.T) {
	for _, tt := range []struct {
		prompt string
		want   int
	}{
		{"Make 7 flashcards from the attached materials.", 7},
		{"Make 1 flashcard from the attached materials.", 1},
		{"Make 45 flashcards from the attached materials.", 45},
		{"Make 99 flashcards from the attached materials.", 50},
		{"Tell me about cells.", 20},
	} {
		var got struct {
			Title, Description string
			Cards              []card
		}
		if err := (&Generator{}).GenerateJSON(context.Background(), ai.Request{Prompt: tt.prompt}, cardSchema(), &got); err != nil {
			t.Fatal(err)
		}
		if len(got.Cards) != tt.want || got.Title != cardsTitle || got.Description == "" {
			t.Errorf("%q: %d cards, title %q, description %q; want %d cards and the title", tt.prompt, len(got.Cards), got.Title, got.Description, tt.want)
		}
		fronts := map[string]bool{}
		for _, c := range got.Cards {
			if fronts[c.Front] || len(c.Front) < 3 || c.Back == "" || c.Back == c.Front {
				t.Errorf("%q: a card %q / %q that repeats, or breaks the rules", tt.prompt, c.Front, c.Back)
			}
			fronts[c.Front] = true
		}
	}
}

// The fronts that the prompt lists not to repeat are left out.
func TestCardsRepeatNone(t *testing.T) {
	prompt := "Make 3 flashcards from the attached materials.\n\nDo not repeat these cards (their fronts):\n- " +
		cardBank[0].Front + "\n- " + cardBank[2].Front + "\n"
	var got struct{ Cards []card }
	if err := (&Generator{}).GenerateJSON(context.Background(), ai.Request{Prompt: prompt}, cardSchema(), &got); err != nil {
		t.Fatal(err)
	}
	if want := []card{cardBank[1], cardBank[3], cardBank[4]}; !slices.Equal(got.Cards, want) {
		t.Errorf("cards %v, want %v", got.Cards, want)
	}
}

// StreamText streams TutorAnswer word by word, WordDelay apart (50 ms from
// NewGenerator), and stops at an error of onChunk or the end of ctx.
func TestStreamText(t *testing.T) {
	if d := NewGenerator().WordDelay; d != 50*time.Millisecond {
		t.Errorf("NewGenerator's WordDelay is %v, want 50ms", d)
	}
	if TutorAnswer != "This is a fake tutor answer about your materials." {
		t.Errorf("TutorAnswer is %q", TutorAnswer)
	}
	g := &Generator{WordDelay: 10 * time.Millisecond}
	var got []string
	start := time.Now()
	res, err := g.StreamText(context.Background(), ai.Request{Prompt: "What is a cell?"}, func(c string) error {
		got = append(got, c)
		return nil
	})
	want := []string{"This", " is", " a", " fake", " tutor", " answer", " about", " your", " materials."}
	if err != nil || !slices.Equal(got, want) || res.Text != TutorAnswer || res.FinishReason != "STOP" {
		t.Errorf("StreamText = %+v, %v, chunks %q", res, err, got)
	}
	if d := time.Since(start); d < 9*10*time.Millisecond {
		t.Errorf("it took %v, want 10 ms before each of the 9 words", d)
	}
	errStop := errors.New("stop")
	res, err = g.StreamText(context.Background(), ai.Request{Prompt: "p"}, func(c string) error {
		if c == " a" {
			return errStop
		}
		return nil
	})
	if !errors.Is(err, errStop) || res.Text != "This is a" {
		t.Errorf("onChunk's error: %+v, %v", res, err)
	}
}

// A ctx that ends while a word waits stops the stream with ctx's error.
func TestStreamTextStopsWithTheContext(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	res, err := (&Generator{WordDelay: 20 * time.Millisecond}).StreamText(ctx, ai.Request{Prompt: "p"}, func(string) error { return nil })
	if !errors.Is(err, context.DeadlineExceeded) || res.Text != "This" {
		t.Errorf("StreamText = %+v, %v; want the first word, then the deadline", res, err)
	}
}
