// Package aitest has fakes of the ai interfaces, for the tests of the code
// that uses them, in this day and the later ones. A fake sends nothing
// anywhere: it records each call and returns what the test set up. Many
// goroutines may use one at the same time, as the processor's workers do.
package aitest

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"sync"
	"time"

	"github.com/aytan04/studya/internal/ai"
)

// FakeFileStore is an ai.FileStore that keeps nothing. Set its fields before
// the code under test runs.
type FakeFileStore struct {
	// UploadErrs are the errors of the first uploads, in order: a nil one
	// lets that upload succeed. Once they are used up, every upload succeeds.
	UploadErrs []error
	// DeleteErr is what every Delete returns.
	DeleteErr error
	// ExpiresIn is how long an uploaded file is said to last; 0 means 47
	// hours, as with Gemini.
	ExpiresIn time.Duration

	mu      sync.Mutex
	uploads []Upload
	deleted []string
	count   int
}

// Upload is one call of FakeFileStore.Upload.
type Upload struct {
	MIMEType    string
	DisplayName string
	Data        []byte          // all that the reader held
	File        ai.UploadedFile // what the call returned; empty when it failed
	Err         error           // the error the call returned
}

var _ ai.FileStore = (*FakeFileStore)(nil)

// Upload reads the whole file, as the real one does, and records the call. A
// successful upload returns the file "files/fake-1", then "files/fake-2", and
// so on.
func (f *FakeFileStore) Upload(ctx context.Context, r io.Reader, mimeType, displayName string) (ai.UploadedFile, error) {
	if err := ctx.Err(); err != nil {
		return ai.UploadedFile{}, err
	}
	data, err := io.ReadAll(r)
	if err != nil {
		return ai.UploadedFile{}, fmt.Errorf("aitest: read the file: %w", err)
	}

	f.mu.Lock()
	defer f.mu.Unlock()
	call := Upload{MIMEType: mimeType, DisplayName: displayName, Data: data}
	if len(f.UploadErrs) > 0 {
		call.Err, f.UploadErrs = f.UploadErrs[0], f.UploadErrs[1:]
	}
	if call.Err == nil {
		f.count++
		expiresIn := f.ExpiresIn
		if expiresIn == 0 {
			expiresIn = 47 * time.Hour
		}
		name := fmt.Sprintf("files/fake-%d", f.count)
		call.File = ai.UploadedFile{
			Name:      name,
			URI:       "https://gemini.test/v1/" + name,
			MIMEType:  mimeType,
			ExpiresAt: time.Now().Add(expiresIn),
		}
	}
	f.uploads = append(f.uploads, call)
	return call.File, call.Err
}

// Delete records the name and returns DeleteErr.
func (f *FakeFileStore) Delete(ctx context.Context, name string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.deleted = append(f.deleted, name)
	return f.DeleteErr
}

// Uploads returns the calls of Upload so far, in order.
func (f *FakeFileStore) Uploads() []Upload {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]Upload(nil), f.uploads...)
}

// Deleted returns the names that Delete got so far, in order.
func (f *FakeFileStore) Deleted() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.deleted...)
}

// FakeGenerator is an ai.Generator that answers what the test set up. Each
// call of GenerateText or GenerateJSON takes the next of Answers; once they
// are used up, every call answers Text and Err. StreamText streams Chunks.
// Set its fields before the code under test runs.
type FakeGenerator struct {
	Answers []Answer
	Text    string
	Err     error

	// StreamText sends Chunks one by one, each after ChunkDelay. With
	// StreamErr set, it fails with it after FailAfter chunks (0: before the
	// first). Otherwise the stream ends with FinishReason ("STOP" when
	// empty), and StreamUsage is its tokens.
	Chunks       []string
	ChunkDelay   time.Duration
	StreamErr    error
	FailAfter    int
	FinishReason string
	StreamUsage  ai.Usage

	mu    sync.Mutex
	calls []Call
}

// Answer is the answer to one call. For GenerateJSON, Text is the JSON that
// is unmarshalled into out. Err may come with Text: ai.ErrTruncated does.
// Usage is added to the Request's Usage, when it has one, as Gemini adds the
// tokens it reports.
type Answer struct {
	Text  string
	Err   error
	Usage ai.Usage
}

// Call is one call of a FakeGenerator.
type Call struct {
	JSON    bool       // GenerateJSON
	Stream  bool       // StreamText; both false for GenerateText
	Request ai.Request // what was asked
	Schema  *ai.Schema // GenerateJSON's schema
}

var _ ai.Generator = (*FakeGenerator)(nil)

// GenerateText records the call and returns the next answer.
func (g *FakeGenerator) GenerateText(ctx context.Context, req ai.Request) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	a := g.next(Call{Request: req})
	return a.Text, a.Err
}

// GenerateJSON records the call, and unmarshals the next answer's Text into
// out. Text that is not JSON for out is ai.ErrInvalidOutput, as with Gemini.
// A schema with a mistake is refused first, as Gemini refuses it, and the
// call is not recorded: nothing would have been sent.
func (g *FakeGenerator) GenerateJSON(ctx context.Context, req ai.Request, schema *ai.Schema, out any) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := schema.Check(); err != nil {
		return err
	}
	a := g.next(Call{JSON: true, Request: req, Schema: schema})
	if a.Err != nil {
		return a.Err
	}
	if err := json.Unmarshal([]byte(a.Text), out); err != nil {
		return fmt.Errorf("%w: %w", ai.ErrInvalidOutput, err)
	}
	return nil
}

// StreamText records the call, and sends the Chunks to onChunk, each after
// ChunkDelay, until StreamErr after FailAfter of them, an error of onChunk,
// or the end of ctx. The result holds the text sent so far, also next to
// its error, as with Gemini.
func (g *FakeGenerator) StreamText(ctx context.Context, req ai.Request, onChunk func(chunk string) error) (ai.StreamResult, error) {
	g.mu.Lock()
	g.calls = append(g.calls, Call{Stream: true, Request: req})
	chunks, delay, failErr, failAfter := append([]string(nil), g.Chunks...), g.ChunkDelay, g.StreamErr, g.FailAfter
	reason, usage := g.FinishReason, g.StreamUsage
	g.mu.Unlock()
	if reason == "" {
		reason = "STOP"
	}
	var res ai.StreamResult
	for i, chunk := range chunks {
		if failErr != nil && i == failAfter {
			return res, failErr
		}
		if err := wait(ctx, delay); err != nil {
			return res, err
		}
		res.Text += chunk
		if err := onChunk(chunk); err != nil {
			return res, err
		}
	}
	if failErr != nil {
		return res, failErr
	}
	res.FinishReason = reason
	res.InputTokens, res.OutputTokens = int32(usage.InputTokens), int32(usage.OutputTokens) //nolint:gosec // G115: a test's small numbers
	if u := req.Usage; u != nil {
		u.InputTokens += usage.InputTokens
		u.OutputTokens += usage.OutputTokens
		u.ThinkingTokens += usage.ThinkingTokens
	}
	return res, nil
}

// wait waits d, or returns ctx's error when it ends first.
func wait(ctx context.Context, d time.Duration) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if d <= 0 {
		return nil
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// next records the call and takes its answer, whose Usage it adds to the
// call's.
func (g *FakeGenerator) next(c Call) Answer {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.calls = append(g.calls, c)
	a := Answer{Text: g.Text, Err: g.Err}
	if len(g.Answers) > 0 {
		a = g.Answers[0]
		g.Answers = g.Answers[1:]
	}
	if u := c.Request.Usage; u != nil {
		u.InputTokens += a.Usage.InputTokens
		u.OutputTokens += a.Usage.OutputTokens
		u.ThinkingTokens += a.Usage.ThinkingTokens
	}
	return a
}

// Calls returns the calls so far, in order.
func (g *FakeGenerator) Calls() []Call {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]Call(nil), g.calls...)
}
