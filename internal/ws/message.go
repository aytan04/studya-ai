package ws

import (
	"context"
	"encoding/json"
	"time"

	"github.com/coder/websocket"
)

// The events of this package. The chat's own (chat:sendMessage, …) are in
// package chat.
const (
	EventReady = "system:ready" // the server: the socket is signed in and open
	EventPing  = "system:ping"  // the client: are you there?
	EventPong  = "system:pong"  // the server's answer to system:ping
	EventError = "chat:error"   // the server: a message could not be served
)

// The messages of the chat:errors that package ws sends itself.
const (
	// MsgInvalid: a message that is not what its event needs. Package chat
	// says it too, for data of the wrong shape.
	MsgInvalid  = "Invalid message"
	msgUnknown  = "Unknown event"
	msgSlowDown = "Too many messages, slow down"
)

// The codes of the chat:errors that package ws sends itself. Package chat
// sends the others, and these two too (see README.md).
const (
	// CodeInvalidMessage: a message that cannot be served as it is: not
	// JSON, no event or an unknown one, data of the wrong shape, a text of
	// the wrong length.
	CodeInvalidMessage = "invalid_message"
	// CodeRateLimited: too many messages; for package chat, a limit of the
	// AI. RetryAfter says how many seconds to wait.
	CodeRateLimited = "rate_limited"
)

// maxIDLength is the longest id a client's message may have.
const maxIDLength = 64

// Message is a message from a client, as JSON:
//
//	{"event": "system:ping", "id": "abc", "data": {…}}
//
// Event names what it asks for. ID, which may be left out, is the client's
// own: the server's answer carries it back, so the client can tell which
// message an answer is for. Data is the event's own, as JSON.
type Message struct {
	Event string          `json:"event"`
	ID    string          `json:"id,omitempty"`
	Data  json.RawMessage `json:"data,omitempty"`
}

// Event is a message from the server, as JSON. ID is the ID of the client's
// message that it answers, left out when it answers none. Data is always
// sent: {} when there is nothing to say.
type Event struct {
	Event string `json:"event"`
	ID    string `json:"id,omitempty"`
	Data  any    `json:"data"`
}

// HandlerFunc serves one event of a client. ctx ends when the socket ends,
// and the handler answers through c (Reply, Error, Send). It runs in the
// socket's reader, which reads nothing else meanwhile: work that takes time
// (the AI's answer) must go on in Hub.Go, and the handler return at once.
type HandlerFunc func(ctx context.Context, c *Client, m Message)

// Handlers are the events a socket serves, by name.
type Handlers map[string]HandlerFunc

// ErrorData is the data of chat:error, of every error the client gets: Code
// for the frontend, Message for the student. ChatID and MessageID are there
// when the error is about a chat, and about an answer that was begun;
// RetryAfter, in seconds, only with rate_limited. The fields go out in this
// order.
type ErrorData struct {
	ChatID     int64  `json:"chatId,omitempty"`
	MessageID  int64  `json:"messageId,omitempty"`
	Code       string `json:"code"`
	Message    string `json:"message"`
	RetryAfter int    `json:"retryAfter,omitempty"`
}

// readyData is the data of system:ready.
type readyData struct {
	UserID     int64     `json:"userId"`
	ServerTime time.Time `json:"serverTime"`
}

// encode is the event as JSON. Data that is nil goes out as {}: a client
// always finds an object in data.
func encode(e Event) ([]byte, error) {
	if e.Data == nil {
		e.Data = struct{}{}
	}
	return json.Marshal(e)
}

// parse reads a client's message. ok is false unless it is a text message
// that holds a JSON object with an event, and an id of at most maxIDLength
// characters. Even then m holds the id when there is one to trust, so that
// the error can carry it.
func parse(typ websocket.MessageType, b []byte) (m Message, ok bool) {
	if typ != websocket.MessageText || json.Unmarshal(b, &m) != nil {
		return Message{}, false
	}
	if len(m.ID) > maxIDLength {
		return Message{}, false
	}
	return m, m.Event != ""
}

// pong serves system:ping.
func pong(_ context.Context, c *Client, m Message) {
	c.Reply(m, EventPong, struct{}{})
}
