package aitest

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aytan04/studya/internal/ai"
)

func TestFakeFileStore(t *testing.T) {
	ctx := context.Background()
	fs := &FakeFileStore{UploadErrs: []error{ai.ErrRateLimited, nil}}

	if _, err := fs.Upload(ctx, strings.NewReader("one"), "application/pdf", "resource-1"); !errors.Is(err, ai.ErrRateLimited) {
		t.Fatalf("first upload: err = %v, want the first of UploadErrs", err)
	}
	f2, err := fs.Upload(ctx, strings.NewReader("two"), "text/plain", "resource-2")
	if err != nil {
		t.Fatalf("second upload: %v", err)
	}
	f3, err := fs.Upload(ctx, strings.NewReader("three"), "image/png", "resource-3")
	if err != nil {
		t.Fatalf("third upload, after UploadErrs: %v", err)
	}
	if f2.Name != "files/fake-1" || f3.Name != "files/fake-2" || f2.URI == f3.URI {
		t.Errorf("names = %q, %q; URIs = %q, %q", f2.Name, f3.Name, f2.URI, f3.URI)
	}
	if f2.MIMEType != "text/plain" || f2.Ref() != (ai.FileRef{URI: f2.URI, MIMEType: "text/plain"}) {
		t.Errorf("file = %+v", f2)
	}
	if d := time.Until(f2.ExpiresAt); d < 46*time.Hour || d > 47*time.Hour {
		t.Errorf("ExpiresAt is %v from now, want 47 hours", d)
	}

	ups := fs.Uploads()
	if len(ups) != 3 {
		t.Fatalf("%d uploads recorded, want 3", len(ups))
	}
	if string(ups[0].Data) != "one" || ups[0].Err != ai.ErrRateLimited || ups[0].File != (ai.UploadedFile{}) {
		t.Errorf("the failed upload was recorded as %+v", ups[0])
	}
	if string(ups[1].Data) != "two" || ups[1].MIMEType != "text/plain" || ups[1].DisplayName != "resource-2" || ups[1].File != f2 {
		t.Errorf("the second upload was recorded as %+v", ups[1])
	}

	boom := errors.New("boom")
	fs.DeleteErr = boom
	if err := fs.Delete(ctx, f2.Name); err != boom {
		t.Errorf("Delete = %v, want DeleteErr", err)
	}
	if got := fs.Deleted(); len(got) != 1 || got[0] != f2.Name {
		t.Errorf("Deleted() = %v", got)
	}
}

func TestFakeFileStoreExpiresIn(t *testing.T) {
	fs := &FakeFileStore{ExpiresIn: time.Hour}
	f, err := fs.Upload(context.Background(), strings.NewReader("x"), "application/pdf", "r")
	if err != nil {
		t.Fatal(err)
	}
	if d := time.Until(f.ExpiresAt); d < 59*time.Minute || d > time.Hour {
		t.Errorf("ExpiresAt is %v from now, want 1 hour", d)
	}
}

func TestFakeFileStoreInManyGoroutines(t *testing.T) {
	fs := &FakeFileStore{}
	var wg sync.WaitGroup
	for range 20 {
		wg.Go(func() {
			if _, err := fs.Upload(context.Background(), strings.NewReader("x"), "application/pdf", "r"); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	seen := map[string]bool{}
	for _, u := range fs.Uploads() {
		if seen[u.File.Name] {
			t.Errorf("the name %q came twice", u.File.Name)
		}
		seen[u.File.Name] = true
	}
	if len(seen) != 20 {
		t.Errorf("%d different files, want 20", len(seen))
	}
}

func TestFakeGenerator(t *testing.T) {
	ctx := context.Background()
	g := &FakeGenerator{
		Answers: []Answer{{Err: ai.ErrRateLimited}, {Text: "<p>part", Err: ai.ErrTruncated}},
		Text:    "<p>default</p>",
	}
	req := ai.Request{Prompt: "p", FileURIs: []ai.FileRef{{URI: "u", MIMEType: "application/pdf"}}}

	for i, want := range []Answer{{Err: ai.ErrRateLimited}, {Text: "<p>part", Err: ai.ErrTruncated}, {Text: "<p>default</p>"}, {Text: "<p>default</p>"}} {
		text, err := g.GenerateText(ctx, req)
		if text != want.Text || err != want.Err {
			t.Errorf("call %d = %q, %v; want %q, %v", i+1, text, err, want.Text, want.Err)
		}
	}
	calls := g.Calls()
	if len(calls) != 4 || calls[0].JSON || calls[0].Request.Prompt != "p" || calls[0].Request.FileURIs[0].URI != "u" {
		t.Errorf("calls = %+v", calls)
	}
}

func TestFakeGeneratorJSON(t *testing.T) {
	ctx := context.Background()
	schema := &ai.Schema{Type: ai.TypeObject, Fields: []ai.Field{{Name: "n", Schema: &ai.Schema{Type: ai.TypeInteger}}}}
	g := &FakeGenerator{Answers: []Answer{{Text: `{"n": 3}`}, {Text: "not JSON"}, {Err: ai.ErrUnavailable}}}

	var out struct {
		N int `json:"n"`
	}
	if err := g.GenerateJSON(ctx, ai.Request{Prompt: "p"}, schema, &out); err != nil || out.N != 3 {
		t.Errorf("first call: out.N = %d, err = %v; want 3, nil", out.N, err)
	}
	if err := g.GenerateJSON(ctx, ai.Request{Prompt: "p"}, schema, &out); !errors.Is(err, ai.ErrInvalidOutput) {
		t.Errorf("text that is not JSON: err = %v, want ErrInvalidOutput", err)
	}
	if err := g.GenerateJSON(ctx, ai.Request{Prompt: "p"}, schema, &out); err != ai.ErrUnavailable {
		t.Errorf("an answer with Err: err = %v, want it", err)
	}
	if calls := g.Calls(); len(calls) != 3 || !calls[0].JSON || calls[0].Schema != schema {
		t.Errorf("calls = %+v", calls)
	}
}

// An answer's Usage is added to the Request's, as Gemini adds the tokens it
// reports: two calls sum up. A Request without Usage asks for nothing.
func TestFakeGeneratorReportsUsage(t *testing.T) {
	ctx := context.Background()
	g := &FakeGenerator{Answers: []Answer{
		{Text: `{"n": 1}`, Usage: ai.Usage{InputTokens: 100, OutputTokens: 20, ThinkingTokens: 3}},
		{Text: "not JSON", Usage: ai.Usage{InputTokens: 50, OutputTokens: 10, ThinkingTokens: 1}},
		{Text: `{"n": 3}`, Usage: ai.Usage{InputTokens: 7}},
	}}
	schema := &ai.Schema{Type: ai.TypeObject, Fields: []ai.Field{{Name: "n", Schema: &ai.Schema{Type: ai.TypeInteger}}}}
	var usage ai.Usage
	var out struct{ N int }
	_ = g.GenerateJSON(ctx, ai.Request{Prompt: "p", Usage: &usage}, schema, &out)
	_ = g.GenerateJSON(ctx, ai.Request{Prompt: "p", Usage: &usage}, schema, &out)
	if want := (ai.Usage{InputTokens: 150, OutputTokens: 30, ThinkingTokens: 4}); usage != want {
		t.Errorf("usage = %+v, want %+v", usage, want)
	}
	if err := g.GenerateJSON(ctx, ai.Request{Prompt: "p"}, schema, &out); err != nil || out.N != 3 {
		t.Errorf("without Usage: %v, %d", err, out.N)
	}
}

// A schema with a mistake is refused, as Gemini refuses it, before anything
// is recorded: so a service's tests check its schema too.
func TestFakeGeneratorChecksTheSchema(t *testing.T) {
	g := &FakeGenerator{Text: `{"n": 3}`}
	var out struct{ N int }
	bad := &ai.Schema{Type: ai.TypeObject} // an object without fields
	err := g.GenerateJSON(context.Background(), ai.Request{Prompt: "p"}, bad, &out)
	if err == nil || err.Error() != "ai: schema: the answer is an object without fields" || len(g.Calls()) != 0 {
		t.Errorf("err = %v, %d calls; want the schema's mistake, no call", err, len(g.Calls()))
	}
}

// A call whose context has ended does nothing, as with Gemini.
func TestFakesWithAContextThatEnded(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	fs := &FakeFileStore{}
	g := &FakeGenerator{Text: "x"}
	var out any
	for name, err := range map[string]error{
		"Upload":       func() error { _, err := fs.Upload(ctx, strings.NewReader("x"), "application/pdf", "r"); return err }(),
		"Delete":       fs.Delete(ctx, "files/fake-1"),
		"GenerateText": func() error { _, err := g.GenerateText(ctx, ai.Request{Prompt: "p"}); return err }(),
		"GenerateJSON": g.GenerateJSON(ctx, ai.Request{Prompt: "p"}, &ai.Schema{Type: ai.TypeString}, &out),
	} {
		if !errors.Is(err, context.Canceled) {
			t.Errorf("%s: err = %v, want context.Canceled", name, err)
		}
	}
	if len(fs.Uploads()) != 0 || len(fs.Deleted()) != 0 || len(g.Calls()) != 0 {
		t.Error("a call with an ended context was recorded")
	}
}

// StreamText sends the Chunks in order, each after ChunkDelay, and records
// the call; the result is their text, FinishReason and StreamUsage.
func TestFakeStreamText(t *testing.T) {
	g := &FakeGenerator{Chunks: []string{"One", " two", " three"}, ChunkDelay: 20 * time.Millisecond, StreamUsage: ai.Usage{InputTokens: 7, OutputTokens: 3}}
	usage := &ai.Usage{}
	var got []string
	start := time.Now()
	res, err := g.StreamText(context.Background(), ai.Request{Prompt: "p", Usage: usage}, func(c string) error {
		got = append(got, c)
		return nil
	})
	if err != nil || res != (ai.StreamResult{Text: "One two three", InputTokens: 7, OutputTokens: 3, FinishReason: "STOP"}) {
		t.Errorf("StreamText = %+v, %v", res, err)
	}
	if strings.Join(got, "|") != "One| two| three" || time.Since(start) < 60*time.Millisecond {
		t.Errorf("chunks %q after %v, want 3, each after 20 ms", got, time.Since(start))
	}
	if *usage != (ai.Usage{InputTokens: 7, OutputTokens: 3}) {
		t.Errorf("Usage %+v", *usage)
	}
	if calls := g.Calls(); len(calls) != 1 || !calls[0].Stream || calls[0].JSON || calls[0].Request.Prompt != "p" {
		t.Errorf("calls %+v", calls)
	}
	g.FinishReason = "MAX_TOKENS"
	if res, _ := g.StreamText(context.Background(), ai.Request{Prompt: "p"}, func(string) error { return nil }); res.FinishReason != "MAX_TOKENS" {
		t.Errorf("FinishReason %q", res.FinishReason)
	}
}

// With StreamErr, the stream fails after FailAfter chunks, with the text so
// far; an error of onChunk stops it at once; so does the end of ctx.
func TestFakeStreamTextStops(t *testing.T) {
	errBusy := ai.RateLimitError(time.Second)
	chunks := []string{"a", "b", "c"}
	for _, tt := range []struct {
		failAfter int
		text      string
	}{{0, ""}, {2, "ab"}, {3, "abc"}} {
		g := &FakeGenerator{Chunks: chunks, StreamErr: errBusy, FailAfter: tt.failAfter}
		res, err := g.StreamText(context.Background(), ai.Request{Prompt: "p"}, func(string) error { return nil })
		if !errors.Is(err, ai.ErrRateLimited) || res.Text != tt.text || res.FinishReason != "" {
			t.Errorf("FailAfter %d: %+v, %v; want %q and the error", tt.failAfter, res, err, tt.text)
		}
	}
	g := &FakeGenerator{Chunks: chunks}
	errStop := errors.New("stop")
	res, err := g.StreamText(context.Background(), ai.Request{Prompt: "p"}, func(c string) error {
		if c == "b" {
			return errStop
		}
		return nil
	})
	if !errors.Is(err, errStop) || res.Text != "ab" {
		t.Errorf("onChunk's error: %+v, %v", res, err)
	}
	g = &FakeGenerator{Chunks: chunks, ChunkDelay: time.Hour}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if _, err := g.StreamText(ctx, ai.Request{Prompt: "p"}, func(string) error { return nil }); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("past the deadline: %v", err)
	}
}
