package ws

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"runtime/debug"
	"sync"
	"time"

	"github.com/coder/websocket"

	"github.com/aytan04/studya/internal/observability"
)

// The defaults of NewHub, as config's WS_MAX_CONNS_PER_USER and WS_MAX_CONNS.
const (
	DefaultMaxConnsPerUser = 5
	DefaultMaxConns        = 1000
)

// The errors of Register.
var (
	// ErrTooManySockets: the user, or the whole server, has as many open
	// sockets as it may.
	ErrTooManySockets = errors.New("too many open sockets")
	// ErrClosing: CloseAll has run; the server is stopping.
	ErrClosing = errors.New("the server is stopping")
)

// Hub knows every open socket, by its user, and keeps the limits on how many
// there are. The AI's answers go to the sockets through it (SendToUser), and
// it runs the work that writes them (Go): work that outlives the socket
// whose message started it, until the server stops (StopWork). It is safe
// for many goroutines.
type Hub struct {
	mu         sync.Mutex
	users      map[int64]map[*Client]struct{}
	count      int
	maxPerUser int
	maxTotal   int
	closing    bool          // CloseAll has run: Register refuses all
	idle       chan struct{} // closed while no socket is registered

	logger *slog.Logger
	// The work that Go started: work counts it for StopWork's wait, and
	// working says how many, which a WaitGroup cannot.
	work     sync.WaitGroup
	working  int
	stopping bool               // StopWork has run: Go refuses new work
	workCtx  context.Context    // the context of all the work; StopWork ends it
	stopWork context.CancelFunc // ends workCtx
}

// NewHub makes a Hub that lets each user open maxPerUser sockets, and
// everyone together maxTotal. A limit of 0 or less takes its default.
// logger gets the panics of the work (nil: they are not logged).
func NewHub(maxPerUser, maxTotal int, logger *slog.Logger) *Hub {
	if maxPerUser <= 0 {
		maxPerUser = DefaultMaxConnsPerUser
	}
	if maxTotal <= 0 {
		maxTotal = DefaultMaxConns
	}
	if logger == nil {
		logger = slog.New(slog.DiscardHandler)
	}
	idle := make(chan struct{})
	close(idle)
	workCtx, stopWork := context.WithCancel(context.Background())
	return &Hub{users: map[int64]map[*Client]struct{}{}, maxPerUser: maxPerUser, maxTotal: maxTotal, idle: idle,
		logger: logger, workCtx: workCtx, stopWork: stopWork}
}

// Register adds the client, unless that would pass a limit
// (ErrTooManySockets) or the hub is closing (ErrClosing). It checks and
// adds under one lock, so two sockets opened at once cannot both take the
// last place.
func (h *Hub) Register(c *Client) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	switch {
	case h.closing:
		return ErrClosing
	case h.count >= h.maxTotal, len(h.users[c.UserID]) >= h.maxPerUser:
		return ErrTooManySockets
	}
	if h.users[c.UserID] == nil {
		h.users[c.UserID] = map[*Client]struct{}{}
	}
	h.users[c.UserID][c] = struct{}{}
	if h.count == 0 {
		h.idle = make(chan struct{})
	}
	h.count++
	return nil
}

// Unregister takes the client out. A client that is not in does nothing.
func (h *Hub) Unregister(c *Client) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if _, ok := h.users[c.UserID][c]; !ok {
		return
	}
	delete(h.users[c.UserID], c)
	if len(h.users[c.UserID]) == 0 {
		delete(h.users, c.UserID)
	}
	h.count--
	if h.count == 0 {
		close(h.idle)
	}
}

// SendToUser sends the event to every open socket of the user, and returns
// how many it went to: 0 when the user has none open. It never waits: a
// socket too slow to take it is closed (see Client.Send). The error is for
// data that cannot be JSON, which then goes to nobody. The event's ID, when
// it has one, goes to every socket: the one whose message it answers knows
// it by it.
func (h *Hub) SendToUser(userID int64, e Event) (int, error) {
	b, err := encode(e)
	if err != nil {
		return 0, fmt.Errorf("encode %s for user %d: %w", e.Event, userID, err)
	}
	sent := 0
	for _, c := range h.clientsOf(userID) {
		if c.sendRaw(b) {
			sent++
		}
	}
	return sent, nil
}

// Count is how many sockets are open.
func (h *Hub) Count() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.count
}

// CloseAll closes every open socket with code and reason, and refuses new
// ones from then on. It does not wait: each socket's writer sends its close
// frame, all at the same time. Wait waits for them to end.
func (h *Hub) CloseAll(code websocket.StatusCode, reason string) {
	h.mu.Lock()
	h.closing = true
	var all []*Client
	for _, set := range h.users {
		for c := range set {
			all = append(all, c)
		}
	}
	h.mu.Unlock()
	for _, c := range all {
		c.stop(code, reason)
	}
}

// Wait returns once no socket is registered, or ctx's error when it ends
// first.
func (h *Hub) Wait(ctx context.Context) error {
	h.mu.Lock()
	idle := h.idle
	h.mu.Unlock()
	select {
	case <-idle:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Go runs f in a goroutine of its own: the work that a message starts, and
// that must not hold the socket's reader, such as the AI's answer. f's
// context has ctx's values (the socket's request id, for the logs), but it
// does not end with ctx, nor with the socket: only when the server stops
// (StopWork). So an answer goes on, and is saved, when the student closes
// the tab. Go returns false, and f does not run, once StopWork has begun. A
// panic in f is logged with its stack, and the server goes on.
func (h *Hub) Go(ctx context.Context, f func(ctx context.Context)) bool {
	h.mu.Lock()
	if h.stopping {
		h.mu.Unlock()
		return false
	}
	h.working++
	h.work.Add(1)
	h.mu.Unlock()
	workCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	stop := context.AfterFunc(h.workCtx, cancel)
	go func() {
		defer h.workDone()
		defer cancel()
		defer stop()
		defer func() {
			if r := recover(); r != nil {
				h.logger.ErrorContext(workCtx, "websocket work panicked", "panic", r, "stack", string(debug.Stack()))
				observability.Panic(workCtx, observability.ComponentWebSocket, r)
			}
		}()
		f(workCtx)
	}()
	return true
}

// workDone counts one work of Go as ended.
func (h *Hub) workDone() {
	h.mu.Lock()
	h.working--
	h.mu.Unlock()
	h.work.Done()
}

// Working is how many of the works that Go started still run.
func (h *Hub) Working() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.working
}

// StopWork ends the work that Go started, when the server stops. From now
// on Go refuses new work. The running work gets grace to end by itself;
// then its context ends, and StopWork waits up to wait more for it to save
// what it did. It returns how many were still running when grace was over
// (0: every one ended by itself), and an error when some had not ended
// after wait either. Call it before CloseAll, while the sockets can still
// tell their users how the answers ended.
func (h *Hub) StopWork(grace, wait time.Duration) (int, error) {
	h.mu.Lock()
	h.stopping = true
	h.mu.Unlock()
	if waitFor(&h.work, grace) {
		return 0, nil
	}
	cut := h.Working()
	h.stopWork()
	if !waitFor(&h.work, wait) {
		return cut, fmt.Errorf("%d of the hub's work had not ended %s after its context ended", h.Working(), wait)
	}
	return cut, nil
}

// waitFor waits up to d for wg, and reports whether it got to zero. Once d
// is over, its goroutine still waits for wg, and ends with it.
func waitFor(wg *sync.WaitGroup, d time.Duration) bool {
	done := make(chan struct{})
	go func() {
		wg.Wait()
		close(done)
	}()
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-done:
		return true
	case <-t.C:
		return false
	}
}

// clientsOf is a copy of the user's clients, so that no message is sent
// under the lock.
func (h *Hub) clientsOf(userID int64) []*Client {
	h.mu.Lock()
	defer h.mu.Unlock()
	list := make([]*Client, 0, len(h.users[userID]))
	for c := range h.users[userID] {
		list = append(list, c)
	}
	return list
}
