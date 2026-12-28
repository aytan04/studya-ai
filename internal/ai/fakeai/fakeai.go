// Package fakeai is a stand-in for Gemini in development (AI_PROVIDER=fake).
// It answers like the model, with made-up answers after a short wait, and
// keeps no files, so the frontend can be built and tried without using the
// free tier's quota. config.Load refuses it in production.
//
// It is not the tests' fake: package aitest answers what each test sets up,
// and records the calls.
package fakeai

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/aytan04/studya/internal/ai"
)

// Generator writes made-up answers, as an ai.Generator.
type Generator struct {
	// Delay is how long each answer takes. A real model takes many seconds,
	// and the frontend must show that it waits; tests set Delay to 0.
	Delay time.Duration
	// WordDelay is the wait before each word of a streamed answer, so the
	// frontend sees it come word by word; tests set it to 0.
	WordDelay time.Duration
}

var _ ai.Generator = (*Generator)(nil)

// NewGenerator returns a Generator that answers after a second, and streams
// a word every 50 ms.
func NewGenerator() *Generator {
	return &Generator{Delay: time.Second, WordDelay: 50 * time.Millisecond}
}

// TutorAnswer is the answer that StreamText streams.
const TutorAnswer = "This is a fake tutor answer about your materials."

// StreamText streams TutorAnswer to onChunk a word at a time, each word but
// the first with its space in front, WordDelay apart, as a real model
// streams its answer. It stops at an error of onChunk, or when ctx ends.
func (g *Generator) StreamText(ctx context.Context, _ ai.Request, onChunk func(chunk string) error) (ai.StreamResult, error) {
	var res ai.StreamResult
	for i, word := range strings.Fields(TutorAnswer) {
		if i > 0 {
			word = " " + word
		}
		if err := pause(ctx, g.WordDelay); err != nil {
			return res, err
		}
		res.Text += word
		if err := onChunk(word); err != nil {
			return res, err
		}
	}
	res.FinishReason = "STOP"
	return res, nil
}

// GenerateText returns a made-up text answer.
func (g *Generator) GenerateText(ctx context.Context, req ai.Request) (string, error) {
	if err := g.wait(ctx); err != nil {
		return "", err
	}
	return "This answer was made up by the fake AI provider (AI_PROVIDER=fake): no AI read the question.", nil
}

// GenerateJSON unmarshals a made-up answer of the schema's shape into out.
// For package question's schema (an object with a list "questions"), the
// answer is believable questions: as many as the prompt asks for ("Write 5
// questions …"), of the types and the difficulty that the schema allows.
// For package flashcard's schema (an object with a list "cards" of fronts
// and backs), it is a title, a description and believable cards: as many as
// the prompt asks for ("Make 20 flashcards …"). Any other schema gets a
// value of its shape. A schema with a mistake is refused first, as Gemini
// refuses it.
func (g *Generator) GenerateJSON(ctx context.Context, req ai.Request, schema *ai.Schema, out any) error {
	if err := schema.Check(); err != nil {
		return err
	}
	if err := g.wait(ctx); err != nil {
		return err
	}
	var value any
	if item := questionItem(schema); item != nil {
		value = map[string]any{"questions": questions(req.Prompt, count(req.Prompt), enum(item, "type"), enum(item, "difficulty"))}
	} else if isCardSchema(schema) {
		value = map[string]any{"title": cardsTitle, "description": cardsDescription, "cards": cards(req.Prompt, cardCount(req.Prompt))}
	} else {
		value = fill(schema)
	}
	data, err := json.Marshal(value)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(data, out); err != nil {
		return fmt.Errorf("%w: %w", ai.ErrInvalidOutput, err)
	}
	return nil
}

// wait waits for Delay, or until ctx ends.
func (g *Generator) wait(ctx context.Context) error {
	return pause(ctx, g.Delay)
}

// pause waits d, or until ctx ends: then it returns ctx's error.
func pause(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-timer.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// questionItem is the schema of one question when s is package question's
// answer: an object whose field "questions" is a list of objects with a
// "type" and a "correctAnswer". It is nil for any other schema.
func questionItem(s *ai.Schema) *ai.Schema {
	list := field(s, "questions")
	if list == nil || list.Type != ai.TypeArray || list.Items == nil ||
		field(list.Items, "type") == nil || field(list.Items, "correctAnswer") == nil {
		return nil
	}
	return list.Items
}

// field is the schema of the field name of the object s, or nil.
func field(s *ai.Schema, name string) *ai.Schema {
	if s == nil || s.Type != ai.TypeObject {
		return nil
	}
	for _, f := range s.Fields {
		if f.Name == name {
			return f.Schema
		}
	}
	return nil
}

// enum is the values that the field name of s allows; nil allows any.
func enum(s *ai.Schema, name string) []string {
	if f := field(s, name); f != nil {
		return f.Enum
	}
	return nil
}

// countPattern finds how many questions the prompt asks for: package
// question writes "Write 5 questions …", or "Write 1 question …".
var countPattern = regexp.MustCompile(`Write (\d+) questions?\b`)

// defaultCount is the count of a prompt that names none; maxCount, the most
// that package question asks for.
const defaultCount, maxCount = 5, 20

func count(prompt string) int {
	m := countPattern.FindStringSubmatch(prompt)
	if m == nil {
		return defaultCount
	}
	n, err := strconv.Atoi(m[1])
	if err != nil || n < 1 {
		return defaultCount
	}
	return min(n, maxCount)
}

// question is one question, as package question's schema has it.
type question struct {
	Type          string   `json:"type"`
	Difficulty    string   `json:"difficulty"`
	Text          string   `json:"text"`
	Options       []string `json:"options"`
	CorrectAnswer string   `json:"correctAnswer"`
	Explanation   string   `json:"explanation"`
}

// bank holds the made-up questions of each type. Their difficulty is the
// one asked for.
var bank = map[string][]question{
	"multiple_choice": {
		{Text: "Which part of the cell makes most of its energy?", Options: []string{"The mitochondrion", "The nucleus", "The ribosome", "The Golgi apparatus"},
			CorrectAnswer: "The mitochondrion", Explanation: "Mitochondria make ATP by cellular respiration."},
		{Text: "Which molecule carries the genetic code?", Options: []string{"DNA", "ATP", "Glucose", "Cellulose"},
			CorrectAnswer: "DNA", Explanation: "DNA holds the instructions for building proteins."},
		{Text: "Where does photosynthesis take place?", Options: []string{"In the chloroplasts", "In the mitochondria", "In the vacuole", "In the lysosomes"},
			CorrectAnswer: "In the chloroplasts", Explanation: "Chloroplasts hold chlorophyll, which captures light."},
		{Text: "Which process makes two identical cells?", Options: []string{"Mitosis", "Meiosis", "Osmosis", "Diffusion"},
			CorrectAnswer: "Mitosis", Explanation: "Mitosis copies the chromosomes and splits the cell in two."},
		{Text: "What are proteins made of?", Options: []string{"Amino acids", "Fatty acids", "Nucleotides", "Simple sugars"},
			CorrectAnswer: "Amino acids", Explanation: "Ribosomes join amino acids into chains that fold into proteins."},
		{Text: "What does the cell membrane control?", Options: []string{"What enters and leaves the cell", "How the DNA is copied", "How proteins fold", "When the cell divides"},
			CorrectAnswer: "What enters and leaves the cell", Explanation: "The membrane lets some substances through and keeps others out."},
	},
	"true_false": {
		{Text: "Plant cells have a cell wall.", Options: []string{"True", "False"}, CorrectAnswer: "True",
			Explanation: "A wall of cellulose surrounds the membrane of a plant cell."},
		{Text: "Mature human red blood cells have a nucleus.", Options: []string{"True", "False"}, CorrectAnswer: "False",
			Explanation: "They lose their nucleus, which leaves more room for haemoglobin."},
		{Text: "Enzymes speed up chemical reactions.", Options: []string{"True", "False"}, CorrectAnswer: "True",
			Explanation: "Enzymes lower the energy a reaction needs to start."},
		{Text: "Diffusion needs energy from ATP.", Options: []string{"True", "False"}, CorrectAnswer: "False",
			Explanation: "Diffusion moves particles down their gradient, with no energy from the cell."},
		{Text: "Ribosomes make proteins.", Options: []string{"True", "False"}, CorrectAnswer: "True",
			Explanation: "Ribosomes read messenger RNA and join amino acids."},
		{Text: "All bacteria cause disease.", Options: []string{"True", "False"}, CorrectAnswer: "False",
			Explanation: "Most bacteria are harmless, and many are useful."},
	},
	"short_answer": {
		{Text: "What is the basic unit of life?", Options: []string{}, CorrectAnswer: "The cell",
			Explanation: "Every living thing is made of one or more cells."},
		{Text: "Which gas do plants take in for photosynthesis?", Options: []string{}, CorrectAnswer: "Carbon dioxide",
			Explanation: "Plants turn carbon dioxide and water into glucose."},
		{Text: "Which part of the cell holds its DNA?", Options: []string{}, CorrectAnswer: "The nucleus",
			Explanation: "In plant and animal cells, the DNA is in the nucleus."},
		{Text: "What does ATP stand for?", Options: []string{}, CorrectAnswer: "Adenosine triphosphate",
			Explanation: "ATP is the molecule that carries energy in the cell."},
		{Text: "Which organ pumps blood around the body?", Options: []string{}, CorrectAnswer: "The heart",
			Explanation: "The heart's muscle pushes blood through the arteries."},
		{Text: "What is the jelly-like inside of a cell called?", Options: []string{}, CorrectAnswer: "Cytoplasm",
			Explanation: "The cytoplasm fills the cell and holds its organelles."},
	},
}

// allTypes are the types of a schema that allows any.
var allTypes = []string{"multiple_choice", "true_false", "short_answer"}

// questions makes n questions, taking turns between the types and the
// levels (all three types, and "medium", when the schema names none). It
// leaves out each question whose text the prompt holds: package question
// lists there the questions not to repeat.
func questions(prompt string, n int, types, levels []string) []question {
	if len(types) == 0 {
		types = allTypes
	}
	if len(levels) == 0 {
		levels = []string{"medium"}
	}
	out := make([]question, 0, n)
	next := map[string]int{} // the next candidate of each type
	used := map[string]bool{}
	for len(out) < n {
		typ := types[len(out)%len(types)]
		q := candidate(typ, next[typ])
		next[typ]++
		if used[q.Text] || strings.Contains(prompt, q.Text) {
			continue
		}
		used[q.Text] = true
		q.Difficulty = levels[len(out)%len(levels)]
		out = append(out, q)
	}
	return out
}

// candidate is the k-th question of the type: the bank's in turn, numbered
// "(2)", "(3)", … once the bank has given them all. A type the bank does not
// know gets a question with no options.
func candidate(typ string, k int) question {
	list := bank[typ]
	if len(list) == 0 {
		return question{Type: typ, Text: fmt.Sprintf("What does part %d of the materials explain?", k+1),
			Options: []string{}, CorrectAnswer: "A made-up answer", Explanation: "The fake AI provider made this up."}
	}
	q := list[k%len(list)]
	q.Type, q.Options = typ, slices.Clone(q.Options)
	if round := k / len(list); round > 0 {
		q.Text = fmt.Sprintf("%s (%d)", q.Text, round+1)
	}
	return q
}

// isCardSchema reports whether s is package flashcard's answer: an object
// whose field "cards" is a list of objects with a "front" and a "back".
func isCardSchema(s *ai.Schema) bool {
	list := field(s, "cards")
	return list != nil && list.Type == ai.TypeArray && list.Items != nil &&
		field(list.Items, "front") != nil && field(list.Items, "back") != nil
}

// cardCountPattern finds how many cards the prompt asks for: package
// flashcard writes "Make 20 flashcards …", or "Make 1 flashcard …".
var cardCountPattern = regexp.MustCompile(`Make (\d+) flashcards?\b`)

// defaultCardCount is the count of a prompt that names none; maxCardCount,
// the most that package flashcard asks for.
const defaultCardCount, maxCardCount = 20, 50

func cardCount(prompt string) int {
	m := cardCountPattern.FindStringSubmatch(prompt)
	if m == nil {
		return defaultCardCount
	}
	n, err := strconv.Atoi(m[1])
	if err != nil || n < 1 {
		return defaultCardCount
	}
	return min(n, maxCardCount)
}

// The title and the description of every made-up set.
const (
	cardsTitle       = "Cell biology basics"
	cardsDescription = "The main parts of a cell and what they do, made up by the fake AI provider."
)

// card is one card, as package flashcard's schema has it.
type card struct {
	Front string `json:"front"`
	Back  string `json:"back"`
}

// cardBank holds the made-up cards, about cells, like the questions.
var cardBank = []card{
	{"What is the basic unit of life?", "The cell."},
	{"Which part of the cell makes most of its energy?", "The mitochondrion, by cellular respiration."},
	{"Where is the DNA of an animal cell kept?", "In the nucleus."},
	{"What do ribosomes make?", "Proteins, from the code in messenger RNA."},
	{"Cell membrane", "The thin layer around a cell that controls what goes in and out."},
	{"Photosynthesis", "The process in which plants turn light, water and carbon dioxide into glucose and oxygen."},
	{"Where does photosynthesis take place?", "In the chloroplasts."},
	{"Mitosis", "Cell division that makes two identical cells."},
	{"Meiosis", "Cell division that makes four sex cells, each with half of the chromosomes."},
	{"What are proteins made of?", "Chains of amino acids."},
	{"Cytoplasm", "The jelly-like inside of a cell, which holds its organelles."},
	{"What does the cell wall of a plant cell do?", "It supports and protects the cell. It is made of cellulose."},
	{"Enzyme", "A protein that speeds up a chemical reaction."},
	{"Diffusion", "The movement of particles from where there are many to where there are few, with no energy from the cell."},
	{"Osmosis", "The diffusion of water through a membrane that lets only some particles through."},
	{"What does ATP stand for?", "Adenosine triphosphate: the molecule that carries energy in the cell."},
	{"Chromosome", "A long thread of DNA, wound around proteins, that carries genes."},
	{"Gene", "A part of the DNA that holds the code for one protein."},
	{"What does the vacuole of a plant cell do?", "It stores water and keeps the cell firm."},
	{"Prokaryote", "A living thing whose cells have no nucleus, such as a bacterium."},
}

// cards makes n cards, the bank's in turn, numbered "(2)", "(3)", … once
// the bank has given them all. It leaves out each card whose front the
// prompt holds: package flashcard lists there the cards not to repeat.
func cards(prompt string, n int) []card {
	out := make([]card, 0, n)
	for k := 0; len(out) < n; k++ {
		c := cardBank[k%len(cardBank)]
		if round := k / len(cardBank); round > 0 {
			c.Front = fmt.Sprintf("%s (%d)", c.Front, round+1)
		}
		if strings.Contains(prompt, "- "+c.Front+"\n") {
			continue
		}
		out = append(out, c)
	}
	return out
}

// fill makes a value of the shape of s, for a feature that has no made-up
// answers of its own yet.
func fill(s *ai.Schema) any {
	switch s.Type {
	case ai.TypeObject:
		m := map[string]any{}
		for _, f := range s.Fields {
			m[f.Name] = fill(f.Schema)
		}
		return m
	case ai.TypeArray:
		return []any{fill(s.Items)}
	case ai.TypeInteger, ai.TypeNumber:
		return 1
	case ai.TypeBoolean:
		return true
	}
	if len(s.Enum) > 0 {
		return s.Enum[0]
	}
	return "Made up by the fake AI provider."
}

// FileStore keeps no files, as an ai.FileStore. It reads each upload to its
// end, and says it keeps it for 47 hours, as Gemini does.
type FileStore struct{}

var _ ai.FileStore = (*FileStore)(nil)

// NewFileStore returns a FileStore.
func NewFileStore() *FileStore {
	return &FileStore{}
}

// Upload reads the file, and returns a made-up copy of it.
func (*FileStore) Upload(ctx context.Context, r io.Reader, mimeType, displayName string) (ai.UploadedFile, error) {
	if _, err := io.Copy(io.Discard, r); err != nil {
		return ai.UploadedFile{}, err
	}
	if err := ctx.Err(); err != nil {
		return ai.UploadedFile{}, err
	}
	name := "files/fake-" + strings.ToLower(rand.Text())
	return ai.UploadedFile{
		Name:      name,
		URI:       "https://fake.invalid/" + name, // .invalid is a name that never exists
		MIMEType:  mimeType,
		ExpiresAt: time.Now().Add(47 * time.Hour),
	}, nil
}

// Delete does nothing: no file was kept.
func (*FileStore) Delete(context.Context, string) error {
	return nil
}
