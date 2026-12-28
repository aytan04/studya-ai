package ws

import (
	"context"
	"errors"
	"fmt"
	"sync"

	"github.com/coder/websocket"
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
// there are. Day 18 sends the AI's answers through it. It is safe for many
// goroutines.
type Hub struct {
	mu         sync.Mutex
	users      map[int64]map[*Client]struct{}
	count      int
	maxPerUser int
	maxTotal   int
	closing    bool          // CloseAll has run: Register refuses all
	idle       chan struct{} // closed while no socket is registered
}

// NewHub makes a Hub that lets each user open maxPerUser sockets, and
// everyone together maxTotal. A limit of 0 or less takes its default.
func NewHub(maxPerUser, maxTotal int) *Hub {
	if maxPerUser <= 0 {
		maxPerUser = DefaultMaxConnsPerUser
	}
	if maxTotal <= 0 {
		maxTotal = DefaultMaxConns
	}
	idle := make(chan struct{})
	close(idle)
	return &Hub{users: map[int64]map[*Client]struct{}{}, maxPerUser: maxPerUser, maxTotal: maxTotal, idle: idle}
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
// data that cannot be JSON, which then goes to nobody.
func (h *Hub) SendToUser(userID int64, event string, data any) (int, error) {
	b, err := encode(Event{Event: event, Data: data})
	if err != nil {
		return 0, fmt.Errorf("encode %s for user %d: %w", event, userID, err)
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
