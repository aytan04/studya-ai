package ws

import (
	"context"
	"errors"
	"log/slog"
	"runtime/debug"
	"sync"
	"time"

	"github.com/coder/websocket"

	"github.com/aytan04/studya/internal/auth"
	"github.com/aytan04/studya/internal/response"
)

// Client is one open socket of a signed-in user. Three goroutines serve it:
//
//   - the reader (the HTTP handler's own goroutine) reads each message and
//     runs its handler;
//   - the writer is the only one that writes: it sends the messages that
//     Send queues, one at a time, and at the end the close frame;
//   - the watcher pings the client and checks the session: the token's
//     expiry, and whether a logout revoked it.
//
// Any of them, or anyone holding the client (Send, the hub's CloseAll),
// ends it with stop, which only records the close code and wakes the
// others: it never waits. The writer then sends the close frame, and the
// other end's answer ends the reader's Read. No goroutine is stopped by
// cancelling the context of a Read or a Write: coder/websocket then drops
// the connection without a close frame, and the browser would never see the
// close code (4401: get a new ticket).
type Client struct {
	// UserID is who the socket is signed in as.
	UserID int64

	conn      *websocket.Conn
	hub       *Hub
	principal auth.Principal
	handlers  Handlers
	blocklist auth.Blocklist
	opts      Options
	logger    *slog.Logger
	now       func() time.Time

	send chan []byte // the messages that wait for the writer

	// ctx ends when the socket ends. The handlers' work and the session
	// checks run on it; a Read or a Write never does (see above).
	ctx    context.Context
	cancel context.CancelFunc

	stopOnce sync.Once
	done     chan struct{} // closed by stop
	// What stop chose: the close frame's code and reason. Code 0 drops the
	// connection without a close frame, when nobody is left to read one.
	// Written once, before done is closed; read only after that.
	code   websocket.StatusCode
	reason string

	// work counts the goroutines that handlers started with Go: the socket
	// leaves the hub only after they end.
	work sync.WaitGroup

	// The reader's own, so they need no lock.
	limit   bucket
	strikes int
}

// Context ends when the socket ends: Day 18's work for a message runs on it.
func (c *Client) Context() context.Context {
	return c.ctx
}

// Go runs f in a goroutine of its own, for a handler's work that takes
// time, such as an AI answer: a handler runs in the reader, which reads
// nothing else meanwhile. f gets the socket's context, which ends when the
// socket ends. The socket leaves the hub only once f has returned, so the
// server's shutdown (CloseAll, then Wait) waits for f too, while the
// database is still open: f can still save what it was doing, on a context
// of its own (context.WithoutCancel(ctx), with a timeout), since its ctx
// has ended. A panic in f is logged with its stack, and closes the socket
// with 1011: it does not stop the server. Call Go from a handler, or from
// work that Go started.
func (c *Client) Go(f func(ctx context.Context)) {
	c.work.Add(1)
	go func() {
		defer c.work.Done()
		defer func() {
			if r := recover(); r != nil {
				c.logger.ErrorContext(c.ctx, "websocket work panicked",
					"user_id", c.UserID, "panic", r, "stack", string(debug.Stack()))
				c.stop(websocket.StatusInternalError, reasonServerError)
			}
		}()
		f(c.ctx)
	}()
}

// Send queues the event for the writer, and never waits. It returns false
// when the event will not go out: the socket is ending, or the client is
// so slow that sendBuffer messages wait for it already. That closes the
// socket with 1008 "slow consumer": a client that cannot keep up must not
// hold the server's memory.
func (c *Client) Send(e Event) bool {
	b, err := encode(e)
	if err != nil {
		c.logger.ErrorContext(c.ctx, "websocket event is not JSON", "event", e.Event, "user_id", c.UserID, "error", err)
		return false
	}
	return c.sendRaw(b)
}

// Reply answers the client's message m with the event, which carries m's id.
func (c *Client) Reply(m Message, event string, data any) bool {
	return c.Send(Event{Event: event, ID: m.ID, Data: data})
}

// Error answers m with chat:error {message: text}.
func (c *Client) Error(m Message, text string) bool {
	return c.Reply(m, EventError, errorData{Message: text})
}

// sendRaw queues an event that is JSON already (see Send).
func (c *Client) sendRaw(b []byte) bool {
	select {
	case <-c.done:
		return false
	default:
	}
	select {
	case c.send <- b:
		return true
	default:
		c.stop(websocket.StatusPolicyViolation, reasonSlowConsumer)
		return false
	}
}

// stop ends the socket with the close code and reason, once: the first
// call wins. It never waits.
func (c *Client) stop(code websocket.StatusCode, reason string) {
	c.stopOnce.Do(func() {
		c.code, c.reason = code, reason
		close(c.done)
		c.cancel()
	})
}

// run serves the socket until it ends, then takes it out of the hub. It
// returns the close code and reason, for the log: 1006 when the connection
// was dropped without a close frame.
func (c *Client) run() (websocket.StatusCode, string) {
	c.conn.SetReadLimit(readLimit)
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		c.write()
	}()
	go func() {
		defer wg.Done()
		c.watch()
	}()
	err := c.read()
	// The other end closed the socket, sent too much, or the connection
	// broke: then nobody has called stop yet. (After a stop, these calls do
	// nothing.)
	switch {
	case errors.Is(err, websocket.ErrMessageTooBig):
		// coder/websocket has sent the close frame 1009 already. The writer's
		// Close sends no second one: it reads the rest of the message, and
		// waits for the other end's answer. Closed with that rest unread, the
		// connection would be reset, and the client could lose the 1009.
		c.stop(websocket.StatusMessageTooBig, reasonMessageTooBig)
	case websocket.CloseStatus(err) != -1:
		c.stop(websocket.CloseStatus(err), "closed by the client")
	default:
		c.stop(0, "connection lost")
	}
	c.work.Wait() // the handlers' work, which sees ctx end and saves what it did
	wg.Wait()
	c.hub.Unregister(c)
	_ = c.conn.CloseNow()
	if c.code == 0 {
		return websocket.StatusAbnormalClosure, c.reason
	}
	return c.code, c.reason
}

// read reads and serves messages until the connection ends: after the
// close handshake that the writer starts, or when the other end goes.
func (c *Client) read() error {
	ctx := context.Background() // never cancelled: see Client
	for {
		typ, b, err := c.conn.Read(ctx)
		if err != nil {
			return err
		}
		c.handle(typ, b)
	}
}

// handle serves one message: the message limit first, then the event's
// handler. A message that cannot be served gets a chat:error, with its id
// when it had one, and the socket stays open.
func (c *Client) handle(typ websocket.MessageType, b []byte) {
	select {
	case <-c.done:
		return // the socket is closing: nothing more is served
	default:
	}
	m, ok := parse(typ, b)
	if !c.limit.allow(c.now()) {
		c.strikes++
		if c.strikes >= maxStrikes {
			c.stop(websocket.StatusPolicyViolation, reasonTooManyMessages)
			return
		}
		c.Error(m, msgSlowDown)
		return
	}
	if !ok {
		c.Error(m, msgInvalid)
		return
	}
	h, found := c.handlers[m.Event]
	if !found {
		c.Error(m, msgUnknown)
		return
	}
	h(c.ctx, c, m)
}

// write sends the queued messages one at a time, each within WriteTimeout,
// and the close frame once stop has run. A write that fails, or takes too
// long, has lost the connection.
func (c *Client) write() {
	for {
		// done first, so that a full queue cannot hold the close frame back.
		select {
		case <-c.done:
			c.close()
			return
		default:
		}
		select {
		case <-c.done:
			c.close()
			return
		case b := <-c.send:
			// A write that does not end within WriteTimeout has lost the
			// client. The timer drops the connection after stop, so that the
			// log says why: a deadline on the Write's context would close
			// the connection first, and the reader might tell of it first.
			timer := time.AfterFunc(c.opts.WriteTimeout, func() {
				c.stop(0, "write timed out")
				_ = c.conn.CloseNow()
			})
			err := c.conn.Write(context.Background(), websocket.MessageText, b)
			timer.Stop()
			if err != nil {
				c.stop(0, "write failed")
				_ = c.conn.CloseNow()
				return
			}
		}
	}
}

// close sends the close frame that stop chose, and waits for the other
// end's answer (coder/websocket's Close: up to 5s to write, 5s to wait).
// Code 0 drops the connection at once.
func (c *Client) close() {
	if c.code == 0 {
		_ = c.conn.CloseNow()
		return
	}
	_ = c.conn.Close(c.code, c.reason)
}

// watch pings the client every PingInterval, and checks the session every
// SessionCheck. It ends the socket when the token expires (4401 "token
// expired"), when a logout revoked it (4401 "logged out"), when the
// blocklist cannot be asked (1011), or when a ping gets no pong within
// PingTimeout: then the other end is gone, and the connection is dropped.
func (c *Client) watch() {
	ping := time.NewTicker(c.opts.PingInterval)
	defer ping.Stop()
	check := time.NewTicker(c.opts.SessionCheck)
	defer check.Stop()
	expiry := time.NewTimer(c.principal.ExpiresAt.Sub(c.now()))
	defer expiry.Stop()
	for {
		select {
		case <-c.done:
			return
		case <-expiry.C:
			c.stop(CodeUnauthorized, reasonTokenExpired)
			return
		case <-check.C:
			if code, reason, ok := c.checkSession(); !ok {
				c.stop(code, reason)
				return
			}
		case <-ping.C:
			// Not on c.ctx, which stop cancels: see Client.
			ctx, cancel := context.WithTimeout(context.Background(), c.opts.PingTimeout)
			err := c.conn.Ping(ctx)
			cancel()
			if err != nil {
				c.stop(0, "no answer to ping")
				return
			}
		}
	}
}

// checkSession asks the blocklist whether the token was revoked. ok false
// means the socket must end, with the code and reason.
func (c *Client) checkSession() (code websocket.StatusCode, reason string, ok bool) {
	ctx, cancel := context.WithTimeout(c.ctx, checkTimeout)
	defer cancel()
	revoked, err := c.blocklist.IsRevoked(ctx, c.principal.JTI)
	switch {
	case err != nil:
		if c.ctx.Err() != nil {
			return 0, "", true // the socket ended meanwhile: done tells the watcher
		}
		c.logger.WarnContext(c.ctx, "websocket session check failed",
			"user_id", c.UserID, "request_id", response.RequestIDFrom(c.ctx), "error", err)
		return websocket.StatusInternalError, reasonTryAgainLater, false
	case revoked:
		return CodeUnauthorized, reasonLoggedOut, false
	}
	return 0, "", true
}
