package ai

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"google.golang.org/genai"
)

// These tests run the real SDK against fakeAPI, a stand-in for the Gemini
// REST API. So they check the SDK's names and fields too, without a key or
// the network.

// testKey is the API key of the tests. The fake API checks that it comes in
// a header, and the log test that it never reaches a log.
const testKey = "test-key-SECRET"

// fileName and fileURI are the file that the fake API makes on an upload.
const (
	fileName = "files/abc-123"
	fileURI  = "https://generativelanguage.googleapis.com/v1/files/abc-123"
)

// fakeAPI stands in for the Gemini REST API (version v1) for the calls that
// Gemini makes: the two steps of an upload, a look at a file, a delete and
// generateContent. A test sets what it answers, and reads what it got.
type fakeAPI struct {
	t   *testing.T
	srv *httptest.Server

	mu sync.Mutex
	// What it answers.
	newState    genai.FileState   // the state of an uploaded file; ACTIVE when empty
	laterStates []genai.FileState // the state at each look at the file, in order; then ACTIVE
	stuck       bool              // every look at the file answers PROCESSING
	noExpiry    bool              // the file has no expirationTime
	noFile      bool              // the upload's answer has no file (the SDK then panics)
	createFail  *failure          // the upload's first step fails like this
	deleteFail  *failure          // a delete fails like this

	// answer answers generateContent; nil: okAnswer.
	answer func(w http.ResponseWriter, r *http.Request)
	// stream answers streamGenerateContent; nil: okStream.
	stream func(w http.ResponseWriter, r *http.Request)
	// onGet, if set, runs at each look at the file, before the answer.
	onGet func()

	// What it got.
	created   map[string]any   // the body of the upload's first step
	uploaded  []byte           // the bytes of the file
	gets      int              // how many looks at the file
	deleted   []string         // the path of each delete
	generated []map[string]any // the body of each generateContent
	streamed  []map[string]any // the body of each streamGenerateContent
	keys      []string         // the x-goog-api-key header of each request
	queries   []string         // the URL query of each request
}

// failure is how the fake API fails a request.
type failure struct {
	status int
	body   string
}

func (fl *failure) write(w http.ResponseWriter) {
	w.WriteHeader(fl.status)
	_, _ = io.WriteString(w, fl.body)
}

// apiFailure is an error as the API sends it: JSON with code, status,
// message and details.
func apiFailure(code int, status, message string, details ...map[string]any) *failure {
	b, _ := json.Marshal(map[string]any{"error": map[string]any{
		"code": code, "status": status, "message": message, "details": details,
	}})
	return &failure{status: code, body: string(b)}
}

func newFakeAPI(t *testing.T) *fakeAPI {
	f := &fakeAPI{t: t}
	f.srv = httptest.NewServer(f)
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeAPI) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	f.mu.Lock()
	f.keys = append(f.keys, r.Header.Get("x-goog-api-key"))
	f.queries = append(f.queries, r.URL.RawQuery)
	f.mu.Unlock()

	switch {
	case r.Method == http.MethodPost && r.URL.Path == "/upload/v1/files":
		f.create(w, body)
	case r.Method == http.MethodPost && r.URL.Path == "/upload-session":
		f.receive(w, body)
	case r.Method == http.MethodGet && r.URL.Path == "/v1/"+fileName:
		f.get(w)
	case r.Method == http.MethodDelete && r.URL.Path == "/v1/"+fileName:
		f.delete(w, r)
	case r.Method == http.MethodPost && r.URL.Path == "/v1/models/test-model:generateContent":
		f.generate(w, r, body)
	case r.Method == http.MethodPost && r.URL.Path == "/v1/models/test-model:streamGenerateContent":
		f.streamGenerate(w, r, body)
	default:
		f.t.Errorf("the fake API got an unexpected request: %s %s", r.Method, r.URL.Path)
		http.NotFound(w, r)
	}
}

// create answers the upload's first step with the URL to send the bytes to.
func (f *fakeAPI) create(w http.ResponseWriter, body []byte) {
	f.mu.Lock()
	defer f.mu.Unlock()
	_ = json.Unmarshal(body, &f.created)
	if f.createFail != nil {
		f.createFail.write(w)
		return
	}
	w.Header().Set("X-Goog-Upload-Url", f.srv.URL+"/upload-session")
	writeJSON(w, map[string]any{})
}

// receive takes the file's bytes, in one piece (the SDK sends up to 8 MB at
// once), and answers with the new file.
func (f *fakeAPI) receive(w http.ResponseWriter, body []byte) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.uploaded = append(f.uploaded, body...)
	w.Header().Set("X-Goog-Upload-Status", "final")
	if f.noFile {
		writeJSON(w, map[string]any{})
		return
	}
	state := f.newState
	if state == "" {
		state = genai.FileStateActive
	}
	writeJSON(w, map[string]any{"file": f.file(state)})
}

// get answers a look at the file.
func (f *fakeAPI) get(w http.ResponseWriter) {
	f.mu.Lock()
	f.gets++
	state := genai.FileStateActive
	switch {
	case f.stuck:
		state = genai.FileStateProcessing
	case len(f.laterStates) > 0:
		state, f.laterStates = f.laterStates[0], f.laterStates[1:]
	}
	file, onGet := f.file(state), f.onGet
	f.mu.Unlock()
	if onGet != nil {
		onGet()
	}
	writeJSON(w, file)
}

func (f *fakeAPI) delete(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.deleted = append(f.deleted, r.URL.Path)
	if f.deleteFail != nil {
		f.deleteFail.write(w)
		return
	}
	writeJSON(w, map[string]any{})
}

// generate answers generateContent, with f.answer, or else okAnswer.
func (f *fakeAPI) generate(w http.ResponseWriter, r *http.Request, body []byte) {
	var req map[string]any
	_ = json.Unmarshal(body, &req)
	f.mu.Lock()
	f.generated = append(f.generated, req)
	answer := f.answer
	f.mu.Unlock()
	if answer == nil {
		answer = okAnswer("ANSWER-SECRET", "STOP")
	}
	answer(w, r)
}

// file is the uploaded file in state, as the API sends it.
func (f *fakeAPI) file(state genai.FileState) map[string]any {
	file := map[string]any{
		"name": fileName, "uri": fileURI, "mimeType": "application/pdf", "sizeBytes": "11", "state": string(state),
	}
	if !f.noExpiry {
		file["expirationTime"] = "2026-12-26T10:00:00Z"
	}
	if state == genai.FileStateFailed {
		file["error"] = map[string]any{"code": 3, "message": "the PDF is damaged"}
	}
	return file
}

// okAnswer answers generateContent with text, the finish reason, and the
// tokens it took.
func okAnswer(text, finishReason string) func(http.ResponseWriter, *http.Request) {
	return func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, answerBody(text, finishReason))
	}
}

func answerBody(text, finishReason string) map[string]any {
	return map[string]any{
		"candidates": []any{map[string]any{
			"content":      map[string]any{"role": "model", "parts": []any{map[string]any{"text": text}}},
			"finishReason": finishReason,
		}},
		"usageMetadata": map[string]any{
			"promptTokenCount": 120, "candidatesTokenCount": 30, "thoughtsTokenCount": 5, "totalTokenCount": 155,
		},
	}
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

// newTestGemini returns a Gemini on a new fake API, with short waits, and the
// buffer its logs go to.
func newTestGemini(t *testing.T) (*Gemini, *fakeAPI, *bytes.Buffer) {
	t.Helper()
	api := newFakeAPI(t)
	logs := &bytes.Buffer{}
	logger := slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	// APIVersion is fixed, so a GOOGLE_GENAI_API_VERSION in the shell cannot
	// change the paths the fake API serves.
	g, err := newGemini(context.Background(), testKey, "test-model", logger,
		genai.HTTPOptions{BaseURL: api.srv.URL, APIVersion: "v1"})
	if err != nil {
		t.Fatalf("newGemini: %v", err)
	}
	// Short waits, but room to spare when every package's tests run at once.
	g.pollInterval = 5 * time.Millisecond
	g.pollTimeout = 5 * time.Second
	return g, api, logs
}

// at reads a value deep inside decoded JSON: a string key for an object, an
// int for an array. nil when there is none.
func at(v any, path ...any) any {
	for _, p := range path {
		switch k := p.(type) {
		case string:
			m, _ := v.(map[string]any)
			v = m[k]
		case int:
			a, _ := v.([]any)
			if k >= len(a) {
				return nil
			}
			v = a[k]
		}
	}
	return v
}

func TestUploadWaitsUntilActive(t *testing.T) {
	g, api, _ := newTestGemini(t)
	api.newState = genai.FileStateProcessing
	api.laterStates = []genai.FileState{genai.FileStateProcessing, genai.FileStateActive}

	f, err := g.Upload(context.Background(), strings.NewReader("FILE-SECRET"), "application/pdf", "resource-7")
	if err != nil {
		t.Fatalf("Upload: %v", err)
	}
	want := UploadedFile{Name: fileName, URI: fileURI, MIMEType: "application/pdf"}
	if f.Name != want.Name || f.URI != want.URI || f.MIMEType != want.MIMEType {
		t.Errorf("Upload = %+v, want %+v", f, want)
	}
	if wantExp := time.Date(2026, 12, 26, 10, 0, 0, 0, time.UTC); !f.ExpiresAt.Equal(wantExp) {
		t.Errorf("ExpiresAt = %v, want %v, from the file's expirationTime", f.ExpiresAt, wantExp)
	}
	if f.Ref() != (FileRef{URI: fileURI, MIMEType: "application/pdf"}) {
		t.Errorf("Ref() = %+v", f.Ref())
	}
	if api.gets != 2 {
		t.Errorf("looked at the file %d times, want 2: until it was ACTIVE", api.gets)
	}
	if string(api.uploaded) != "FILE-SECRET" {
		t.Errorf("the API got %q, want the file's bytes", api.uploaded)
	}
	if mime, name := at(api.created, "file", "mimeType"), at(api.created, "file", "displayName"); mime != "application/pdf" || name != "resource-7" {
		t.Errorf("the file was created with mimeType %v and displayName %v", mime, name)
	}
	if len(api.deleted) != 0 {
		t.Errorf("a good file was deleted: %v", api.deleted)
	}
}

func TestUploadWithoutExpiry(t *testing.T) {
	g, api, _ := newTestGemini(t)
	api.noExpiry = true
	f, err := g.Upload(context.Background(), strings.NewReader("x"), "application/pdf", "resource-7")
	if err != nil {
		t.Fatalf("Upload: %v", err)
	}
	if d := time.Until(f.ExpiresAt); d < 47*time.Hour-time.Minute || d > 47*time.Hour {
		t.Errorf("ExpiresAt is %v from now, want 47 hours", d)
	}
}

func TestUploadOfAFileThatFailed(t *testing.T) {
	g, api, _ := newTestGemini(t)
	api.newState = genai.FileStateProcessing
	api.laterStates = []genai.FileState{genai.FileStateFailed}

	_, err := g.Upload(context.Background(), strings.NewReader("x"), "application/pdf", "resource-7")
	// Not one to try again: the file itself is the trouble.
	checkKind(t, err, nil)
	if !strings.Contains(err.Error(), "the PDF is damaged") {
		t.Errorf("err = %v, want Gemini's reason in it", err)
	}
	if len(api.deleted) != 1 {
		t.Errorf("deletes = %v, want the failed file deleted", api.deleted)
	}
}

func TestUploadOfAFileThatStaysProcessing(t *testing.T) {
	g, api, _ := newTestGemini(t)
	api.newState, api.stuck = genai.FileStateProcessing, true
	g.pollTimeout = 200 * time.Millisecond

	start := time.Now()
	_, err := g.Upload(context.Background(), strings.NewReader("x"), "application/pdf", "resource-7")
	checkKind(t, err, ErrUnavailable)
	if d := time.Since(start); d > 3*time.Second {
		t.Errorf("Upload took %v, want about pollTimeout (%v)", d, g.pollTimeout)
	}
	if api.gets < 2 {
		t.Errorf("looked at the file %d times, want it looked at until pollTimeout", api.gets)
	}
	if len(api.deleted) != 1 {
		t.Errorf("deletes = %v, want the file deleted", api.deleted)
	}
}

func TestUploadCancelledWhileWaiting(t *testing.T) {
	g, api, _ := newTestGemini(t)
	api.newState, api.stuck = genai.FileStateProcessing, true
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	// The caller gives up while Upload waits for the file: at its first look.
	api.onGet = cancel

	_, err := g.Upload(ctx, strings.NewReader("x"), "application/pdf", "resource-7")
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	checkKind(t, err, nil)
	if len(api.deleted) != 1 {
		t.Errorf("deletes = %v, want the file deleted even though the caller gave up", api.deleted)
	}
}

// The SDK makes the error of the upload's first step text: the codes still
// come through.
func TestUploadErrors(t *testing.T) {
	tests := []struct {
		name     string
		fail     *failure
		want     error // nil: none of the sentinels
		wantWait time.Duration
	}{
		{"429 with RetryInfo", apiFailure(429, "RESOURCE_EXHAUSTED", "Quota exceeded", retryInfo("17s")), ErrRateLimited, 17 * time.Second},
		{"a key that does not exist", apiFailure(400, "INVALID_ARGUMENT", "API key not valid. Please pass a valid API key.", keyInvalid()), ErrBadAPIKey, 0},
		{"403", apiFailure(403, "PERMISSION_DENIED", "Generative Language API has not been used in project 123 before or it is disabled."), ErrBadAPIKey, 0},
		{"503 in plain text", &failure{status: 503, body: "Service Unavailable"}, ErrUnavailable, 0},
		{"400 for the file", apiFailure(400, "INVALID_ARGUMENT", "Unsupported MIME type: application/x-foo"), nil, 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			g, api, _ := newTestGemini(t)
			api.createFail = tt.fail
			_, err := g.Upload(context.Background(), strings.NewReader("x"), "application/pdf", "resource-7")
			checkKind(t, err, tt.want)
			if wait := RetryAfter(err); wait != tt.wantWait {
				t.Errorf("RetryAfter = %v, want %v", wait, tt.wantWait)
			}
			if len(api.uploaded) != 0 {
				t.Errorf("the bytes were sent after the first step failed")
			}
		})
	}
}

// The SDK takes the "file" of the upload's answer for granted, and panics
// without it. safeCall turns that into an error, and the test goes on.
func TestUploadSurvivesAPanicInTheSDK(t *testing.T) {
	g, api, _ := newTestGemini(t)
	api.noFile = true
	_, err := g.Upload(context.Background(), strings.NewReader("x"), "application/pdf", "resource-7")
	checkKind(t, err, ErrUnavailable)
	if !strings.Contains(err.Error(), "panicked") {
		t.Errorf("err = %v, want it to say the SDK panicked", err)
	}
}

func TestDelete(t *testing.T) {
	tests := []struct {
		name string
		fail *failure
		want error // nil: Delete succeeds
	}{
		{"deleted", nil, nil},
		{"gone already: 404", apiFailure(404, "NOT_FOUND", "Requested entity was not found."), nil},
		{"gone already: 403 may not exist", apiFailure(403, "PERMISSION_DENIED", "You do not have permission to access the File abc-123 or it may not exist."), nil},
		{"a bad key", apiFailure(403, "PERMISSION_DENIED", "Your API key was reported as leaked. Please use another API key."), ErrBadAPIKey},
		{"the server failed", apiFailure(500, "INTERNAL", "An internal error has occurred."), ErrUnavailable},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			g, api, _ := newTestGemini(t)
			api.deleteFail = tt.fail
			err := g.Delete(context.Background(), fileName)
			if tt.want == nil {
				if err != nil {
					t.Errorf("Delete = %v, want nil", err)
				}
			} else {
				checkKind(t, err, tt.want)
			}
			if !reflect.DeepEqual(api.deleted, []string{"/v1/" + fileName}) {
				t.Errorf("deletes = %v", api.deleted)
			}
		})
	}
}

func TestGenerateText(t *testing.T) {
	g, api, _ := newTestGemini(t)
	temp := float32(0.25)
	text, err := g.GenerateText(context.Background(), Request{
		System:          "SYSTEM-SECRET",
		Prompt:          "PROMPT-SECRET",
		FileURIs:        []FileRef{{URI: fileURI, MIMEType: "application/pdf"}},
		Temperature:     &temp,
		MaxOutputTokens: 4000,
	})
	if err != nil || text != "ANSWER-SECRET" {
		t.Fatalf("GenerateText = %q, %v; want the answer", text, err)
	}
	if len(api.generated) != 1 {
		t.Fatalf("%d requests, want 1", len(api.generated))
	}
	body := api.generated[0]
	// One turn of the user: the file first, then the question.
	checks := []struct {
		path []any
		want any
	}{
		{[]any{"contents", 0, "role"}, "user"},
		{[]any{"contents", 0, "parts", 0, "fileData", "fileUri"}, fileURI},
		{[]any{"contents", 0, "parts", 0, "fileData", "mimeType"}, "application/pdf"},
		{[]any{"contents", 0, "parts", 1, "text"}, "PROMPT-SECRET"},
		{[]any{"systemInstruction", "parts", 0, "text"}, "SYSTEM-SECRET"},
		{[]any{"generationConfig", "temperature"}, 0.25},
		{[]any{"generationConfig", "maxOutputTokens"}, float64(4000)},
		{[]any{"generationConfig", "responseMimeType"}, nil},
	}
	for _, c := range checks {
		if got := at(body, c.path...); got != c.want {
			t.Errorf("request %v = %v, want %v", c.path, got, c.want)
		}
	}
}

// Request's zero values are left out of the request: MaxOutputTokens 0 is the
// model's own limit, not an answer of 0 tokens.
func TestGenerateTextLeavesOutZeroValues(t *testing.T) {
	g, api, _ := newTestGemini(t)
	if _, err := g.GenerateText(context.Background(), Request{Prompt: "PROMPT-SECRET"}); err != nil {
		t.Fatalf("GenerateText: %v", err)
	}
	body := api.generated[0]
	for _, path := range [][]any{
		{"systemInstruction"},
		{"generationConfig", "temperature"},
		{"generationConfig", "maxOutputTokens"},
		{"contents", 0, "parts", 1},
	} {
		if got := at(body, path...); got != nil {
			t.Errorf("request %v = %v, want it left out", path, got)
		}
	}
}

func TestGenerateTextThatWasCut(t *testing.T) {
	for _, reason := range []string{"MAX_TOKENS", "RECITATION", "SAFETY"} {
		t.Run(reason, func(t *testing.T) {
			g, api, _ := newTestGemini(t)
			api.answer = okAnswer("<p>The first part", reason)
			text, err := g.GenerateText(context.Background(), Request{Prompt: "p"})
			checkKind(t, err, ErrTruncated)
			if text != "<p>The first part" {
				t.Errorf("text = %q, want the part that was written", text)
			}
		})
	}
}

// AutomaticContinuation is off: an answer that the server cut comes back cut,
// after one request, instead of the SDK sending more of them by itself.
func TestGenerateTextSendsOneRequest(t *testing.T) {
	g, api, _ := newTestGemini(t)
	answers := 0
	api.answer = func(w http.ResponseWriter, _ *http.Request) {
		// A second request would get the rest; there must be none.
		if answers++; answers > 1 {
			writeJSON(w, answerBody(" and the rest</p>", "STOP"))
			return
		}
		body := answerBody("<p>The first part", "CONTINUATION")
		at(body, "candidates", 0).(map[string]any)["continuationToken"] = base64.StdEncoding.EncodeToString([]byte("token"))
		writeJSON(w, body)
	}
	text, err := g.GenerateText(context.Background(), Request{Prompt: "p"})
	checkKind(t, err, ErrTruncated)
	if text != "<p>The first part" {
		t.Errorf("text = %q", text)
	}
	if len(api.generated) != 1 {
		t.Errorf("%d requests, want 1", len(api.generated))
	}
}

func TestGenerateTextWithNothingToUse(t *testing.T) {
	tests := []struct {
		name string
		body map[string]any
		why  string // what the error must say
	}{
		{"no candidates", map[string]any{"candidates": []any{}}, "the answer is empty"},
		{"a blocked question", map[string]any{"promptFeedback": map[string]any{"blockReason": "SAFETY"}}, "the question was blocked (SAFETY)"},
		{"an empty answer", map[string]any{"candidates": []any{map[string]any{
			"content": map[string]any{"role": "model", "parts": []any{}}, "finishReason": "SAFETY",
		}}}, `the answer is empty (finish reason "SAFETY")`},
		{"only spaces", answerBody("  \n ", "STOP"), "the answer is empty"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			g, api, _ := newTestGemini(t)
			api.answer = func(w http.ResponseWriter, _ *http.Request) { writeJSON(w, tt.body) }
			text, err := g.GenerateText(context.Background(), Request{Prompt: "p"})
			checkKind(t, err, ErrInvalidOutput)
			if !strings.Contains(err.Error(), tt.why) {
				t.Errorf("err = %v, want it to say %q", err, tt.why)
			}
			if text != "" {
				t.Errorf("text = %q, want none", text)
			}
		})
	}
}

func TestGenerateErrors(t *testing.T) {
	tests := []struct {
		name     string
		fail     *failure
		want     error // nil: none of the sentinels
		wantWait time.Duration
	}{
		{"a model that does not exist", apiFailure(404, "NOT_FOUND", "models/test-model is not found for API version v1"), ErrBadModel, 0},
		{"429 with RetryInfo", apiFailure(429, "RESOURCE_EXHAUSTED", "Quota exceeded", retryInfo("30s")), ErrRateLimited, 30 * time.Second},
		{"401", apiFailure(401, "UNAUTHENTICATED", "Request had invalid authentication credentials."), ErrBadAPIKey, 0},
		{"a key that does not exist", apiFailure(400, "INVALID_ARGUMENT", "API key not valid. Please pass a valid API key.", keyInvalid()), ErrBadAPIKey, 0},
		{"overloaded", apiFailure(503, "UNAVAILABLE", "The model is overloaded. Please try again later."), ErrUnavailable, 0},
		{"a request that Gemini refuses", apiFailure(400, "INVALID_ARGUMENT", "Request contains an invalid argument."), nil, 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			g, api, _ := newTestGemini(t)
			fail := tt.fail
			api.answer = func(w http.ResponseWriter, _ *http.Request) { fail.write(w) }
			_, err := g.GenerateText(context.Background(), Request{Prompt: "p"})
			checkKind(t, err, tt.want)
			if wait := RetryAfter(err); wait != tt.wantWait {
				t.Errorf("RetryAfter = %v, want %v", wait, tt.wantWait)
			}
			// GenerateJSON maps its errors the same way.
			var out map[string]any
			err = g.GenerateJSON(context.Background(), Request{Prompt: "p"}, &Schema{Type: TypeString}, &out)
			checkKind(t, err, tt.want)
		})
	}
}

func TestGenerateTimeout(t *testing.T) {
	g, api, _ := newTestGemini(t)
	g.generateTimeout = 50 * time.Millisecond
	api.answer = func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done(): // the client gave up
		case <-time.After(5 * time.Second):
		}
	}
	start := time.Now()
	_, err := g.GenerateText(context.Background(), Request{Prompt: "p"})
	checkKind(t, err, ErrUnavailable)
	if d := time.Since(start); d > 2*time.Second {
		t.Errorf("GenerateText took %v, want about the timeout", d)
	}
}

// question is the JSON the next tests ask for.
type question struct {
	Question string   `json:"question"`
	Options  []string `json:"options"`
}

var questionsSchema = &Schema{Type: TypeArray, Items: &Schema{Type: TypeObject, Fields: []Field{
	{Name: "question", Schema: &Schema{Type: TypeString}},
	{Name: "options", Schema: &Schema{Type: TypeArray, Items: &Schema{Type: TypeString}}},
}}}

func TestGenerateJSON(t *testing.T) {
	g, api, _ := newTestGemini(t)
	api.answer = okAnswer(`[{"question": "2 + 2?", "options": ["3", "4"]}]`, "STOP")
	var out []question
	if err := g.GenerateJSON(context.Background(), Request{Prompt: "PROMPT-SECRET"}, questionsSchema, &out); err != nil {
		t.Fatalf("GenerateJSON: %v", err)
	}
	if want := []question{{Question: "2 + 2?", Options: []string{"3", "4"}}}; !reflect.DeepEqual(out, want) {
		t.Errorf("out = %+v, want %+v", out, want)
	}
	cfg := at(api.generated[0], "generationConfig")
	if got := at(cfg, "responseMimeType"); got != "application/json" {
		t.Errorf("responseMimeType = %v", got)
	}
	if got := at(cfg, "responseSchema", "type"); got != "ARRAY" {
		t.Errorf("responseSchema.type = %v", got)
	}
	if got := at(cfg, "responseSchema", "items", "propertyOrdering"); !reflect.DeepEqual(got, []any{"question", "options"}) {
		t.Errorf("propertyOrdering = %v, want the order of the fields", got)
	}
	if got := at(cfg, "responseSchema", "items", "required"); !reflect.DeepEqual(got, []any{"question", "options"}) {
		t.Errorf("required = %v", got)
	}
}

func TestGenerateJSONThatCannotBeUsed(t *testing.T) {
	tests := []struct {
		name, text, reason string
	}{
		{"not JSON", "Sure! Here are your questions:", "STOP"},
		{"the wrong JSON", `{"question": 1}`, "STOP"},
		{"cut", `[{"question": "2 + 2?", "opt`, "MAX_TOKENS"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			g, api, _ := newTestGemini(t)
			api.answer = okAnswer(tt.text, tt.reason)
			var out []question
			err := g.GenerateJSON(context.Background(), Request{Prompt: "p"}, questionsSchema, &out)
			if !errors.Is(err, ErrInvalidOutput) {
				t.Errorf("err = %v, want ErrInvalidOutput", err)
			}
		})
	}
}

// The error of an answer that is not the JSON asked for says what is wrong,
// and where, but holds nothing the model wrote, for it goes into the logs.
// errors.As still finds encoding/json's own error.
func TestGenerateJSONErrorHoldsNoAnswer(t *testing.T) {
	type small struct {
		N int8 `json:"n"`
	}
	tests := []struct {
		name, text, secret, want string
		out                      any // a pointer to unmarshal into; nil: a *[]question
	}{
		{"not JSON", "Zebra! Here are your questions:", "Z", "not valid JSON at byte 1", nil},
		{"a number where a text is wanted", `[{"question": 4242, "options": ["3", "4"]}]`, "4242",
			"a JSON number at 0.question, where string is wanted", nil},
		// encoding/json quotes a number that does not fit its field.
		{"a number too big for its field", `[{"n": 4242}]`, "4242", "a JSON number at 0.n, where int8 is wanted", &[]small{}},
		{"an object where a list is wanted", `{"question": "2 + 2?"}`, "2 + 2",
			"a JSON object at the top, where []ai.question is wanted", nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			g, api, _ := newTestGemini(t)
			api.answer = okAnswer(tt.text, "STOP")
			var out any = &[]question{}
			if tt.out != nil {
				out = tt.out
			}
			err := g.GenerateJSON(context.Background(), Request{Prompt: "p"}, questionsSchema, out)
			if !errors.Is(err, ErrInvalidOutput) || !strings.HasSuffix(err.Error(), ": "+tt.want) {
				t.Errorf("err = %v, want ErrInvalidOutput that ends with %q", err, tt.want)
			}
			if err != nil && strings.Contains(err.Error(), tt.secret) {
				t.Errorf("err = %v, which holds %q of the model's answer", err, tt.secret)
			}
			var syntax *json.SyntaxError
			var wrongType *json.UnmarshalTypeError
			if !errors.As(err, &syntax) && !errors.As(err, &wrongType) {
				t.Errorf("err = %v, which lost encoding/json's error", err)
			}
		})
	}
}

// Our own mistakes are found before a request is spent on them.
func TestGenerateJSONChecksBeforeSending(t *testing.T) {
	g, api, _ := newTestGemini(t)
	ctx := context.Background()
	var out []question
	var nilOut *[]question
	tests := []struct {
		name   string
		req    Request
		schema *Schema
		out    any
	}{
		{"a bad schema", Request{Prompt: "p"}, &Schema{Type: TypeObject}, &out},
		{"no schema", Request{Prompt: "p"}, nil, &out},
		{"out is not a pointer", Request{Prompt: "p"}, questionsSchema, out},
		{"out is a nil pointer", Request{Prompt: "p"}, questionsSchema, nilOut},
		{"no prompt", Request{}, questionsSchema, &out},
	}
	for _, tt := range tests {
		if err := g.GenerateJSON(ctx, tt.req, tt.schema, tt.out); err == nil {
			t.Errorf("%s: err = nil, want an error", tt.name)
		}
	}
	if _, err := g.GenerateText(ctx, Request{Prompt: " "}); err == nil {
		t.Error("GenerateText without a prompt: err = nil, want an error")
	}
	if len(api.generated) != 0 {
		t.Errorf("%d requests were sent, want none", len(api.generated))
	}
}

func TestNetworkErrors(t *testing.T) {
	g, api, _ := newTestGemini(t)
	api.srv.Close() // nothing answers any more

	_, err := g.Upload(context.Background(), strings.NewReader("x"), "application/pdf", "resource-7")
	checkKind(t, err, ErrUnavailable)
	_, err = g.GenerateText(context.Background(), Request{Prompt: "p"})
	checkKind(t, err, ErrUnavailable)
	err = g.Delete(context.Background(), fileName)
	checkKind(t, err, ErrUnavailable)
}

func TestNotConfigured(t *testing.T) {
	var logs bytes.Buffer
	g, err := NewGemini(context.Background(), "", "test-model", slog.New(slog.NewTextHandler(&logs, nil)))
	if err != nil {
		t.Fatalf("NewGemini: %v", err)
	}
	if g.Configured() {
		t.Error("Configured() = true without a key")
	}
	if g.Model() != "test-model" {
		t.Errorf("Model() = %q", g.Model())
	}
	ctx := context.Background()
	_, err = g.Upload(ctx, strings.NewReader("x"), "application/pdf", "resource-7")
	checkKind(t, err, ErrNotConfigured)
	checkKind(t, g.Delete(ctx, fileName), ErrNotConfigured)
	_, err = g.GenerateText(ctx, Request{Prompt: "p"})
	checkKind(t, err, ErrNotConfigured)
	var out []question
	checkKind(t, g.GenerateJSON(ctx, Request{Prompt: "p"}, questionsSchema, &out), ErrNotConfigured)
	// main says once, at startup, that the key is missing: not every call.
	if logs.Len() != 0 {
		t.Errorf("the calls logged %q, want nothing", logs.String())
	}
}

// The key goes in a header, never in a URL, where proxies and logs keep it.
func TestTheKeyGoesInAHeader(t *testing.T) {
	g, api, _ := newTestGemini(t)
	ctx := context.Background()
	if _, err := g.Upload(ctx, strings.NewReader("x"), "application/pdf", "resource-7"); err != nil {
		t.Fatal(err)
	}
	if _, err := g.GenerateText(ctx, Request{Prompt: "p"}); err != nil {
		t.Fatal(err)
	}
	if err := g.Delete(ctx, fileName); err != nil {
		t.Fatal(err)
	}
	if len(api.keys) < 4 {
		t.Fatalf("%d requests, want at least 4", len(api.keys))
	}
	for i := range api.keys {
		if api.keys[i] != testKey {
			t.Errorf("request %d had the key header %q", i, api.keys[i])
		}
		if strings.Contains(api.queries[i], testKey) {
			t.Errorf("request %d has the key in its URL", i)
		}
	}
}

// The logs say what was done, how long it took, the tokens and how it
// failed, but never the key, a prompt, a file or an answer.
func TestLogsHoldNoSecrets(t *testing.T) {
	g, api, logs := newTestGemini(t)
	ctx := context.Background()
	req := Request{System: "SYSTEM-SECRET", Prompt: "PROMPT-SECRET", FileURIs: []FileRef{{URI: fileURI, MIMEType: "application/pdf"}}}

	if _, err := g.Upload(ctx, strings.NewReader("FILE-SECRET"), "application/pdf", "resource-7"); err != nil {
		t.Fatal(err)
	}
	if _, err := g.GenerateText(ctx, req); err != nil {
		t.Fatal(err)
	}
	api.answer = okAnswer(`["ANSWER-SECRET"]`, "STOP")
	var out []string
	if err := g.GenerateJSON(ctx, req, &Schema{Type: TypeArray, Items: &Schema{Type: TypeString}}, &out); err != nil {
		t.Fatal(err)
	}
	api.answer = okAnswer("ANSWER-SECRET is not JSON", "STOP")
	_ = g.GenerateJSON(ctx, req, &Schema{Type: TypeString}, &out)
	api.answer = func(w http.ResponseWriter, _ *http.Request) {
		apiFailure(401, "UNAUTHENTICATED", "Request had invalid authentication credentials.").write(w)
	}
	_, _ = g.GenerateText(ctx, req)
	if err := g.Delete(ctx, fileName); err != nil {
		t.Fatal(err)
	}

	text := logs.String()
	for _, secret := range []string{testKey, "SYSTEM-SECRET", "PROMPT-SECRET", "FILE-SECRET", "ANSWER-SECRET"} {
		if strings.Contains(text, secret) {
			t.Errorf("the logs hold %q:\n%s", secret, text)
		}
	}
	for _, want := range []string{
		"op=upload", "op=generate_text", "op=generate_json", "op=delete", "model=test-model",
		"input_tokens=120", "output_tokens=30", "thinking_tokens=5", "duration=",
		"error_class=invalid_output", "level=ERROR", "error_class=bad_api_key", "http_status=401",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("the logs lack %q:\n%s", want, text)
		}
	}
}

func TestSafeCall(t *testing.T) {
	n, err := safeCall(func() (int, error) { return 7, nil })
	if n != 7 || err != nil {
		t.Errorf("safeCall = %d, %v; want 7, nil", n, err)
	}
	n, err = safeCall(func() (int, error) { panic("boom") })
	if n != 0 {
		t.Errorf("safeCall after a panic = %d, want 0", n)
	}
	checkKind(t, err, ErrUnavailable)
}
