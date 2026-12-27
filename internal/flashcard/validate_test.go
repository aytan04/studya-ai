package flashcard

import (
	"errors"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"
)

// Each rule of NormalizeCard, with the name the logs use and the message a
// user gets.
func TestNormalizeCard(t *testing.T) {
	tests := []struct {
		name string
		in   Card
		want Card   // when it passes
		rule string // when it breaks a rule
	}{
		{"a good card, trimmed", Card{"  What is DNA?  ", "\tThe molecule of the genes.\n"}, Card{"What is DNA?", "The molecule of the genes."}, ""},
		{"a front of 3 letters", Card{"DNA", "Deoxyribonucleic acid"}, Card{"DNA", "Deoxyribonucleic acid"}, ""},
		{"a front of 2 letters", Card{"Hi", "Hello"}, Card{}, "front_length"},
		{"a front of 2 letters and spaces", Card{"  Hi  ", "Hello"}, Card{}, "front_length"},
		{"an empty front", Card{"", "x"}, Card{}, "front_length"},
		{"a front of 300 Azerbaijani letters", Card{strings.Repeat("ə", 300), "x"}, Card{strings.Repeat("ə", 300), "x"}, ""},
		{"a front of 301 letters", Card{strings.Repeat("ə", 301), "x"}, Card{}, "front_length"},
		{"an empty back", Card{"What is DNA?", ""}, Card{}, "back_length"},
		{"a back of spaces", Card{"What is DNA?", "   "}, Card{}, "back_length"},
		{"a back of 1000 letters", Card{"What is DNA?", strings.Repeat("ş", 1000)}, Card{"What is DNA?", strings.Repeat("ş", 1000)}, ""},
		{"a back of 1001 letters", Card{"What is DNA?", strings.Repeat("ş", 1001)}, Card{}, "back_length"},
		{"the back as the front", Card{"Mitosis", "Mitosis"}, Card{}, "same_as_front"},
		{"the back as the front, in another case and with punctuation", Card{"DNA?", "dna"}, Card{}, "same_as_front"},
		{"the same Azerbaijani word, typed two ways", Card{"BAKI", "Bakı."}, Card{}, "same_as_front"},
		{"punctuation only, the same", Card{"???", "???"}, Card{}, "same_as_front"},
		{"punctuation only, not the same", Card{"???", "!"}, Card{"???", "!"}, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := NormalizeCard(tt.in)
			var bad *InvalidError
			switch {
			case tt.rule == "" && (err != nil || got != tt.want):
				t.Errorf("NormalizeCard = %q, %v; want %q", got, err, tt.want)
			case tt.rule != "" && (!errors.As(err, &bad) || bad.Rule != tt.rule):
				t.Errorf("NormalizeCard = %q, %v; want the rule %s", got, err, tt.rule)
			}
		})
	}
}

// The messages that a user gets for a card that breaks a rule.
func TestNormalizeCardMessages(t *testing.T) {
	for _, tt := range []struct {
		in      Card
		message string
	}{
		{Card{"Hi", "Hello"}, "Front must be 3 to 300 characters"},
		{Card{"What is DNA?", ""}, "Back must be 1 to 1000 characters"},
		{Card{"Mitosis", "mitosis!"}, "Front and back must be different"},
	} {
		if _, err := NormalizeCard(tt.in); err == nil || err.Error() != tt.message {
			t.Errorf("NormalizeCard(%q) = %v, want %q", tt.in, err, tt.message)
		}
	}
}

// accept keeps what can be saved, in order, at most limit, and drops by
// rule: a front that comes again, typed another way, is a duplicate.
func TestAccept(t *testing.T) {
	written := []Card{
		{"Əlaqə", "A link between two things."},
		{"əlaqə.", "The same front, in lower case, with a full stop."},
		{"Hi", "Too short a front."},
		{"Mitosis", "mitosis"},
		{"Osmosis", "Water through a membrane."},
		{"Meiosis", "Division into four cells."},
		{"Enzyme", "A protein that speeds up a reaction."},
	}
	seen := map[string]bool{textKey("OSMOSIS!"): true} // a front kept by an earlier answer
	dropped := map[string]int{}
	got := accept(written, seen, 2, dropped)
	if want := []Card{written[0], written[5]}; !slices.Equal(got, want) {
		t.Errorf("accept = %q, want %q", got, want)
	}
	if want := map[string]int{"duplicate": 2, "front_length": 1, "same_as_front": 1, "over_count": 1}; !maps.Equal(dropped, want) {
		t.Errorf("dropped %v, want %v", dropped, want)
	}
	if !seen[textKey("əlaqə")] || !seen[textKey("MEIOSIS")] || seen[textKey("Enzyme")] {
		t.Errorf("seen %v; want the kept fronts in it, and not the one over the limit", seen)
	}
}

func TestTextKey(t *testing.T) {
	for _, same := range [][2]string{
		{"Əlaqə", "əlaqə."},
		{"BAKI", "Bakı"},
		{"What is DNA?", "what is dna"},
		{"  ???  ", "???"},
	} {
		if textKey(same[0]) != textKey(same[1]) {
			t.Errorf("textKey(%q) = %q, textKey(%q) = %q; want the same", same[0], textKey(same[0]), same[1], textKey(same[1]))
		}
	}
	for _, other := range [][2]string{
		{"3.14", "314"},
		{"???", "!!!"},
		{"Mitosis", "Meiosis"},
	} {
		if textKey(other[0]) == textKey(other[1]) {
			t.Errorf("textKey(%q) = textKey(%q) = %q; want them to differ", other[0], other[1], textKey(other[0]))
		}
	}
}

// moveTo moves one id, and keeps the order of the others: the spec's
// example, card 5 to the front, and a place past the end.
func TestMoveTo(t *testing.T) {
	ids := []int64{0, 1, 2, 3, 4, 5, 6}
	for _, tt := range []struct {
		id   int64
		to   int
		want []int64
	}{
		{5, 0, []int64{5, 0, 1, 2, 3, 4, 6}},
		{1, 4, []int64{0, 2, 3, 4, 1, 5, 6}},
		{3, 3, []int64{0, 1, 2, 3, 4, 5, 6}},
		{0, 999, []int64{1, 2, 3, 4, 5, 6, 0}},
		{6, 6, []int64{0, 1, 2, 3, 4, 5, 6}},
		{4, -1, []int64{4, 0, 1, 2, 3, 5, 6}},
	} {
		if got := moveTo(ids, tt.id, tt.to); !slices.Equal(got, tt.want) {
			t.Errorf("moveTo(%d to %d) = %v, want %v", tt.id, tt.to, got, tt.want)
		}
	}
	if !slices.Equal(ids, []int64{0, 1, 2, 3, 4, 5, 6}) {
		t.Errorf("moveTo changed its list: %v", ids)
	}
	if got := moveTo([]int64{7}, 7, 3); !slices.Equal(got, []int64{7}) {
		t.Errorf("moveTo in a set of one card = %v", got)
	}
}

func TestSetTitle(t *testing.T) {
	now := time.Date(2026, 12, 27, 23, 59, 0, 0, time.FixedZone("Baku", 4*3600)) // 19:59 UTC
	for _, tt := range []struct{ user, model, want string }{
		{"  Chapter 1 ", "Cells", "Chapter 1"},
		{"", "  Hüceyrə\n biologiyası ", "Hüceyrə biologiyası"},
		{"   ", "", "Flashcards 2026-12-27"},
		{"", strings.Repeat("ə", 201), strings.Repeat("ə", 200)},
		{strings.Repeat("a ", 150), "", strings.TrimSpace(strings.Repeat("a ", 100))},
	} {
		if got := setTitle(tt.user, tt.model, now); got != tt.want {
			t.Errorf("setTitle(%q, %q) = %q, want %q", tt.user, tt.model, got, tt.want)
		}
	}
	// 01:30 on the 28th in Baku is still the 27th in UTC.
	if got := setTitle("", "", time.Date(2026, 12, 28, 1, 30, 0, 0, time.FixedZone("Baku", 4*3600))); got != "Flashcards 2026-12-27" {
		t.Errorf("at 21:30 UTC: %q, want the day in UTC", got)
	}
	if got := setDescription(" " + strings.Repeat("ü", 1001) + " "); got != strings.Repeat("ü", 1000) {
		t.Errorf("setDescription cut to %d characters, want 1000", length(got))
	}
}
