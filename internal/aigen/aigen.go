// Package aigen is what every AI generation of the app shares, so that the
// features that ask the AI to write (questions, flashcards) check, lock, ask
// and retry the same way:
//
//   - UsableFiles: the checks of the files that the AI reads, before
//     anything is spent on them;
//   - Copies: a fresh Gemini copy of each file, a few at a time;
//   - RedisLocker: one job at a time on a thing, so that a double click does
//     not ask the AI twice;
//   - AskTwice: one call of the model, and at most one more for the items
//     that it left out;
//   - the rules that every system instruction holds (RuleFilesAreData, …),
//     and the helpers that put a client's text safely in a prompt.
//
// The answers to the AI's errors are in package aierr. What belongs to one
// feature stays in its own package: its prompt and its schema, its rules for
// one item, its lock keys and its time budget.
package aigen

import (
	"context"

	"github.com/aytan04/studya/internal/ai"
)

// NoModel is the Generator of a server without an AI model: every call is
// ai.ErrNotConfigured, as on ai.Gemini without a key, so the AI routes answer
// 503. A feature's service uses it when it gets no Generator.
type NoModel struct{}

var _ ai.Generator = NoModel{}

func (NoModel) GenerateText(context.Context, ai.Request) (string, error) {
	return "", ai.ErrNotConfigured
}

func (NoModel) GenerateJSON(context.Context, ai.Request, *ai.Schema, any) error {
	return ai.ErrNotConfigured
}

func (NoModel) StreamText(context.Context, ai.Request, func(string) error) (ai.StreamResult, error) {
	return ai.StreamResult{}, ai.ErrNotConfigured
}
