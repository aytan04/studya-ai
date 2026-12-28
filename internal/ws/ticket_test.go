package ws

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"

	"github.com/aytan04/studya/internal/auth"
)

func newTickets(t *testing.T) (*RedisTickets, *miniredis.Miniredis) {
	t.Helper()
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = rdb.Close() })
	return NewRedisTickets(rdb), mr
}

// A ticket is 32 random bytes in base64url. Redis keeps it for 30 seconds
// under its SHA-256, with the user, the token's id and its expiry in UTC:
// never the ticket itself.
func TestIssueStoresTheTicketHashed(t *testing.T) {
	tickets, mr := newTickets(t)
	baku := time.FixedZone("Baku", 4*60*60)
	p := auth.Principal{UserID: 7, JTI: "jti-7", ExpiresAt: time.Date(2026, 12, 28, 10, 15, 0, 0, baku)}
	ticket, err := tickets.Issue(context.Background(), p)
	if err != nil {
		t.Fatal(err)
	}
	if b, err := base64.RawURLEncoding.DecodeString(ticket); err != nil || len(b) != 32 || len(ticket) != 43 {
		t.Fatalf("ticket %q: %d bytes, %v; want 32 bytes in base64url", ticket, len(b), err)
	}
	sum := sha256.Sum256([]byte(ticket))
	key := "ws:ticket:" + hex.EncodeToString(sum[:])
	if keys := mr.Keys(); len(keys) != 1 || keys[0] != key {
		t.Fatalf("Redis holds %v, want only %s", keys, key)
	}
	if ttl := mr.TTL(key); ttl != 30*time.Second {
		t.Errorf("TTL %v, want 30s", ttl)
	}
	value, err := mr.Get(key)
	if err != nil || value != `{"userId":7,"jti":"jti-7","expiresAt":"2026-12-28T06:15:00Z"}` {
		t.Errorf("Redis holds %s, %v", value, err)
	}
	if strings.Contains(value, ticket) || strings.Contains(key, ticket) {
		t.Error("Redis holds the ticket itself")
	}
	other, err := tickets.Issue(context.Background(), p)
	if err != nil || other == ticket || len(mr.Keys()) != 2 {
		t.Errorf("a second ticket %q (%v): want another one, under another key", other, err)
	}
}

// Redeem gives back who the ticket is for, once: the key goes with it.
func TestRedeemSpendsTheTicket(t *testing.T) {
	tickets, mr := newTickets(t)
	ctx := context.Background()
	p := auth.Principal{UserID: 7, JTI: "jti-7", ExpiresAt: time.Now().Add(15 * time.Minute).Truncate(time.Second)}
	ticket, err := tickets.Issue(ctx, p)
	if err != nil {
		t.Fatal(err)
	}
	got, err := tickets.Redeem(ctx, ticket)
	if err != nil || got.UserID != 7 || got.JTI != "jti-7" || !got.ExpiresAt.Equal(p.ExpiresAt) {
		t.Errorf("Redeem = %+v, %v; want %+v", got, err, p)
	}
	if len(mr.Keys()) != 0 {
		t.Errorf("Redis still holds %v", mr.Keys())
	}
	if _, err := tickets.Redeem(ctx, ticket); !errors.Is(err, ErrInvalidTicket) {
		t.Errorf("a second Redeem = %v, want ErrInvalidTicket", err)
	}
	late, err := tickets.Issue(ctx, p)
	if err != nil {
		t.Fatal(err)
	}
	mr.FastForward(TicketTTL + time.Second)
	if _, err := tickets.Redeem(ctx, late); !errors.Is(err, ErrInvalidTicket) {
		t.Errorf("after 31s = %v, want ErrInvalidTicket", err)
	}
}

// What cannot be a ticket never reaches Redis; a value that this package
// did not write is no ticket either.
func TestRedeemRefusesWhatIsNoTicket(t *testing.T) {
	tickets, mr := newTickets(t)
	ctx := context.Background()
	before := mr.CommandCount()
	for _, bad := range []string{"", "abc", strings.Repeat("A", 42), strings.Repeat("A", 44), strings.Repeat("!", 43),
		strings.Repeat("A", 42) + "+", strings.Repeat("A", 42) + "="} {
		if _, err := tickets.Redeem(ctx, bad); !errors.Is(err, ErrInvalidTicket) {
			t.Errorf("Redeem(%q) = %v, want ErrInvalidTicket", bad, err)
		}
	}
	if n := mr.CommandCount() - before; n != 0 {
		t.Errorf("%d commands reached Redis, want none", n)
	}
	for _, value := range []string{"not JSON", `{"userId":0,"jti":"x"}`, `{"jti":"x"}`} {
		ticket := strings.Repeat("B", ticketLength)
		if err := mr.Set(ticketKey(ticket), value); err != nil {
			t.Fatal(err)
		}
		if _, err := tickets.Redeem(ctx, ticket); !errors.Is(err, ErrInvalidTicket) {
			t.Errorf("a value %s: %v, want ErrInvalidTicket", value, err)
		}
	}
}

// When Redis is down, Issue fails, and Redeem says it cannot tell: not
// ErrInvalidTicket, which would sign the user out.
func TestTicketsWhenRedisIsDown(t *testing.T) {
	tickets, mr := newTickets(t)
	mr.Close()
	if ticket, err := tickets.Issue(context.Background(), auth.Principal{UserID: 7}); err == nil || ticket != "" {
		t.Errorf("Issue = %q, %v; want an error", ticket, err)
	}
	_, err := tickets.Redeem(context.Background(), strings.Repeat("A", ticketLength))
	if err == nil || errors.Is(err, ErrInvalidTicket) {
		t.Errorf("Redeem = %v, want an error that is not ErrInvalidTicket", err)
	}
}
