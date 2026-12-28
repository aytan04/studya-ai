package ai

import (
	"context"
	"errors"
	"fmt"
)

// WithConcurrencyLimit returns a Generator that runs at most n calls of gen
// at the same time. main wraps the one Gemini in it, and every feature shares
// that Generator (questions now, flashcards and chat later), so the limit
// holds for the whole server. The free tier allows only a few requests a
// minute, and one answer may take many seconds: many calls at once would
// only get 429s.
//
// A call over the limit waits for a free place until its ctx ends. When its
// deadline passes first, it is ErrUnavailable, as a timeout of the API is;
// when it is cancelled (the client has gone), it stays context.Canceled. A
// call holds its place only while it runs: what a feature does before it,
// like uploading files, holds none. An n below 1 counts as 1.
func WithConcurrencyLimit(gen Generator, n int) Generator {
	return &limitedGenerator{gen: gen, places: make(chan struct{}, max(n, 1))}
}

// limitedGenerator is the Generator of WithConcurrencyLimit. places is the
// semaphore: a call puts a value in to take a place, and takes one out when it
// ends. The channel holds at most cap(places) values, so at most that many
// calls run; the next one waits until a value is taken out.
type limitedGenerator struct {
	gen    Generator
	places chan struct{}
}

var _ Generator = (*limitedGenerator)(nil)

func (l *limitedGenerator) GenerateText(ctx context.Context, req Request) (string, error) {
	if err := l.take(ctx); err != nil {
		return "", err
	}
	defer l.give()
	return l.gen.GenerateText(ctx, req)
}

func (l *limitedGenerator) GenerateJSON(ctx context.Context, req Request, schema *Schema, out any) error {
	if err := l.take(ctx); err != nil {
		return err
	}
	defer l.give()
	return l.gen.GenerateJSON(ctx, req, schema, out)
}

// StreamText holds its place for the whole stream: until the answer has
// ended, failed or been stopped.
func (l *limitedGenerator) StreamText(ctx context.Context, req Request, onChunk func(chunk string) error) (StreamResult, error) {
	if err := l.take(ctx); err != nil {
		return StreamResult{}, err
	}
	defer l.give()
	return l.gen.StreamText(ctx, req, onChunk)
}

// take waits for a free place, until ctx ends. A ctx that has ended already
// gets none, even while a place is free: select picks at random among the
// cases that are ready.
func (l *limitedGenerator) take(ctx context.Context) error {
	if ctx.Err() == nil {
		select {
		case l.places <- struct{}{}:
			return nil
		case <-ctx.Done():
		}
	}
	err := ctx.Err()
	if errors.Is(err, context.DeadlineExceeded) {
		return &apiError{kind: ErrUnavailable, err: fmt.Errorf("no free place among the %d AI calls before the deadline: %w", cap(l.places), err)}
	}
	return err
}

// give frees the place that take took. The deferred call runs even when gen
// panics, so a panic does not cost a place for good.
func (l *limitedGenerator) give() {
	<-l.places
}
