// Package ai is how the app talks to the AI model. A FileStore uploads files
// for the model to read, and a Generator asks the model for text or JSON.
//
// The services see only these interfaces and this package's own types and
// errors, never the Gemini SDK (the same idea as IGeminiService in Nextudy).
// So the SDK, which changes often, can change, and another model could even
// replace Gemini, without touching the services. gemini.go is the code on
// Gemini; package aitest has fakes for tests.
package ai

import (
	"context"
	"errors"
	"io"
	"time"
)

// UploadedFile is a file in the model's file store. Name is how the store
// knows it ("files/abc-123"): Delete takes it. URI is how a Request points to
// it. ExpiresAt is when the store deletes it by itself: Gemini keeps files for
// 48 hours.
type UploadedFile struct {
	Name      string
	URI       string
	MIMEType  string
	ExpiresAt time.Time
}

// Ref is the FileRef that puts f in a Request.
func (f UploadedFile) Ref() FileRef {
	return FileRef{URI: f.URI, MIMEType: f.MIMEType}
}

// FileRef points a Request to an uploaded file.
type FileRef struct {
	URI      string
	MIMEType string
}

// FileStore keeps files for the model to read.
type FileStore interface {
	// Upload sends the file that r holds, of type mimeType, and returns it
	// once the model can read it (its state is ACTIVE). displayName is only a
	// label in the store's list of files.
	Upload(ctx context.Context, r io.Reader, mimeType, displayName string) (UploadedFile, error)
	// Delete deletes the file called name. A file that is already gone (it
	// expired, or was deleted before) is not an error.
	Delete(ctx context.Context, name string) error
}

// Generator asks the model for an answer.
type Generator interface {
	// GenerateText returns the model's answer as text. An answer that
	// stopped before its end comes back with ErrTruncated, together with the
	// part that was written.
	GenerateText(ctx context.Context, req Request) (string, error)
	// GenerateJSON makes the model answer with JSON that fits schema, and
	// unmarshals the answer into out, which must be a pointer. An answer that
	// is not such JSON, or that was cut, is ErrInvalidOutput.
	GenerateJSON(ctx context.Context, req Request, schema *Schema, out any) error
}

// Request is one question to the model.
type Request struct {
	System          string    // how to answer: the model's instructions; may be empty
	Prompt          string    // the question itself
	FileURIs        []FileRef // the files the model reads with the question
	Temperature     *float32  // how much answers may vary; nil: the model's default
	MaxOutputTokens int32     // the longest answer, in tokens; 0: the model's own limit
	// Usage, when not nil, gets the tokens of the call added to it, as the API
	// counts them, also when the answer cannot be used: a feature that asks
	// twice sums both calls, for its log.
	Usage *Usage
}

// Usage is how many tokens calls used, as the API reports them.
type Usage struct {
	InputTokens    int // the prompt, with its files
	OutputTokens   int // the answer
	ThinkingTokens int // the model's thinking before the answer, which counts as output
}

// The errors of this package. The Gemini code turns every error of the SDK
// and the API into one of them, in one function (mapError, in errors.go), so
// a service can decide what to do without knowing the SDK. An error that fits
// none of them (a request that Gemini refuses with a 400, a file it cannot
// read) comes back as it is: trying again would not help.
var (
	// ErrNotConfigured: there is no API key (GEMINI_API_KEY is empty), so
	// nothing was sent. Development allows that.
	ErrNotConfigured = errors.New("ai: no API key is set")
	// ErrRateLimited: 429 RESOURCE_EXHAUSTED, a limit of the free tier is
	// reached. Try again later: RetryAfter says when, if the API said.
	ErrRateLimited = errors.New("ai: rate limited by the API")
	// ErrUnavailable: the API's servers failed (5xx), did not answer in time,
	// or could not be reached. Try again later.
	ErrUnavailable = errors.New("ai: the API is unavailable")
	// ErrBadAPIKey: 401 or 403, the API key is wrong, or may not do this. The
	// server is misconfigured: log it as an error.
	ErrBadAPIKey = errors.New("ai: the API key is not valid, or not allowed")
	// ErrBadModel: 404 for the model, so GEMINI_MODEL names no model that the
	// key can use. The server is misconfigured too.
	ErrBadModel = errors.New("ai: the model does not exist")
	// ErrInvalidOutput: the model's answer cannot be used: there is none, it
	// was blocked, or its JSON does not fit.
	ErrInvalidOutput = errors.New("ai: the model's answer cannot be used")
	// ErrTruncated: the answer stopped before its end. It reached
	// MaxOutputTokens, or the model stopped for another reason (safety,
	// copyright). GenerateText returns it together with the part that was
	// written.
	ErrTruncated = errors.New("ai: the answer was cut off")
)

// RetryAfter is how long the API asked to wait before the next try, when err
// is an ErrRateLimited that said so. Otherwise it is 0, and the caller picks
// its own wait.
func RetryAfter(err error) time.Duration {
	var e *apiError
	if errors.As(err, &e) {
		return e.retryAfter
	}
	return 0
}

// RateLimitError is an ErrRateLimited whose RetryAfter is wait, as a 429 that
// names its wait gives. Fakes in tests return it.
func RateLimitError(wait time.Duration) error {
	return &apiError{kind: ErrRateLimited, err: errors.New("429 RESOURCE_EXHAUSTED"), retryAfter: wait}
}
