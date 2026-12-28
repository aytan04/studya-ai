package ai

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"
)

// The tests of Gemini.StreamText, on fakeAPI: the real SDK reads a fake
// stream of server-sent events, as Gemini sends them for
// streamGenerateContent?alt=sse.

// streamGenerate answers streamGenerateContent, with f.stream, or else
// okStream.
func (f *fakeAPI) streamGenerate(w http.ResponseWriter, r *http.Request, body []byte) {
	var req map[string]any
	_ = json.Unmarshal(body, &req)
	f.mu.Lock()
	f.streamed = append(f.streamed, req)
	stream := f.stream
	f.mu.Unlock()
	if stream == nil {
		stream = okStream
	}
	stream(w, r)
}

// streamedBodies is a copy of the bodies of the stream requests so far.
func (f *fakeAPI) streamedBodies() []map[string]any {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.streamed)
}

// okStream streams a short answer in two chunks.
func okStream(w http.ResponseWriter, _ *http.Request) {
	writeStream(w, chunk("ANSWER", "", 1), chunk("-SECRET", "STOP", 30))
}

// chunk is one chunk of a stream as the API sends it: some text (none when
// empty), the finish reason (empty but in the last one), and the totals of
// the tokens so far, which every chunk repeats.
func chunk(text, finishReason string, outputTokens int) map[string]any {
	candidate := map[string]any{}
	if text != "" {
		candidate["content"] = map[string]any{"role": "model", "parts": []any{map[string]any{"text": text}}}
	}
	if finishReason != "" {
		candidate["finishReason"] = finishReason
	}
	return map[string]any{
		"candidates": []any{candidate},
		"usageMetadata": map[string]any{
			"promptTokenCount": 120, "candidatesTokenCount": outputTokens, "thoughtsTokenCount": 5,
		},
	}
}

// writeStream sends the chunks as server-sent events, each at once.
func writeStream(w http.ResponseWriter, chunks ...map[string]any) {
	w.Header().Set("Content-Type", "text/event-stream")
	flusher, _ := w.(http.Flusher)
	for _, c := range chunks {
		b, _ := json.Marshal(c)
		_, _ = fmt.Fprintf(w, "data: %s\n\n", b)
		if flusher != nil {
			flusher.Flush()
		}
	}
}

// gone waits until the client has left (its request's context ends), at
// most 5 seconds: code that never closes the stream fails a test instead
// of hanging it.
func gone(r *http.Request) {
	select {
	case <-r.Context().Done():
	case <-time.After(5 * time.Second):
	}
}

// collect is an onChunk that keeps every chunk.
func collect(got *[]string) func(string) error {
	return func(c string) error {
		*got = append(*got, c)
		return nil
	}
}

// The chunks come to onChunk in order. The result has the whole text, the
// last totals of the tokens (not their sum) and the finish reason. The
// request holds the history, then the user's turn with the files and the
// question, the instructions and the config. The log has the tokens and
// the number of chunks, but no word of the question or the answer.
func TestStreamText(t *testing.T) {
	g, api, logs := newTestGemini(t)
	api.stream = func(w http.ResponseWriter, _ *http.Request) {
		writeStream(w, chunk("Bakı is ", "", 2), chunk("the capital ", "", 6), chunk("of Azerbaijan.", "", 29), chunk("", "STOP", 30))
	}
	var got []string
	usage := &Usage{}
	temperature := float32(0.5)
	res, err := g.StreamText(context.Background(), Request{
		System:          "SYSTEM-SECRET",
		History:         []Turn{{Role: RoleUser, Text: "HISTORY-SECRET question"}, {Role: RoleModel, Text: "HISTORY-SECRET answer"}},
		Prompt:          "PROMPT-SECRET",
		FileURIs:        []FileRef{{URI: fileURI, MIMEType: "application/pdf"}},
		Temperature:     &temperature,
		MaxOutputTokens: 2048,
		Usage:           usage,
	}, collect(&got))
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"Bakı is ", "the capital ", "of Azerbaijan."}; !slices.Equal(got, want) {
		t.Errorf("chunks %q, want %q", got, want)
	}
	if want := (StreamResult{Text: "Bakı is the capital of Azerbaijan.", InputTokens: 120, OutputTokens: 30, FinishReason: "STOP"}); res != want {
		t.Errorf("result %+v, want %+v", res, want)
	}
	if *usage != (Usage{InputTokens: 120, OutputTokens: 30, ThinkingTokens: 5}) {
		t.Errorf("Usage %+v, want the last totals: 120, 30, 5", *usage)
	}
	bodies := api.streamedBodies()
	if len(bodies) != 1 {
		t.Fatalf("%d stream requests, want 1", len(bodies))
	}
	body := bodies[0]
	for path, want := range map[string]any{
		"0 role": "user", "0 text": "HISTORY-SECRET question",
		"1 role": "model", "1 text": "HISTORY-SECRET answer",
		"2 role": "user", "2 file": fileURI, "2 text": "PROMPT-SECRET",
	} {
		var got any
		switch path {
		case "0 role", "1 role", "2 role":
			got = at(body, "contents", int(path[0]-'0'), "role")
		case "0 text", "1 text":
			got = at(body, "contents", int(path[0]-'0'), "parts", 0, "text")
		case "2 file":
			got = at(body, "contents", 2, "parts", 0, "fileData", "fileUri")
		case "2 text":
			got = at(body, "contents", 2, "parts", 1, "text")
		}
		if got != want {
			t.Errorf("contents %s = %v, want %v", path, got, want)
		}
	}
	if n := len(at(body, "contents").([]any)); n != 3 {
		t.Errorf("%d contents, want the 2 turns and the question", n)
	}
	if at(body, "systemInstruction", "parts", 0, "text") != "SYSTEM-SECRET" ||
		at(body, "generationConfig", "maxOutputTokens") != float64(2048) || at(body, "generationConfig", "temperature") != 0.5 {
		t.Errorf("the instructions and the config: %v, %v", at(body, "systemInstruction"), at(body, "generationConfig"))
	}
	if q := api.queries[len(api.queries)-1]; q != "alt=sse" {
		t.Errorf("the query is %q, want alt=sse", q)
	}
	line := logs.String()
	if !strings.Contains(line, `msg="gemini call done" op=stream_text model=test-model chunks=3 finish_reason=STOP input_tokens=120 output_tokens=30 thinking_tokens=5 duration=`) {
		t.Errorf("the log: %s", line)
	}
	for _, secret := range []string{"SECRET", "Bakı", "capital", testKey} {
		if strings.Contains(line, secret) {
			t.Errorf("the log holds %q: %s", secret, line)
		}
	}
}

// GenerateText sends the history too, before the question.
func TestGenerateTextSendsTheHistory(t *testing.T) {
	g, api, _ := newTestGemini(t)
	if _, err := g.GenerateText(context.Background(), Request{
		History: []Turn{{Role: RoleUser, Text: "Q1"}, {Role: RoleModel, Text: "A1"}},
		Prompt:  "Q2",
	}); err != nil {
		t.Fatal(err)
	}
	body := api.generated[0]
	if at(body, "contents", 0, "parts", 0, "text") != "Q1" || at(body, "contents", 1, "role") != "model" ||
		at(body, "contents", 2, "parts", 0, "text") != "Q2" || len(at(body, "contents").([]any)) != 3 {
		t.Errorf("contents %v, want Q1, A1, Q2", at(body, "contents"))
	}
}

// An error of onChunk stops the stream at once: StreamText returns that
// error as it is, with the text so far, and the SDK closes the stream, so
// Gemini stops writing. It is no failure of Gemini, and is logged so.
func TestStreamTextStopsWhenOnChunkFails(t *testing.T) {
	g, api, logs := newTestGemini(t)
	closed := make(chan struct{})
	api.stream = func(w http.ResponseWriter, r *http.Request) {
		writeStream(w, chunk("One. ", "", 1), chunk("Two. ", "", 2))
		gone(r) // the client left
		close(closed)
	}
	errStop := errors.New("the socket is closed")
	var got []string
	res, err := g.StreamText(context.Background(), Request{Prompt: "p"}, func(c string) error {
		got = append(got, c)
		return errStop
	})
	if !errors.Is(err, errStop) || res.Text != "One. " || len(got) != 1 {
		t.Errorf("StreamText = %+v, %v after %q; want errStop and the first chunk", res, err, got)
	}
	select {
	case <-closed:
	case <-time.After(5 * time.Second):
		t.Error("the stream was not closed")
	}
	if line := logs.String(); !strings.Contains(line, `msg="gemini stream stopped by its caller" op=stream_text`) || strings.Contains(line, "failed") {
		t.Errorf("the log: %s", line)
	}
}

// How a stream that read to its end counts: a finished answer is fine; one
// cut by MaxOutputTokens is ErrTruncated with its text; a blocked question,
// an answer the model stopped (SAFETY, RECITATION, …) or one without text
// is ErrInvalidOutput, also when some of it has already gone to onChunk.
func TestStreamTextEndings(t *testing.T) {
	blocked := map[string]any{"promptFeedback": map[string]any{"blockReason": "SAFETY"}}
	tests := []struct {
		name     string
		chunks   []map[string]any
		want     error
		text     string
		reason   string
		inChunks int
		says     string // in the error's text
	}{
		{"finished", []map[string]any{chunk("Fine.", "STOP", 3)}, nil, "Fine.", "STOP", 1, ""},
		{"without a finish reason", []map[string]any{chunk("Fine.", "", 3)}, nil, "Fine.", "", 1, ""},
		{"cut by MaxOutputTokens", []map[string]any{chunk("Half of ", "", 3), chunk("it", "MAX_TOKENS", 4)}, ErrTruncated, "Half of it", "MAX_TOKENS", 2, "finish reason MAX_TOKENS"},
		{"cut with no text", []map[string]any{chunk("", "MAX_TOKENS", 0)}, ErrInvalidOutput, "", "MAX_TOKENS", 0, "the answer is empty"},
		{"stopped for safety", []map[string]any{chunk("Part one. ", "", 3), chunk("", "SAFETY", 3)}, ErrInvalidOutput, "Part one. ", "SAFETY", 1, "the model stopped the answer (finish reason SAFETY)"},
		{"stopped as a recitation", []map[string]any{chunk("Quote: ", "RECITATION", 3)}, ErrInvalidOutput, "Quote: ", "RECITATION", 1, "finish reason RECITATION"},
		{"an empty answer", []map[string]any{chunk("", "STOP", 0)}, ErrInvalidOutput, "", "STOP", 0, "the answer is empty"},
		{"a blocked question", []map[string]any{blocked}, ErrInvalidOutput, "", "", 0, "the question was blocked (SAFETY)"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			g, api, _ := newTestGemini(t)
			chunks := tt.chunks
			api.stream = func(w http.ResponseWriter, _ *http.Request) { writeStream(w, chunks...) }
			var got []string
			res, err := g.StreamText(context.Background(), Request{Prompt: "p"}, collect(&got))
			if tt.want == nil && err != nil || tt.want != nil && !errors.Is(err, tt.want) {
				t.Errorf("err = %v, want %v", err, tt.want)
			}
			if res.Text != tt.text || res.FinishReason != tt.reason || len(got) != tt.inChunks {
				t.Errorf("result %+v after %d chunks, want text %q, reason %q, %d chunks", res, len(got), tt.text, tt.reason, tt.inChunks)
			}
			if tt.says != "" && (err == nil || !strings.Contains(err.Error(), tt.says)) {
				t.Errorf("err = %v, want it to say %q", err, tt.says)
			}
		})
	}
}

// The API's errors map as GenerateText's do, before the stream and in the
// middle of it. In the middle, the text so far comes back with the error.
func TestStreamTextErrors(t *testing.T) {
	tests := []struct {
		name     string
		fail     *failure
		want     error // nil: none of the sentinels
		wantWait time.Duration
	}{
		{"a model that does not exist", apiFailure(404, "NOT_FOUND", "models/test-model is not found for API version v1"), ErrBadModel, 0},
		{"429 with RetryInfo", apiFailure(429, "RESOURCE_EXHAUSTED", "Quota exceeded", retryInfo("30s")), ErrRateLimited, 30 * time.Second},
		{"401", apiFailure(401, "UNAUTHENTICATED", "Request had invalid authentication credentials."), ErrBadAPIKey, 0},
		{"overloaded", apiFailure(503, "UNAVAILABLE", "The model is overloaded. Please try again later."), ErrUnavailable, 0},
		{"a request that Gemini refuses", apiFailure(400, "INVALID_ARGUMENT", "Request contains an invalid argument."), nil, 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			g, api, _ := newTestGemini(t)
			fail := tt.fail
			api.stream = func(w http.ResponseWriter, _ *http.Request) { fail.write(w) }
			var got []string
			res, err := g.StreamText(context.Background(), Request{Prompt: "p"}, collect(&got))
			checkKind(t, err, tt.want)
			if wait := RetryAfter(err); wait != tt.wantWait {
				t.Errorf("RetryAfter = %v, want %v", wait, tt.wantWait)
			}
			if len(got) != 0 || res.Text != "" {
				t.Errorf("chunks %q, text %q, want none", got, res.Text)
			}
		})
	}
	t.Run("a 429 in the middle", func(t *testing.T) {
		g, api, _ := newTestGemini(t)
		api.stream = func(w http.ResponseWriter, _ *http.Request) {
			writeStream(w, chunk("Before. ", "", 2), map[string]any{"error": map[string]any{
				"code": 429, "status": "RESOURCE_EXHAUSTED", "message": "Quota exceeded",
			}})
		}
		var got []string
		res, err := g.StreamText(context.Background(), Request{Prompt: "p"}, collect(&got))
		checkKind(t, err, ErrRateLimited)
		if res.Text != "Before. " || len(got) != 1 {
			t.Errorf("result %+v after %q, want the first chunk", res, got)
		}
	})
}

// A chunk that the SDK cannot read is ErrUnavailable, and neither the error
// nor the log quotes it: it would hold the answer.
func TestStreamTextUnreadableChunk(t *testing.T) {
	g, api, logs := newTestGemini(t)
	api.stream = func(w http.ResponseWriter, _ *http.Request) {
		writeStream(w, chunk("Fine so far. ", "", 2))
		_, _ = fmt.Fprint(w, "data: {\"candidates\": [ANSWER-SECRET\n\n")
	}
	var got []string
	res, err := g.StreamText(context.Background(), Request{Prompt: "p"}, collect(&got))
	checkKind(t, err, ErrUnavailable)
	if res.Text != "Fine so far. " {
		t.Errorf("text %q, want the chunk before", res.Text)
	}
	if strings.Contains(err.Error(), "ANSWER-SECRET") || strings.Contains(logs.String(), "ANSWER-SECRET") {
		t.Errorf("the chunk is quoted: %v\n%s", err, logs)
	}
}

// The stream has generateTimeout for all of it: past that it is
// ErrUnavailable, with context.DeadlineExceeded inside, and the text so far.
func TestStreamTextTimeout(t *testing.T) {
	g, api, _ := newTestGemini(t)
	g.generateTimeout = 300 * time.Millisecond
	api.stream = func(w http.ResponseWriter, r *http.Request) {
		writeStream(w, chunk("Slow ", "", 1))
		gone(r)
	}
	start := time.Now()
	var got []string
	res, err := g.StreamText(context.Background(), Request{Prompt: "p"}, collect(&got))
	checkKind(t, err, ErrUnavailable)
	if !errors.Is(err, context.DeadlineExceeded) || res.Text != "Slow " {
		t.Errorf("StreamText = %+v, %v; want the deadline and the first chunk", res, err)
	}
	if d := time.Since(start); d > 3*time.Second {
		t.Errorf("it took %v, want about the timeout", d)
	}
}

// A caller that cancels its ctx (the user left) gets context.Canceled, not
// a Gemini error, and the log says the caller stopped it.
func TestStreamTextCancelled(t *testing.T) {
	g, api, logs := newTestGemini(t)
	api.stream = func(w http.ResponseWriter, r *http.Request) {
		writeStream(w, chunk("First. ", "", 1))
		gone(r)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	res, err := g.StreamText(ctx, Request{Prompt: "p"}, func(string) error {
		cancel() // the socket ends while the answer is coming
		return nil
	})
	if !errors.Is(err, context.Canceled) || errors.Is(err, ErrUnavailable) || res.Text != "First. " {
		t.Errorf("StreamText = %+v, %v; want context.Canceled and the first chunk", res, err)
	}
	if line := logs.String(); !strings.Contains(line, "gemini stream stopped by its caller") || strings.Contains(line, "failed") {
		t.Errorf("the log: %s", line)
	}
}

// A request without a question, or with a turn that has a wrong role or no
// text, is refused before anything is sent. Without a key, nothing is sent
// either.
func TestStreamTextRefusesABadRequest(t *testing.T) {
	g, api, _ := newTestGemini(t)
	for _, req := range []Request{
		{Prompt: " "},
		{Prompt: "p", History: []Turn{{Role: "assistant", Text: "What the DB calls it"}}},
		{Prompt: "p", History: []Turn{{Role: RoleUser, Text: "  "}}},
		{Prompt: "p", History: []Turn{{Text: "no role"}}},
	} {
		if _, err := g.StreamText(context.Background(), req, collect(new([]string))); err == nil {
			t.Errorf("%+v was taken", req)
		}
	}
	if n := len(api.streamedBodies()); n != 0 {
		t.Errorf("%d requests were sent, want none", n)
	}
	unset, err := NewGemini(context.Background(), "", "test-model", g.logger)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := unset.StreamText(context.Background(), Request{Prompt: "p"}, collect(new([]string))); !errors.Is(err, ErrNotConfigured) {
		t.Errorf("without a key: %v, want ErrNotConfigured", err)
	}
}

// AutomaticContinuation is off for streams too: a chunk that the server
// marks to be continued gets no second, billed request.
func TestStreamTextSendsOneRequest(t *testing.T) {
	g, api, _ := newTestGemini(t)
	api.stream = func(w http.ResponseWriter, _ *http.Request) {
		c := chunk("To be continued", "", 3)
		c["candidates"].([]any)[0].(map[string]any)["continuationToken"] = "YWJj"
		writeStream(w, c)
	}
	res, err := g.StreamText(context.Background(), Request{Prompt: "p"}, collect(new([]string)))
	if err != nil || res.Text != "To be continued" {
		t.Errorf("StreamText = %+v, %v", res, err)
	}
	if n := len(api.streamedBodies()); n != 1 {
		t.Errorf("%d requests, want 1", n)
	}
}

// A panic in onChunk (or in the SDK) does not crash the caller: it comes
// back as ErrUnavailable, and the stream is closed.
func TestStreamTextSurvivesAPanic(t *testing.T) {
	g, api, _ := newTestGemini(t)
	closed := make(chan struct{})
	api.stream = func(w http.ResponseWriter, r *http.Request) {
		writeStream(w, chunk("Boom", "", 1))
		gone(r)
		close(closed)
	}
	_, err := g.StreamText(context.Background(), Request{Prompt: "p"}, func(string) error { panic("a bug in onChunk") })
	checkKind(t, err, ErrUnavailable)
	if !strings.Contains(err.Error(), "panicked") {
		t.Errorf("err = %v, want it to say it panicked", err)
	}
	select {
	case <-closed:
	case <-time.After(5 * time.Second):
		t.Error("the stream was not closed")
	}
}
