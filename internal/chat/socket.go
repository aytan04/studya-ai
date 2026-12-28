package chat

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"math"
	"net/http"
	"runtime/debug"
	"time"

	"github.com/aytan04/studya/internal/response"
	"github.com/aytan04/studya/internal/ws"
)

// The chat's events on the WebSocket (see package ws, and README.md).
const (
	// EventSendMessage: the student asks the tutor, {chatId, content}.
	EventSendMessage = "chat:sendMessage"
	// EventEditMessage: the student changes a question and asks again,
	// {chatId, messageId, content}.
	EventEditMessage = "chat:editMessage"
)

// msgRestarting refuses a message that comes while the server stops.
const msgRestarting = "The server is restarting. Please send your message again in a moment."

// Runner runs the work of a message in a goroutine of its own, on a
// context that outlives the socket: ws.Hub is one (see Hub.Go). Go is
// false when the server stops, and takes no more work.
type Runner interface {
	Go(ctx context.Context, f func(ctx context.Context)) bool
}

// SocketHandlers are the chat's events on the WebSocket. Each one decodes
// its message's data, hands the message to the tutor in a goroutine of
// work, and returns at once: an answer takes many seconds, and meanwhile
// the socket's reader must go on reading (the pings, the next message).
//
// The work runs on the hub's context, not on the socket's. So an answer
// goes on, and is saved, when the student closes the tab: a reload shows
// it. Once begun, it has used the AI's quota anyway: stopping it would only
// lose the answer.
//
// Data of the wrong shape is refused at once, with chat:error "Invalid
// message". Every chat:error that refuses a message carries its id.
func SocketHandlers(t *Tutor, work Runner, logger *slog.Logger) ws.Handlers {
	s := socket{tutor: t, work: work, logger: logger}
	return ws.Handlers{
		EventSendMessage: s.sendMessage,
		EventEditMessage: s.editMessage,
	}
}

// socket is what the handlers need.
type socket struct {
	tutor  *Tutor
	work   Runner
	logger *slog.Logger
}

// sendData is the data of chat:sendMessage. Content is a pointer, so that a
// missing one, or null, is told from an empty one.
type sendData struct {
	ChatID  int64   `json:"chatId"`
	Content *string `json:"content"`
}

// editData is the data of chat:editMessage.
type editData struct {
	ChatID    int64   `json:"chatId"`
	MessageID int64   `json:"messageId"`
	Content   *string `json:"content"`
}

func (s socket) sendMessage(ctx context.Context, c *ws.Client, m ws.Message) {
	var d sendData
	if !decode(m.Data, &d) || d.ChatID <= 0 || d.Content == nil {
		c.Error(m, ws.MsgInvalid)
		return
	}
	userID, content := c.UserID, *d.Content
	s.start(ctx, c, m, d.ChatID, func(ctx context.Context) error {
		return s.tutor.SendMessage(ctx, userID, d.ChatID, content, m.ID)
	})
}

func (s socket) editMessage(ctx context.Context, c *ws.Client, m ws.Message) {
	var d editData
	if !decode(m.Data, &d) || d.ChatID <= 0 || d.MessageID <= 0 || d.Content == nil {
		c.Error(m, ws.MsgInvalid)
		return
	}
	userID, content := c.UserID, *d.Content
	s.start(ctx, c, m, d.ChatID, func(ctx context.Context) error {
		return s.tutor.EditMessage(ctx, userID, d.ChatID, d.MessageID, content, m.ID)
	})
}

// start runs work in a goroutine of s.work, and answers m with chat:error
// when work refuses the message, or at once when the server stops and takes
// no more work. A panic of work is logged with its stack, and refuses the
// message as an error of the server does: the client is not left waiting.
func (s socket) start(ctx context.Context, c *ws.Client, m ws.Message, chatID int64, work func(ctx context.Context) error) {
	started := s.work.Go(ctx, func(ctx context.Context) {
		defer func() {
			if r := recover(); r != nil {
				s.logger.ErrorContext(ctx, "a chat message panicked", "chat_id", chatID, "user_id", c.UserID,
					"request_id", response.RequestIDFrom(ctx), "panic", r, "stack", string(debug.Stack()))
				c.Reply(m, ws.EventError, RefusalData{ChatID: chatID, Message: response.Internal(nil).Message})
			}
		}()
		if err := work(ctx); err != nil {
			s.refuse(ctx, c, m, chatID, err)
		}
	})
	if !started {
		c.Reply(m, ws.EventError, RefusalData{ChatID: chatID, Message: msgRestarting})
	}
}

// refuse answers m with the chat:error of err: the message of an error that
// the client may read (not found, busy, too many messages, with
// retryAfter), and the 500's "Internal server error" for any other, whose
// cause goes to the log.
func (s socket) refuse(ctx context.Context, c *ws.Client, m ws.Message, chatID int64, err error) {
	e := response.FromError(err)
	if e.Status >= http.StatusInternalServerError {
		s.logger.ErrorContext(ctx, "a chat message could not be served", "chat_id", chatID, "user_id", c.UserID,
			"request_id", response.RequestIDFrom(ctx), "error", err)
	}
	c.Reply(m, ws.EventError, RefusalData{ChatID: chatID, Message: e.Message, RetryAfter: seconds(e.RetryAfter)})
}

// decode reads the data of a message, a JSON object, into v. It refuses
// what does not fit v's types (a chatId that is a string, or 1.5), and
// anything after the object. A field that v does not know is left alone: a
// newer frontend may send more.
func decode(data json.RawMessage, v any) bool {
	dec := json.NewDecoder(bytes.NewReader(data))
	if err := dec.Decode(v); err != nil {
		return false
	}
	_, err := dec.Token()
	return errors.Is(err, io.EOF)
}

// seconds is d in whole seconds, rounded up: the retryAfter of a chat:error.
func seconds(d time.Duration) int {
	return int(math.Ceil(d.Seconds()))
}
