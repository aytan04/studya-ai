package ws

import (
	"context"
	"errors"
	"math/rand/v2"
	"strconv"
	"testing"
	"time"

	"github.com/aytan04/studya/internal/auth"
	"github.com/aytan04/studya/internal/testutil"
)

// Tickets on the test Redis (TEST_REDIS_URL): a ticket holds its caller for
// TicketTTL, and GETDEL spends it at the first Redeem, so a second one finds
// nothing.
func TestTicketsOnRealRedis(t *testing.T) {
	rdb := testutil.Redis(t)
	tickets := NewRedisTickets(rdb)
	ctx := context.Background()
	p := auth.Principal{
		UserID:    rand.Int64N(1<<40) + 1<<50, // no real user has such an id
		JTI:       "test-" + strconv.FormatUint(rand.Uint64(), 36),
		ExpiresAt: time.Now().Add(10 * time.Minute).UTC().Truncate(time.Second),
	}

	ticket, err := tickets.Issue(ctx, p)
	if err != nil {
		t.Fatal(err)
	}
	testutil.DeleteAtEnd(t, rdb, ticketKey(ticket))
	if ttl := rdb.TTL(ctx, ticketKey(ticket)).Val(); ttl <= 0 || ttl > TicketTTL {
		t.Errorf("the ticket lives %v, want up to %v", ttl, TicketTTL)
	}
	got, err := tickets.Redeem(ctx, ticket)
	if err != nil || got.UserID != p.UserID || got.JTI != p.JTI || !got.ExpiresAt.Equal(p.ExpiresAt) {
		t.Errorf("Redeem = %+v, %v; want %+v", got, err, p)
	}
	if _, err := tickets.Redeem(ctx, ticket); !errors.Is(err, ErrInvalidTicket) {
		t.Errorf("a second Redeem: %v, want ErrInvalidTicket", err)
	}
}
