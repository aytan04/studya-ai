package chat

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"runtime/debug"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/aytan04/studya/internal/ai"
	"github.com/aytan04/studya/internal/ai/aierr"
	"github.com/aytan04/studya/internal/aigen"
	"github.com/aytan04/studya/internal/db"
	"github.com/aytan04/studya/internal/resource"
	"github.com/aytan04/studya/internal/response"
	"github.com/aytan04/studya/internal/ws"
)

// The tutor: the AI's answers to the messages of a chat. A message comes
// over the WebSocket (socket.go); its answer goes back over it, a piece at
// a time, and is saved when it ends.

// The roles and the states of the messages table (migration 00011).
const (
	roleUser        = "user"
	roleAssistant   = "assistant"
	statusStreaming = "streaming"
	statusComplete  = "complete"
	statusFailed    = "failed"
	statusStopped   = "stopped"
)

// The events that the tutor sends to the user's sockets.
const (
	EventUserMessage = "chat:userMessage" // the student's message, saved
	EventChunk       = "chat:chunk"       // a piece of the answer, as it comes
	EventMessage     = "chat:message"     // the whole answer, saved
)

const (
	// maxMessageChars is the longest message a student may send, in
	// characters.
	maxMessageChars = 4000
	// historyMessages is how many of the chat's earlier messages the AI
	// reads with a question, at most, and historyChars how many characters
	// of them.
	historyMessages = 20
	historyChars    = 12000
	// maxAnswerChars is where an answer is cut. tutorMaxOutputTokens never
	// comes near it: it only stops a model that runs on and on.
	maxAnswerChars = 20000
	// titleChars is how much of its first question names a chat.
	titleChars = 60
	// The model's settings, the spec's values. For Gemini 3 models Google
	// advises keeping the default temperature, as for questions (see package
	// question).
	tutorTemperature     = 0.7
	tutorMaxOutputTokens = 2048
)

// The times of one answer. Together they stay within answerLockTTL.
const (
	// answerLockTTL is how long the lock of a chat's answer lasts at most.
	answerLockTTL = 3 * time.Minute
	// materialsBudget is for the Gemini copies of the files: a copy that is
	// not ready by then is left out.
	materialsBudget = 45 * time.Second
	// answerBudget is for the wait for a free AI place and for the stream
	// (package ai gives the stream itself 90 seconds). It starts once the
	// 'streaming' row is saved, and stays under interruptedAfter: so the
	// startup sweep of a server that starts meanwhile never takes an answer
	// that is still being written for an interrupted one.
	answerBudget = 110 * time.Second
	// saveTimeout is for each save of the answer, on a context of its own:
	// the work's context may have ended, when the server stops.
	saveTimeout = 5 * time.Second
)

// The messages of the chat:errors that refuse a message before anything is
// saved.
const (
	msgBadLength = "Message must be 1–4000 characters"
	msgBusy      = "Please wait for the current answer to finish"
	msgNoMessage = "Message not found"
)

// The codes of an answer that failed: its error_code (migration 00011), and
// the code of its chat:error. A stopped answer has no error_code:
// codeStopped is only for chat:error.
const (
	codeRateLimited   = "rate_limited"
	codeUnavailable   = "unavailable"
	codeTimeout       = "timeout"
	codeInvalidOutput = "invalid_output"
	codeTruncated     = "truncated"
	codeNotConfigured = "not_configured"
	codeInternal      = "internal"
	codeStopped       = "stopped"
)

// The messages of an answer's chat:error where aierr's, the AI features'
// one table, do not fit a chat.
const (
	msgTimeout   = "The AI took too long to answer. Please try again."
	msgTruncated = "The answer was too long, so it was cut off."
	msgStopped   = "The server is restarting, so the answer was stopped. Please send your message again."
	msgInternal  = "Something went wrong with this answer. Please try again."
)

var (
	// errTooLong stops a stream that passes maxAnswerChars.
	errTooLong = errors.New("the answer passed the longest an answer may be")
	// errPanic is the error of an answer whose work panicked.
	errPanic = errors.New("the answer's work panicked")
)

// Sender sends an event to every open socket of a user: ws.Hub is one.
type Sender interface {
	SendToUser(userID int64, e ws.Event) (int, error)
}

// Tutor answers the messages of the chats, with the AI.
type Tutor struct {
	repo   Repository
	files  aigen.GeminiFiles
	gen    ai.Generator
	locks  aigen.Locker
	limit  func(ctx context.Context, userID int64) error
	out    Sender
	logger *slog.Logger

	// materialsBudget and answerBudget, which tests make short.
	materialsBudget time.Duration
	answerBudget    time.Duration
}

// NewTutor returns the tutor. files makes the Gemini copies:
// resource.Service. gen is the AI model that every feature shares (see
// ai.WithConcurrencyLimit); with a nil gen, every answer fails
// "not_configured". limit counts the user's "ai-chat" rate limit (see
// ratelimit.Builder.ForUser); nil counts nothing. out sends the events: the
// hub.
func NewTutor(repo Repository, files aigen.GeminiFiles, gen ai.Generator, locks aigen.Locker,
	limit func(ctx context.Context, userID int64) error, out Sender, logger *slog.Logger) *Tutor {
	if gen == nil {
		gen = aigen.NoModel{}
	}
	if limit == nil {
		limit = func(context.Context, int64) error { return nil }
	}
	return &Tutor{repo: repo, files: files, gen: gen, locks: locks, limit: limit, out: out, logger: logger,
		materialsBudget: materialsBudget, answerBudget: answerBudget}
}

// SendMessage answers the student's new message in their chat. It runs in
// a goroutine of the hub's work (see SocketHandlers), so it may take its
// time, and its ctx ends only when the server stops.
//
// A message that it refuses comes back as the error, for the chat:error of
// the socket that sent it, and nothing is saved:
//
//  1. the text: trimmed, 1 to maxMessageChars characters (400);
//  2. the chat: someone else's chat, a deleted one, and the user's own in a
//     workspace they have left are all 404 "Chat not found";
//  3. the chat's lock: one answer per chat at a time (409);
//  4. the user's "ai-chat" limit (429), after the lock, so a message that
//     comes while the last answer is still being written uses none up.
//
// Then it saves the message, sends chat:userMessage to every socket of the
// user, so a second tab sees it too, and writes the answer (see answer),
// which tells the sockets itself how it ended: SendMessage returns nil.
func (t *Tutor) SendMessage(ctx context.Context, userID, chatID int64, content, requestID string) error {
	text, chat, unlock, err := t.admit(ctx, userID, chatID, content)
	if err != nil {
		return err
	}
	defer unlock()
	if err := t.limit(ctx, userID); err != nil {
		return err
	}
	question, err := t.repo.AddMessage(ctx, chatID, userID, roleUser, text, statusComplete)
	if err != nil {
		return notFound(fmt.Errorf("save a question in chat %d: %w", chatID, err))
	}
	t.send(userID, EventUserMessage, requestID, UserMessageData{ChatID: chatID, Message: messageOf(question)})
	t.answer(ctx, job{userID: userID, chat: chat, question: question, requestID: requestID})
	return nil
}

// EditMessage changes the student's question messageID in their chat, and
// answers it anew: its old answer, and every message after it, are
// deleted, in one transaction. It refuses an edit as SendMessage refuses a
// message, and also when messageID is no question of the user in this
// chat: an answer of the AI, or a message of another chat, is 404 "Message
// not found", before the limit counts it. Then nothing changes.
func (t *Tutor) EditMessage(ctx context.Context, userID, chatID, messageID int64, content, requestID string) error {
	text, chat, unlock, err := t.admit(ctx, userID, chatID, content)
	if err != nil {
		return err
	}
	defer unlock()
	if _, err := t.repo.FindQuestion(ctx, chatID, messageID); err != nil {
		return questionNotFound(fmt.Errorf("find question %d of chat %d: %w", messageID, chatID, err))
	}
	if err := t.limit(ctx, userID); err != nil {
		return err
	}
	question, err := t.repo.EditMessage(ctx, chatID, messageID, userID, text)
	if err != nil {
		return questionNotFound(fmt.Errorf("edit question %d of chat %d: %w", messageID, chatID, err))
	}
	t.send(userID, EventUserMessage, requestID, UserMessageData{ChatID: chatID, Message: messageOf(question),
		Edited: true, RemovedAfterID: messageID})
	t.answer(ctx, job{userID: userID, chat: chat, question: question, requestID: requestID})
	return nil
}

// admit runs the checks that come before anything is saved, but for the
// limit: the text (400), the chat (404), and the chat's lock,
// "ai:chat:<id>", for answerLockTTL (409 while another answer holds it, 503
// when Redis does not answer). It returns the text, trimmed, the chat, and
// the lock's unlock.
func (t *Tutor) admit(ctx context.Context, userID, chatID int64, content string) (string, db.GetChatForUserRow, func(), error) {
	text, err := checkText(content)
	if err != nil {
		return "", db.GetChatForUserRow{}, nil, err
	}
	chat, err := findChat(ctx, t.repo, userID, chatID)
	if err != nil {
		return "", db.GetChatForUserRow{}, nil, err
	}
	unlock, ok, err := t.locks.Lock(ctx, answerLockKey(chatID), answerLockTTL)
	if err != nil {
		return "", db.GetChatForUserRow{}, nil, aigen.LockUnavailable(fmt.Errorf("lock the answer of chat %d: %w", chatID, err))
	}
	if !ok {
		return "", db.GetChatForUserRow{}, nil, response.Conflict(msgBusy)
	}
	return text, chat, unlock, nil
}

// answerLockKey names the lock of a chat's answer.
func answerLockKey(chatID int64) string {
	return fmt.Sprintf("ai:chat:%d", chatID)
}

// checkText is the student's message, without NUL characters (Postgres
// cannot store them), trimmed of spaces, when it holds 1 to
// maxMessageChars characters; else a 400.
func checkText(content string) (string, error) {
	text := strings.TrimSpace(strings.Map(func(r rune) rune {
		if r == 0 {
			return -1
		}
		return r
	}, content))
	if n := utf8.RuneCountInString(text); n == 0 || n > maxMessageChars {
		return "", response.BadRequest(msgBadLength)
	}
	return text, nil
}

// questionNotFound turns ErrMessageNotFound into its 404, and the chat's
// ErrNotFound into the chat's (see notFound): the chat went meanwhile.
func questionNotFound(err error) error {
	if errors.Is(err, ErrMessageNotFound) {
		return response.NotFound(msgNoMessage)
	}
	return notFound(err)
}

// job is one answer to write: to the user's question, in their chat, which
// the client's message requestID asked.
type job struct {
	userID    int64
	chat      db.GetChatForUserRow
	question  db.Message
	requestID string
}

// answerLog is what the log says of an answer: never a text.
type answerLog struct {
	start        time.Time
	files        int // the files that the AI read
	skipped      int // the workbench's files that it did not
	history      int // the turns of the chat before the question
	usage        ai.Usage
	finishReason string
}

// answer writes the AI's answer to the job's question, and tells the user's
// sockets how it went:
//
//  1. the materials: the workbench's files that the AI can read, at most
//     aigen.MaxFiles (see materials);
//  2. a row for the answer, empty, 'streaming';
//  3. the history: the chat's earlier questions with their answers;
//  4. the stream, within answerBudget: each piece goes to the sockets as
//     chat:chunk, until the answer ends, fails, or passes maxAnswerChars,
//     or the server stops (ctx ends);
//  5. the save: complete, and chat:message; or failed (stopped, when the
//     server stops), with the text that came, and chat:error.
//
// A panic on the way is logged with its stack, and saves the answer as
// failed, "internal". The caller holds the chat's lock all along.
func (t *Tutor) answer(ctx context.Context, j job) {
	l := answerLog{start: time.Now()}
	refs, skipped, err := t.materials(ctx, j.chat.WorkbenchID)
	l.files, l.skipped = len(refs), skipped
	if err == nil && ctx.Err() != nil {
		err = ctx.Err() // the server stops: no answer begins
	}
	var a db.Message
	if err == nil {
		a, err = t.repo.AddMessage(ctx, j.chat.ID, j.userID, roleAssistant, "", statusStreaming)
	}
	if err != nil {
		t.failBefore(ctx, j, l, err)
		return
	}
	defer func() {
		if r := recover(); r != nil {
			t.logger.ErrorContext(ctx, "chat answer panicked", "chat_id", j.chat.ID, "message_id", a.ID,
				"panic", r, "stack", string(debug.Stack()))
			t.fail(ctx, j, a, "", l, errPanic)
		}
	}()
	turns, err := t.history(ctx, j.chat.ID, j.question.ID)
	if err != nil {
		t.fail(ctx, j, a, "", l, fmt.Errorf("read the history of chat %d: %w", j.chat.ID, err))
		return
	}
	l.history = len(turns)
	text, err := t.stream(ctx, j, a, refs, turns, &l)
	if err != nil {
		t.fail(ctx, j, a, text, l, err)
		return
	}
	t.complete(ctx, j, a, text, l)
}

// materials returns the Gemini copies of the workbench's files that the AI
// reads with the question, and how many of the files it leaves out: one
// that is still being read, or that failed (pending, processing, failed);
// those past aigen.MaxFiles, of which the lowest ids go in (a link keeps no
// date); and one whose copy cannot be made within materialsBudget. Unlike a
// generation, a chat never fails for its files: it answers with the ones it
// has, or with none. Only an error of the database comes back.
func (t *Tutor) materials(ctx context.Context, workbenchID int64) ([]ai.FileRef, int, error) {
	files, err := t.repo.ListWorkbenchFiles(ctx, workbenchID)
	if err != nil {
		return nil, 0, err
	}
	usable := make([]resource.Resource, 0, len(files))
	for _, f := range files {
		// The extraction_status values of the resources table, as in
		// aigen.UsableFiles.
		switch f.ExtractionStatus {
		case "pending", "processing", "failed":
			continue
		}
		usable = append(usable, f)
	}
	skipped := len(files) - len(usable)
	if len(usable) > aigen.MaxFiles {
		skipped += len(usable) - aigen.MaxFiles
		usable = usable[:aigen.MaxFiles]
	}
	if len(usable) == 0 {
		return nil, skipped, nil
	}
	ctx, cancel := context.WithTimeout(ctx, t.materialsBudget)
	defer cancel()
	refs, failed := aigen.CopiesOrSkip(ctx, t.files, usable, t.logger)
	return refs, skipped + failed, nil
}

// history is what the AI reads of the chat before the question: its last
// historyMessages messages before it, as turns (see turnsOf).
func (t *Tutor) history(ctx context.Context, chatID, before int64) ([]ai.Turn, error) {
	msgs, err := t.repo.Messages(ctx, chatID, before, historyMessages)
	if err != nil {
		return nil, err
	}
	return turnsOf(msgs), nil
}

// stream asks the AI for the answer, within answerBudget, and sends each
// piece to the user's sockets as it comes. It returns the text that went
// out, at most maxAnswerChars characters: when the answer passes them, its
// rest is cut, and the error is errTooLong.
func (t *Tutor) stream(ctx context.Context, j job, a db.Message, refs []ai.FileRef, turns []ai.Turn, l *answerLog) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, t.answerBudget)
	defer cancel()
	var text strings.Builder
	chars := 0
	temperature := float32(tutorTemperature)
	res, err := t.gen.StreamText(ctx, ai.Request{
		System:          systemInstruction(len(refs) > 0),
		History:         turns,
		Prompt:          j.question.Content,
		FileURIs:        refs,
		Temperature:     &temperature,
		MaxOutputTokens: tutorMaxOutputTokens,
		Usage:           &l.usage,
	}, func(chunk string) error {
		over := chars+utf8.RuneCountInString(chunk) > maxAnswerChars
		if over {
			chunk = firstChars(chunk, maxAnswerChars-chars)
		}
		chars += utf8.RuneCountInString(chunk)
		text.WriteString(chunk)
		if chunk != "" {
			t.send(j.userID, EventChunk, "", ChunkData{ChatID: j.chat.ID, MessageID: a.ID, Chunk: chunk})
		}
		if over {
			return errTooLong
		}
		return nil
	})
	l.finishReason = res.FinishReason
	return text.String(), err
}

// complete saves the answer as complete, names the chat after its question
// while it still has the default title, and sends chat:message: with how
// many files the AI left out, and the chat's new title when it got one.
func (t *Tutor) complete(ctx context.Context, j job, a db.Message, text string, l answerLog) {
	saveCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), saveTimeout)
	defer cancel()
	title := ""
	if j.chat.Title == defaultTitle {
		title = titleOf(j.question.Content)
	}
	done, titled, err := t.repo.CompleteAnswer(saveCtx, a.ID, j.userID, text, title)
	if err != nil {
		// The answer reached the sockets, but is not saved: the chat went,
		// or the user left its workspace, or the database failed.
		err = fmt.Errorf("save the answer %d of chat %d: %w", a.ID, j.chat.ID, err)
		t.send(j.userID, ws.EventError, j.requestID, AnswerErrorData{ChatID: j.chat.ID, MessageID: a.ID,
			Code: codeInternal, Message: msgInternal})
		t.logAnswer(ctx, j, a.ID, l, statusFailed, codeInternal, err)
		return
	}
	data := MessageData{ChatID: j.chat.ID, Message: messageOf(done), SkippedFiles: l.skipped}
	if titled {
		data.ChatTitle = title
	}
	t.send(j.userID, EventMessage, "", data)
	t.logAnswer(ctx, j, a.ID, l, statusComplete, "", nil)
}

// fail saves the answer that failed, or that the server's stop cut, with
// the text that came, and sends chat:error to the user's sockets: why, for
// the student, and when to try again after a 429.
func (t *Tutor) fail(ctx context.Context, j job, a db.Message, text string, l answerLog, err error) {
	f := failureOf(ctx, t.logger, err)
	saveCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), saveTimeout)
	defer cancel()
	var code *string
	if f.status == statusFailed {
		code = &f.code
	}
	if _, serr := t.repo.FailAnswer(saveCtx, a.ID, j.userID, text, f.status, code); serr != nil {
		t.logger.ErrorContext(ctx, "a chat answer that did not end well is not saved: the sweep at the next start marks it",
			"chat_id", j.chat.ID, "message_id", a.ID, "error", serr)
	}
	t.send(j.userID, ws.EventError, j.requestID, AnswerErrorData{ChatID: j.chat.ID, MessageID: a.ID,
		Code: f.code, Message: f.message, RetryAfter: seconds(f.retryAfter)})
	t.logAnswer(ctx, j, a.ID, l, f.status, f.code, err)
}

// failBefore tells the sockets of an answer that could not even begin: the
// workbench's files or the answer's row could not be read or saved, or the
// server stops. There is no row for it, so its chat:error has no
// messageId.
func (t *Tutor) failBefore(ctx context.Context, j job, l answerLog, err error) {
	f := failureOf(ctx, t.logger, err)
	t.send(j.userID, ws.EventError, j.requestID, AnswerErrorData{ChatID: j.chat.ID,
		Code: f.code, Message: f.message, RetryAfter: seconds(f.retryAfter)})
	t.logAnswer(ctx, j, 0, l, f.status, f.code, err)
}

// answerFailure is how an answer ended badly: its status, its code (the
// codes above), the message for the student, and the wait that a 429 asks
// for.
type answerFailure struct {
	status, code, message string
	retryAfter            time.Duration
}

// failureOf is how err, which ended an answer, ends it. The messages and
// the waits are aierr's, but where a chat needs its own: a stop of the
// server, an answer that is too long or was cut, a timeout, and any error
// that is not the AI's.
func failureOf(ctx context.Context, logger *slog.Logger, err error) answerFailure {
	switch {
	case errors.Is(err, context.Canceled):
		return answerFailure{status: statusStopped, code: codeStopped, message: msgStopped}
	case errors.Is(err, errTooLong), errors.Is(err, ai.ErrTruncated):
		return answerFailure{status: statusFailed, code: codeTruncated, message: msgTruncated}
	case errors.Is(err, context.DeadlineExceeded):
		return answerFailure{status: statusFailed, code: codeTimeout, message: msgTimeout}
	}
	e := response.FromError(aierr.Map(ctx, logger, err))
	f := answerFailure{status: statusFailed, message: e.Message, retryAfter: e.RetryAfter}
	switch {
	case errors.Is(err, ai.ErrRateLimited):
		f.code = codeRateLimited
	case errors.Is(err, ai.ErrNotConfigured):
		f.code = codeNotConfigured
	case errors.Is(err, ai.ErrInvalidOutput):
		f.code = codeInvalidOutput
	case errors.Is(err, ai.ErrUnavailable), errors.Is(err, ai.ErrBadAPIKey), errors.Is(err, ai.ErrBadModel):
		f.code = codeUnavailable
	default:
		f.code, f.message = codeInternal, msgInternal
	}
	return f
}

// send sends the event to every open socket of the user. A user with none
// open (the tab was closed) gets nothing, and the answer is saved all the
// same: a reload shows it.
func (t *Tutor) send(userID int64, event, requestID string, data any) {
	if _, err := t.out.SendToUser(userID, ws.Event{Event: event, ID: requestID, Data: data}); err != nil {
		t.logger.Error("a chat event cannot be JSON", "event", event, "user_id", userID, "error", err)
	}
}

// logAnswer logs how an answer went: its chat, its files, its history, how
// long it took, its tokens, why the model stopped, and how it ended. Never
// a text. answerID is 0 when no answer could begin.
func (t *Tutor) logAnswer(ctx context.Context, j job, answerID int64, l answerLog, status, code string, err error) {
	args := []any{"chat_id", j.chat.ID, "message_id", answerID, "user_id", j.userID,
		"request_id", response.RequestIDFrom(ctx),
		"files_used", l.files, "files_skipped", l.skipped, "history", l.history,
		"duration", time.Since(l.start).Round(time.Millisecond),
		"input_tokens", l.usage.InputTokens, "output_tokens", l.usage.OutputTokens, "thinking_tokens", l.usage.ThinkingTokens,
		"finish_reason", l.finishReason, "status", status}
	if err == nil {
		t.logger.InfoContext(ctx, "chat answer done", args...)
		return
	}
	args = append(args, "error_code", code, "error_class", ai.ErrorClass(err), "error", err)
	level := slog.LevelWarn
	switch code {
	case codeStopped:
		level = slog.LevelInfo
	case codeInternal:
		level = slog.LevelError
	}
	t.logger.Log(ctx, level, "chat answer "+status, args...)
}
