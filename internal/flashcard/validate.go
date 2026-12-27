package flashcard

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/aytan04/studya/internal/aigen"
	"github.com/aytan04/studya/internal/textnorm"
)

// The rules every card follows. Never trust the model: each card it writes
// goes through NormalizeCard, as each card that a user adds or edits does.

// Card is a flashcard as its author writes it: the AI, or a user. Its JSON
// names are those of the AI's answer (see responseSchema).
type Card struct {
	Front string `json:"front"`
	Back  string `json:"back"`
}

// The sizes the rules allow, in characters. The binding tags of the request
// bodies check the maximums too.
const (
	minFrontLength       = 3
	maxFrontLength       = 300
	maxBackLength        = 1000
	maxTitleLength       = 200
	maxDescriptionLength = 1000
	// maxCards is the most cards that a set may have. A generation makes at
	// most 50; a user adds the others one by one.
	maxCards = 200
)

// InvalidError is a card that breaks a rule. Rule names the rule, for the
// logs ("front_length"): a log never holds the card's text. Message says
// what is wrong, for the client, who gets it as a 400 for an edit.
type InvalidError struct {
	Rule    string
	Message string
}

func (e *InvalidError) Error() string { return e.Message }

func invalid(rule, message string) error {
	return &InvalidError{Rule: rule, Message: message}
}

// NormalizeCard checks c against the rules, and returns it the way it is
// saved: the front and the back trimmed. The error is an *InvalidError.
//
//   - front: 3 to 300 characters;
//   - back: 1 to 1000 characters;
//   - the front and the back are not the same text (see textKey): so
//     "DNA?" and "dna" are the same.
func NormalizeCard(c Card) (Card, error) {
	c.Front = strings.TrimSpace(c.Front)
	c.Back = strings.TrimSpace(c.Back)
	if n := length(c.Front); n < minFrontLength || n > maxFrontLength {
		return Card{}, invalid("front_length", fmt.Sprintf("Front must be %d to %d characters", minFrontLength, maxFrontLength))
	}
	if n := length(c.Back); n < 1 || n > maxBackLength {
		return Card{}, invalid("back_length", fmt.Sprintf("Back must be 1 to %d characters", maxBackLength))
	}
	if textKey(c.Front) == textKey(c.Back) {
		return Card{}, invalid("same_as_front", "Front and back must be different")
	}
	return c, nil
}

// textKey is what two texts are compared by: the text normalized
// (textnorm.Normalize: no case, no punctuation, ı and i the same), so that
// "Əlaqə" and "əlaqə." are one front. A text of punctuation only normalizes
// to "": it is compared as it was written, trimmed.
func textKey(s string) string {
	if key := textnorm.Normalize(s); key != "" {
		return key
	}
	return strings.TrimSpace(s)
}

// accept goes through the cards of one answer of the AI, and returns those
// that can be saved, normalized, in the AI's order, at most limit of them:
// those that follow the rules, and repeat no front in seen. seen holds the
// textKey of each front kept so far; accept adds the new ones. The cards
// left out are counted in dropped, by rule name.
func accept(written []Card, seen map[string]bool, limit int, dropped map[string]int) []Card {
	var kept []Card
	for _, c := range written {
		if len(kept) == limit {
			dropped["over_count"]++
			continue
		}
		n, err := NormalizeCard(c)
		var bad *InvalidError
		if errors.As(err, &bad) {
			dropped[bad.Rule]++
			continue
		}
		key := textKey(n.Front)
		if seen[key] {
			dropped["duplicate"]++
			continue
		}
		seen[key] = true
		kept = append(kept, n)
	}
	return kept
}

// fronts are the fronts of the cards, in their order.
func fronts(cards []Card) []string {
	list := make([]string, 0, len(cards))
	for _, c := range cards {
		list = append(list, c.Front)
	}
	return list
}

// moveTo returns ids in a new order: id at the index to, and the others in
// their order around it. A to past the end puts id last. ids holds id once.
func moveTo(ids []int64, id int64, to int) []int64 {
	others := make([]int64, 0, len(ids))
	for _, x := range ids {
		if x != id {
			others = append(others, x)
		}
	}
	return slices.Insert(others, min(max(to, 0), len(others)), id)
}

// setTitle is the title of a new set: the user's, else the model's, else
// "Flashcards" and the day in UTC. Each is trimmed and cut to
// maxTitleLength; the model's is also made one line.
func setTitle(user, model string, now time.Time) string {
	if title := clip(strings.TrimSpace(user), maxTitleLength); title != "" {
		return title
	}
	if title := clip(aigen.OneLine(model), maxTitleLength); title != "" {
		return title
	}
	return "Flashcards " + now.UTC().Format(time.DateOnly)
}

// setDescription is the description of a new set: the model's, trimmed and
// cut to maxDescriptionLength.
func setDescription(model string) string {
	return clip(strings.TrimSpace(model), maxDescriptionLength)
}

// clip cuts s to at most n characters, and trims the end of what is left.
func clip(s string, n int) string {
	if length(s) <= n {
		return s
	}
	return strings.TrimSpace(string([]rune(s)[:n]))
}

// length is the number of characters in s, not of bytes: "ə" counts once.
func length(s string) int {
	return utf8.RuneCountInString(s)
}
