package ai

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"iter"
	"log/slog"
	"reflect"
	"strings"
	"time"

	"google.golang.org/genai"
)

// How long Gemini's calls may take. Each call gets its own timeout, so one
// request that hangs cannot hold a worker for ever.
const (
	uploadTimeout   = 60 * time.Second // sending one file
	pollInterval    = 2 * time.Second  // between two looks at a new file's state
	pollTimeout     = 60 * time.Second // the longest wait until a new file is ACTIVE
	requestTimeout  = 15 * time.Second // one look at a file, or one delete
	generateTimeout = 90 * time.Second // one answer
	// expiresFallback is when a file is taken to expire if Gemini gives no
	// time. Gemini keeps files 48 hours; an hour less is on the safe side.
	expiresFallback = 47 * time.Hour
)

// Gemini is the FileStore and the Generator on Google's Gemini API, through
// the genai SDK. main makes one at startup, for the whole app: the SDK's
// client may be used by many goroutines at once.
type Gemini struct {
	client *genai.Client // nil without an API key: then every call is ErrNotConfigured
	model  string
	logger *slog.Logger

	// The timeouts above. Tests make them shorter.
	uploadTimeout   time.Duration
	pollInterval    time.Duration
	pollTimeout     time.Duration
	requestTimeout  time.Duration
	generateTimeout time.Duration
}

// Gemini is a FileStore and a Generator: these lines stop compiling if it
// ever is not.
var (
	_ FileStore = (*Gemini)(nil)
	_ Generator = (*Gemini)(nil)
)

// NewGemini returns the Gemini that asks model with apiKey. An empty apiKey
// is allowed, for development: the Gemini then sends nothing, every call is
// ErrNotConfigured, and Configured reports false.
func NewGemini(ctx context.Context, apiKey, model string, logger *slog.Logger) (*Gemini, error) {
	return newGemini(ctx, apiKey, model, logger, genai.HTTPOptions{})
}

// newGemini is NewGemini with the SDK's HTTP options: tests point BaseURL to
// a fake API.
func newGemini(ctx context.Context, apiKey, model string, logger *slog.Logger, opts genai.HTTPOptions) (*Gemini, error) {
	g := &Gemini{
		model:           model,
		logger:          logger,
		uploadTimeout:   uploadTimeout,
		pollInterval:    pollInterval,
		pollTimeout:     pollTimeout,
		requestTimeout:  requestTimeout,
		generateTimeout: generateTimeout,
	}
	if apiKey == "" {
		return g, nil
	}
	// Backend is set, so an environment variable (GOOGLE_GENAI_USE_VERTEXAI)
	// cannot switch the client to Vertex AI. The key is set too, so the SDK
	// does not read one from the environment.
	client, err := genai.NewClient(ctx, &genai.ClientConfig{
		APIKey:      apiKey,
		Backend:     genai.BackendGeminiAPI,
		HTTPOptions: opts,
	})
	if err != nil {
		return nil, fmt.Errorf("ai: create the Gemini client: %w", err)
	}
	g.client = client
	return g, nil
}

// Configured reports whether g has an API key, so that its calls go out.
func (g *Gemini) Configured() bool {
	return g.client != nil
}

// Model is the model that g asks.
func (g *Gemini) Model() string {
	return g.model
}

// Upload sends the file and returns it once Gemini can read it. A new file
// is PROCESSING at first, so Upload looks at its state every pollInterval,
// for at most pollTimeout. A file that FAILED, or is still not ACTIVE then,
// is deleted again (it would only take room until it expires), and Upload
// fails.
func (g *Gemini) Upload(ctx context.Context, r io.Reader, mimeType, displayName string) (UploadedFile, error) {
	if g.client == nil {
		return UploadedFile{}, ErrNotConfigured
	}
	start := time.Now()
	f, err := g.sendFile(ctx, r, mimeType, displayName)
	if err == nil {
		f, err = g.waitActive(ctx, f)
	}
	args := []any{"op", "upload", "mime_type", mimeType}
	if err != nil {
		g.logFailure(ctx, start, args, err)
		return UploadedFile{}, err
	}
	args = append(args, "file", f.Name)
	if f.SizeBytes != nil {
		args = append(args, "size_bytes", *f.SizeBytes)
	}
	g.logDone(ctx, start, args)

	expires := f.ExpirationTime
	if expires.IsZero() {
		expires = time.Now().Add(expiresFallback)
	}
	return UploadedFile{Name: f.Name, URI: f.URI, MIMEType: mimeType, ExpiresAt: expires}, nil
}

// sendFile sends the file's bytes, in at most uploadTimeout.
func (g *Gemini) sendFile(ctx context.Context, r io.Reader, mimeType, displayName string) (*genai.File, error) {
	ctx, cancel := context.WithTimeout(ctx, g.uploadTimeout)
	defer cancel()
	f, err := safeCall(func() (*genai.File, error) {
		return g.client.Files.Upload(ctx, r, &genai.UploadFileConfig{MIMEType: mimeType, DisplayName: displayName})
	})
	if err != nil {
		return nil, mapError(ctx, err, nil)
	}
	if f == nil || f.Name == "" {
		return nil, &apiError{kind: ErrUnavailable, err: errors.New("the upload answered without a file")}
	}
	return f, nil
}

// waitActive waits until the new file f is ACTIVE, and returns it then.
func (g *Gemini) waitActive(ctx context.Context, f *genai.File) (*genai.File, error) {
	deadline := time.Now().Add(g.pollTimeout)
	for {
		switch f.State {
		case genai.FileStateActive:
			return f, nil
		case genai.FileStateFailed:
			g.cleanUp(ctx, f.Name)
			return nil, fmt.Errorf("ai: Gemini could not process the file: %s", failedReason(f))
		}
		// PROCESSING, or no state yet: look again soon, while there is time.
		if time.Now().Add(g.pollInterval).After(deadline) {
			g.cleanUp(ctx, f.Name)
			return nil, &apiError{kind: ErrUnavailable, err: fmt.Errorf("the file was not ACTIVE after %s (state %q)", g.pollTimeout, f.State)}
		}
		select {
		case <-ctx.Done():
			g.cleanUp(ctx, f.Name)
			return nil, mapError(ctx, ctx.Err(), nil)
		case <-time.After(g.pollInterval):
		}
		next, err := g.getFile(ctx, f.Name)
		if err != nil {
			g.cleanUp(ctx, f.Name)
			return nil, err
		}
		f = next
	}
}

// failedReason is why Gemini could not process a file, as it says.
func failedReason(f *genai.File) string {
	if f.Error != nil && f.Error.Message != "" {
		return f.Error.Message
	}
	return "its state is FAILED"
}

// getFile asks for the file called name, in at most requestTimeout.
func (g *Gemini) getFile(ctx context.Context, name string) (*genai.File, error) {
	ctx, cancel := context.WithTimeout(ctx, g.requestTimeout)
	defer cancel()
	f, err := safeCall(func() (*genai.File, error) {
		return g.client.Files.Get(ctx, name, nil)
	})
	if err != nil {
		return nil, mapError(ctx, err, errFileGone)
	}
	if f == nil {
		return nil, &apiError{kind: ErrUnavailable, err: errors.New("the look at the file answered without a file")}
	}
	return f, nil
}

// cleanUp deletes a new file that cannot be used, as well as it can. A
// cancelled ctx does not stop it. If it fails, nothing is lost: the file
// expires within 48 hours.
func (g *Gemini) cleanUp(ctx context.Context, name string) {
	if err := g.deleteFile(context.WithoutCancel(ctx), name); err != nil && !errors.Is(err, errFileGone) {
		g.logger.WarnContext(ctx, "gemini: a file that cannot be used was not deleted; it expires within 48 hours",
			"file", name, "error_class", ErrorClass(err))
	}
}

// Delete deletes the file called name. A file that is already gone is not
// an error.
func (g *Gemini) Delete(ctx context.Context, name string) error {
	if g.client == nil {
		return ErrNotConfigured
	}
	start := time.Now()
	err := g.deleteFile(ctx, name)
	if errors.Is(err, errFileGone) {
		err = nil
	}
	args := []any{"op", "delete", "file", name}
	if err != nil {
		g.logFailure(ctx, start, args, err)
		return err
	}
	g.logDone(ctx, start, args)
	return nil
}

// deleteFile deletes the file called name, in at most requestTimeout.
func (g *Gemini) deleteFile(ctx context.Context, name string) error {
	ctx, cancel := context.WithTimeout(ctx, g.requestTimeout)
	defer cancel()
	_, err := safeCall(func() (*genai.DeleteFileResponse, error) {
		return g.client.Files.Delete(ctx, name, nil)
	})
	return mapError(ctx, err, errFileGone)
}

// GenerateText asks the model req, and returns its answer as text.
func (g *Gemini) GenerateText(ctx context.Context, req Request) (string, error) {
	if g.client == nil {
		return "", ErrNotConfigured
	}
	start := time.Now()
	resp, err := g.generate(ctx, req, nil)
	var text string
	if err == nil {
		text, err = answerText(resp)
	}
	g.logGenerate(ctx, start, "generate_text", resp, err)
	if err != nil && !errors.Is(err, ErrTruncated) {
		return "", err
	}
	return text, err
}

// GenerateJSON asks the model req, for JSON that fits schema, and
// unmarshals the answer into out.
func (g *Gemini) GenerateJSON(ctx context.Context, req Request, schema *Schema, out any) error {
	if g.client == nil {
		return ErrNotConfigured
	}
	// Our own mistakes, found before a request is spent on them.
	if err := schema.Check(); err != nil {
		return err
	}
	if v := reflect.ValueOf(out); v.Kind() != reflect.Pointer || v.IsNil() {
		return fmt.Errorf("ai: GenerateJSON needs a pointer to unmarshal into, got %T", out)
	}
	start := time.Now()
	resp, err := g.generate(ctx, req, schema)
	if err == nil {
		err = decodeJSON(resp, out)
	}
	g.logGenerate(ctx, start, "generate_json", resp, err)
	return err
}

// generate sends req to the model, in at most generateTimeout. With a
// schema, the answer must be JSON that fits it.
func (g *Gemini) generate(ctx context.Context, req Request, schema *Schema) (*genai.GenerateContentResponse, error) {
	contents, config, err := build(req, schema)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, g.generateTimeout)
	defer cancel()
	resp, err := safeCall(func() (*genai.GenerateContentResponse, error) {
		return g.client.Models.GenerateContent(ctx, g.model, contents, config)
	})
	if err != nil {
		return nil, mapError(ctx, err, ErrBadModel)
	}
	if resp == nil {
		return nil, &apiError{kind: ErrUnavailable, err: errors.New("the model answered with nothing")}
	}
	addUsage(req.Usage, resp.UsageMetadata)
	return resp, nil
}

// build turns req into what the SDK sends: a content for each turn of the
// History, then one user turn with the files and the question, and the
// config. With a schema, the answer must be JSON that fits it.
func build(req Request, schema *Schema) ([]*genai.Content, *genai.GenerateContentConfig, error) {
	if strings.TrimSpace(req.Prompt) == "" {
		return nil, nil, errors.New("ai: the request has no prompt")
	}
	contents := make([]*genai.Content, 0, len(req.History)+1)
	for i, turn := range req.History {
		if turn.Role != RoleUser && turn.Role != RoleModel {
			return nil, nil, fmt.Errorf("ai: turn %d of the history has the role %q, not %s or %s", i, turn.Role, RoleUser, RoleModel)
		}
		if strings.TrimSpace(turn.Text) == "" {
			return nil, nil, fmt.Errorf("ai: turn %d of the history has no text", i)
		}
		contents = append(contents, genai.NewContentFromText(turn.Text, genai.Role(turn.Role)))
	}
	// The files come first, then the question: the order Google's examples use.
	parts := make([]*genai.Part, 0, len(req.FileURIs)+1)
	for _, f := range req.FileURIs {
		parts = append(parts, genai.NewPartFromURI(f.URI, f.MIMEType))
	}
	parts = append(parts, genai.NewPartFromText(req.Prompt))
	contents = append(contents, genai.NewContentFromParts(parts, genai.RoleUser))

	config := &genai.GenerateContentConfig{
		Temperature:     req.Temperature,
		MaxOutputTokens: req.MaxOutputTokens,
		// Without this, the SDK sends more requests by itself to finish an
		// answer that the server cut, and each one counts against the free
		// tier's limits: in a stream too. Here one call is one request.
		AutomaticContinuation: genai.Ptr(false),
	}
	if req.System != "" {
		config.SystemInstruction = genai.NewContentFromText(req.System, genai.RoleUser)
	}
	if schema != nil {
		config.ResponseMIMEType = "application/json"
		config.ResponseSchema = toGenaiSchema(schema)
	}
	return contents, config, nil
}

// StreamText asks the model req, as GenerateText does, and streams its
// answer to onChunk (see Generator). The whole stream has generateTimeout.
func (g *Gemini) StreamText(ctx context.Context, req Request, onChunk func(chunk string) error) (StreamResult, error) {
	if g.client == nil {
		return StreamResult{}, ErrNotConfigured
	}
	contents, config, err := build(req, nil)
	if err != nil {
		return StreamResult{}, err
	}
	start := time.Now()
	ctx, cancel := context.WithTimeout(ctx, g.generateTimeout)
	defer cancel()
	var s streamed
	err = s.read(ctx, g.client.Models.GenerateContentStream(ctx, g.model, contents, config), onChunk)
	addUsage(req.Usage, s.usage)
	switch {
	case s.stop != nil:
		err = s.stop
	case err == nil:
		err = s.outcome()
	}
	g.logStream(ctx, start, &s, err)
	return s.result(), err
}

// streamed is what a stream has brought: the text, how many chunks held
// some, the last token counts (each chunk carries the totals so far), why
// the model stopped, whether the question was blocked, and the error with
// which onChunk stopped the stream.
type streamed struct {
	text    strings.Builder
	chunks  int
	usage   *genai.GenerateContentResponseUsageMetadata
	reason  genai.FinishReason
	blocked genai.BlockedReason
	stop    error
}

// read reads the chunks until the stream ends, and calls onChunk with the
// text of each. It returns the stream's error, mapped; an error of onChunk
// ends it too, and goes to s.stop. Leaving the loop early closes the
// stream: the SDK's iterator closes the answer's body when it returns. A
// panic, in the SDK or in onChunk, comes back as ErrUnavailable, as in
// safeCall.
func (s *streamed) read(ctx context.Context, chunks iter.Seq2[*genai.GenerateContentResponse, error], onChunk func(string) error) (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = &apiError{kind: ErrUnavailable, err: fmt.Errorf("the stream panicked, in the Gemini SDK or in onChunk: %v", r)}
		}
	}()
	for resp, cerr := range chunks {
		if cerr != nil {
			return mapError(ctx, cerr, ErrBadModel)
		}
		if resp == nil {
			continue
		}
		if resp.UsageMetadata != nil {
			s.usage = resp.UsageMetadata
		}
		if fb := resp.PromptFeedback; fb != nil && fb.BlockReason != "" {
			s.blocked = fb.BlockReason
			return nil
		}
		if len(resp.Candidates) > 0 && resp.Candidates[0] != nil && resp.Candidates[0].FinishReason != "" {
			s.reason = resp.Candidates[0].FinishReason
		}
		chunk := resp.Text()
		if chunk == "" {
			continue
		}
		s.text.WriteString(chunk)
		s.chunks++
		if err := onChunk(chunk); err != nil {
			s.stop = err
			return nil
		}
	}
	return nil
}

// outcome is how a stream that read to its end went: nil for an answer the
// model finished; ErrTruncated for one that reached MaxOutputTokens;
// ErrInvalidOutput for a blocked question, an empty answer, or an answer
// that the model stopped for any other reason (SAFETY, RECITATION, …). By
// then the caller may have shown some of it: it still must not count as
// an answer.
func (s *streamed) outcome() error {
	if s.blocked != "" {
		return fmt.Errorf("%w: the question was blocked (%s)", ErrInvalidOutput, s.blocked)
	}
	if strings.TrimSpace(s.text.String()) == "" {
		return fmt.Errorf("%w: the answer is empty (finish reason %q)", ErrInvalidOutput, s.reason)
	}
	switch s.reason {
	case genai.FinishReasonStop, genai.FinishReasonUnspecified, "":
		return nil
	case genai.FinishReasonMaxTokens:
		return fmt.Errorf("%w (finish reason %s)", ErrTruncated, s.reason)
	}
	return fmt.Errorf("%w: the model stopped the answer (finish reason %s)", ErrInvalidOutput, s.reason)
}

// result is the StreamResult of what came.
func (s *streamed) result() StreamResult {
	res := StreamResult{Text: s.text.String(), FinishReason: string(s.reason)}
	if s.usage != nil {
		res.InputTokens, res.OutputTokens = s.usage.PromptTokenCount, s.usage.CandidatesTokenCount
	}
	return res
}

// addUsage adds the tokens of an answer to u, when the caller asked for them.
func addUsage(u *Usage, m *genai.GenerateContentResponseUsageMetadata) {
	if u == nil || m == nil {
		return
	}
	u.InputTokens += int(m.PromptTokenCount)
	u.OutputTokens += int(m.CandidatesTokenCount)
	u.ThinkingTokens += int(m.ThoughtsTokenCount)
}

// answerText takes the text out of the answer. A blocked question, or no
// text at all, is ErrInvalidOutput. Text that stopped before its end comes
// with ErrTruncated: the model reached the output limit (MAX_TOKENS), or
// stopped for safety, copyright (RECITATION) or another reason.
func answerText(resp *genai.GenerateContentResponse) (string, error) {
	if fb := resp.PromptFeedback; fb != nil && fb.BlockReason != "" {
		return "", fmt.Errorf("%w: the question was blocked (%s)", ErrInvalidOutput, fb.BlockReason)
	}
	var reason genai.FinishReason
	if len(resp.Candidates) > 0 && resp.Candidates[0] != nil {
		reason = resp.Candidates[0].FinishReason
	}
	text := resp.Text()
	if strings.TrimSpace(text) == "" {
		return "", fmt.Errorf("%w: the answer is empty (finish reason %q)", ErrInvalidOutput, reason)
	}
	switch reason {
	case genai.FinishReasonStop, genai.FinishReasonUnspecified, "":
		return text, nil
	}
	return text, fmt.Errorf("%w (finish reason %s)", ErrTruncated, reason)
}

// decodeJSON unmarshals the JSON answer into out. JSON that was cut cannot
// be read, so a cut answer is ErrInvalidOutput here.
func decodeJSON(resp *genai.GenerateContentResponse, out any) error {
	text, err := answerText(resp)
	if errors.Is(err, ErrTruncated) {
		return fmt.Errorf("%w: %w", ErrInvalidOutput, err)
	}
	if err != nil {
		return err
	}
	if err := json.Unmarshal([]byte(text), out); err != nil {
		return fmt.Errorf("%w: the answer is not the JSON that was asked for: %w", ErrInvalidOutput, &jsonError{err})
	}
	return nil
}

// jsonError is why an answer is not the JSON that was asked for. Its text
// says what kind of mistake it is, and where, but not what the model wrote
// there: encoding/json quotes the character it could not read, or the
// number it found, and an error goes into the logs, where the model's
// answers must never go. errors.As still finds encoding/json's own error.
type jsonError struct{ err error }

func (e *jsonError) Error() string {
	var syntax *json.SyntaxError
	var wrongType *json.UnmarshalTypeError
	switch {
	case errors.As(e.err, &syntax):
		return fmt.Sprintf("not valid JSON at byte %d", syntax.Offset)
	case errors.As(e.err, &wrongType):
		kind, _, _ := strings.Cut(wrongType.Value, " ") // "number 5": only "number"
		where := cmp.Or(wrongType.Field, "the top")
		return fmt.Sprintf("a JSON %s at %s, where %s is wanted", kind, where, wrongType.Type)
	}
	return "JSON that does not fit"
}

func (e *jsonError) Unwrap() error { return e.err }

// toGenaiSchema turns our Schema into the SDK's. The fields keep their
// order (PropertyOrdering), so the model writes them in that order, a
// question before its answer, not sorted by name.
func toGenaiSchema(s *Schema) *genai.Schema {
	out := &genai.Schema{
		Type:        genaiTypes[s.Type],
		Description: s.Description,
		Enum:        s.Enum,
	}
	if s.Items != nil {
		out.Items = toGenaiSchema(s.Items)
	}
	if len(s.Fields) > 0 {
		out.Properties = make(map[string]*genai.Schema, len(s.Fields))
		for _, f := range s.Fields {
			out.Properties[f.Name] = toGenaiSchema(f.Schema)
			out.PropertyOrdering = append(out.PropertyOrdering, f.Name)
			if !f.Optional {
				out.Required = append(out.Required, f.Name)
			}
		}
	}
	return out
}

// genaiTypes are the SDK's names of our types.
var genaiTypes = map[Type]genai.Type{
	TypeObject:  genai.TypeObject,
	TypeArray:   genai.TypeArray,
	TypeString:  genai.TypeString,
	TypeInteger: genai.TypeInteger,
	TypeNumber:  genai.TypeNumber,
	TypeBoolean: genai.TypeBoolean,
}

// safeCall runs call, one call into the SDK, and turns a panic in it into an
// error. The SDK reads some answers without checking them (its upload code
// takes a field's type for granted), so a strange answer could panic, and in
// a background worker a panic would stop the whole server.
func safeCall[T any](call func() (T, error)) (result T, err error) {
	defer func() {
		if r := recover(); r != nil {
			var zero T
			result = zero
			err = &apiError{kind: ErrUnavailable, err: fmt.Errorf("the Gemini SDK panicked: %v", r)}
		}
	}()
	return call()
}

// logGenerate logs one generate call: the model, the tokens, how long it
// took and how it failed. Never the question or the answer.
func (g *Gemini) logGenerate(ctx context.Context, start time.Time, op string, resp *genai.GenerateContentResponse, err error) {
	var usage *genai.GenerateContentResponseUsageMetadata
	if resp != nil {
		usage = resp.UsageMetadata
	}
	args := usageArgs([]any{"op", op, "model", g.model}, usage)
	if err != nil {
		g.logFailure(ctx, start, args, err)
		return
	}
	g.logDone(ctx, start, args)
}

// logStream logs one streamed answer as logGenerate logs a call, with how
// many chunks came and why the model stopped. A stream that its caller
// stopped, with onChunk's error or by cancelling ctx (the user left), is
// no failure of Gemini: it is logged as stopped. Never a chunk.
func (g *Gemini) logStream(ctx context.Context, start time.Time, s *streamed, err error) {
	args := usageArgs([]any{"op", "stream_text", "model", g.model, "chunks", s.chunks, "finish_reason", string(s.reason)}, s.usage)
	switch {
	case s.stop != nil || errors.Is(err, context.Canceled):
		args = append(args, "duration", time.Since(start).Round(time.Millisecond))
		g.logger.InfoContext(ctx, "gemini stream stopped by its caller", args...)
	case err != nil:
		g.logFailure(ctx, start, args, err)
	default:
		g.logDone(ctx, start, args)
	}
}

// usageArgs adds the token counts of u to the log's args, when there are
// some.
func usageArgs(args []any, u *genai.GenerateContentResponseUsageMetadata) []any {
	if u == nil {
		return args
	}
	return append(args, "input_tokens", u.PromptTokenCount, "output_tokens", u.CandidatesTokenCount,
		"thinking_tokens", u.ThoughtsTokenCount)
}

// logDone logs a call that worked.
func (g *Gemini) logDone(ctx context.Context, start time.Time, args []any) {
	args = append(args, "duration", time.Since(start).Round(time.Millisecond))
	g.logger.InfoContext(ctx, "gemini call done", args...)
}

// logFailure logs a call that failed, at the level its kind deserves: an
// error when the server is misconfigured (someone must fix GEMINI_API_KEY or
// GEMINI_MODEL), a warning otherwise. The error's text is logged too. It
// comes from the API, the SDK or this package, and holds neither the key nor
// what was asked or answered: mapError leaves out the texts that would.
func (g *Gemini) logFailure(ctx context.Context, start time.Time, args []any, err error) {
	args = append(args, "duration", time.Since(start).Round(time.Millisecond), "error_class", ErrorClass(err))
	if code := httpStatus(err); code != 0 {
		args = append(args, "http_status", code)
	}
	args = append(args, "error", err)
	level := slog.LevelWarn
	if errors.Is(err, ErrBadAPIKey) || errors.Is(err, ErrBadModel) {
		level = slog.LevelError
	}
	g.logger.Log(ctx, level, "gemini call failed", args...)
}
