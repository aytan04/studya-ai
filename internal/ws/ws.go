// Package ws is the chat's WebSocket: ws(s)://host/chat. It keeps Nextudy's
// event names, but it is plain WebSocket, not Socket.IO: a browser opens it
// with its own WebSocket API.
//
// A browser cannot send an Authorization header on a WebSocket, and a token
// in the URL would end up in proxy logs and the browser's history. So it
// first asks POST /api/v1/chat/ws-ticket for a ticket: 32 random bytes that
// open one socket within TicketTTL. Other clients (tests, mobile apps) may
// send "Authorization: Bearer <access token>" on the handshake instead.
// There is no ?token= on purpose.
//
// Every message is JSON: {"event", "id", "data"} (see Message and Event).
// The Hub knows every open socket by its user. A Client is one socket,
// served by three goroutines: one reads, one writes, one watches the
// session (pings, the token's expiry, a logout).
package ws

import (
	"time"

	"github.com/coder/websocket"
)

// The app's own close codes, in 4000–4999, which RFC 6455 leaves to the
// app: 4401 and 4429 stand for the HTTP statuses 401 and 429.
const (
	CodeUnauthorized   websocket.StatusCode = 4401
	CodeTooManySockets websocket.StatusCode = 4429
)

// The reasons that go with the close codes. The frontend may show them.
const (
	reasonUnauthorized    = "unauthorized"
	reasonTryAgainLater   = "try again later"
	reasonTooManySockets  = "too many connections"
	reasonTokenExpired    = "token expired"
	reasonLoggedOut       = "logged out"
	reasonSlowConsumer    = "slow consumer"
	reasonTooManyMessages = "too many messages"
	// reasonMessageTooBig is only for the log: with 1009 the client gets
	// coder/websocket's own reason, "read limited at 16385 bytes".
	reasonMessageTooBig = "message too big"
	// ReasonRestarting goes with 1001 when the server stops (main, CloseAll).
	ReasonRestarting = "server restarting"
)

// The limits of one socket.
const (
	// readLimit is the largest message a client may send: 16 KB. A larger
	// one closes the socket with 1009.
	readLimit = 16 << 10
	// sendBuffer is how many messages may wait for the writer. A client that
	// lets more pile up is too slow, and is closed with 1008.
	sendBuffer = 64
	// A client may send messageBurst messages at once, and then
	// messageBurst every messageWindow. A message over that gets a
	// chat:error; the maxStrikes-th closes the socket with 1008.
	messageBurst  = 10
	messageWindow = 10 * time.Second
	maxStrikes    = 3
	// slowDownWait is how long a client that got "slow down" waits for its
	// next message: one more comes back in that time. Its retryAfter.
	slowDownWait = messageWindow / messageBurst
	// checkTimeout is the longest a Redis call of the session checks may
	// take, at the handshake and later.
	checkTimeout = 5 * time.Second
)

// The defaults of Options.
const (
	defaultPingInterval = 30 * time.Second
	defaultPingTimeout  = 10 * time.Second
	defaultWriteTimeout = 10 * time.Second
	defaultSessionCheck = 60 * time.Second
)

// Options are the timings of a socket. A zero field takes its default,
// named after it; tests make them short.
type Options struct {
	PingInterval time.Duration // 30s: how often the server pings the client
	PingTimeout  time.Duration // 10s: how long it waits for the pong
	WriteTimeout time.Duration // 10s: how long one message may take to write
	// SessionCheck (60s, WS_SESSION_CHECK) is how often the socket asks the
	// blocklist whether its access token was revoked: a logout.
	SessionCheck time.Duration
}

func (o Options) withDefaults() Options {
	if o.PingInterval <= 0 {
		o.PingInterval = defaultPingInterval
	}
	if o.PingTimeout <= 0 {
		o.PingTimeout = defaultPingTimeout
	}
	if o.WriteTimeout <= 0 {
		o.WriteTimeout = defaultWriteTimeout
	}
	if o.SessionCheck <= 0 {
		o.SessionCheck = defaultSessionCheck
	}
	return o
}
