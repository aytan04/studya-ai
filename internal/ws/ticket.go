package ws

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/redis/go-redis/v9"

	"github.com/aytan04/studya/internal/auth"
)

// TicketTTL is how long a ticket waits to be used.
const TicketTTL = 30 * time.Second

// ticketBytes is how many random bytes a ticket holds; in base64url that is
// ticketLength characters.
const (
	ticketBytes  = 32
	ticketLength = 43
)

// ErrInvalidTicket: no such ticket. It is wrong, or used, or expired: the
// three look the same.
var ErrInvalidTicket = errors.New("invalid, used or expired ticket")

// TicketStore keeps the one-time tickets that open a socket. RedisTickets is
// one; tests may use a fake.
type TicketStore interface {
	// Issue makes a ticket for the caller p, good for one Redeem within
	// TicketTTL.
	Issue(ctx context.Context, p auth.Principal) (string, error)
	// Redeem spends the ticket and returns the caller it was made for. A
	// second Redeem of it finds nothing: ErrInvalidTicket. Any other error
	// means the store could not tell.
	Redeem(ctx context.Context, ticket string) (auth.Principal, error)
}

// RedisTickets keeps each ticket in Redis for TicketTTL, under the SHA-256
// of the ticket: what Redis holds cannot open a socket, if it ever leaks.
type RedisTickets struct {
	rdb *redis.Client
}

var _ TicketStore = (*RedisTickets)(nil)

func NewRedisTickets(rdb *redis.Client) *RedisTickets {
	return &RedisTickets{rdb: rdb}
}

// ticketValue is what Redis keeps for a ticket: the access token's user, id
// and expiry, so that the socket can check the session later (a logout, the
// end of the token).
type ticketValue struct {
	UserID    int64     `json:"userId"`
	JTI       string    `json:"jti"`
	ExpiresAt time.Time `json:"expiresAt"`
}

// ticketKey is the Redis key of a ticket.
func ticketKey(ticket string) string {
	sum := sha256.Sum256([]byte(ticket))
	return "ws:ticket:" + hex.EncodeToString(sum[:])
}

// Issue stores a new ticket of 32 random bytes, in base64url.
func (t *RedisTickets) Issue(ctx context.Context, p auth.Principal) (string, error) {
	b := make([]byte, ticketBytes)
	_, _ = rand.Read(b) // crypto/rand never fails: since Go 1.24 it crashes instead
	ticket := base64.RawURLEncoding.EncodeToString(b)
	v, err := json.Marshal(ticketValue{UserID: p.UserID, JTI: p.JTI, ExpiresAt: p.ExpiresAt.UTC()})
	if err != nil {
		return "", fmt.Errorf("encode the ticket of user %d: %w", p.UserID, err)
	}
	if err := t.rdb.Set(ctx, ticketKey(ticket), v, TicketTTL).Err(); err != nil {
		return "", fmt.Errorf("store a ticket of user %d: %w", p.UserID, err)
	}
	return ticket, nil
}

// Redeem takes the ticket out of Redis with GETDEL, which reads and deletes
// it at once: two sockets that bring the same ticket cannot both get it. A
// string that cannot be a ticket never reaches Redis.
func (t *RedisTickets) Redeem(ctx context.Context, ticket string) (auth.Principal, error) {
	if len(ticket) != ticketLength {
		return auth.Principal{}, ErrInvalidTicket
	}
	if _, err := base64.RawURLEncoding.DecodeString(ticket); err != nil {
		return auth.Principal{}, ErrInvalidTicket
	}
	s, err := t.rdb.GetDel(ctx, ticketKey(ticket)).Result()
	if errors.Is(err, redis.Nil) {
		return auth.Principal{}, ErrInvalidTicket
	}
	if err != nil {
		return auth.Principal{}, fmt.Errorf("redeem a ticket: %w", err)
	}
	var v ticketValue
	if err := json.Unmarshal([]byte(s), &v); err != nil || v.UserID <= 0 {
		// Only this package writes these keys: a value it cannot read is
		// no ticket of its own.
		return auth.Principal{}, ErrInvalidTicket
	}
	return auth.Principal{UserID: v.UserID, JTI: v.JTI, ExpiresAt: v.ExpiresAt}, nil
}
