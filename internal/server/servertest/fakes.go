package servertest

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aytan04/studya/internal/auth"
	"github.com/aytan04/studya/internal/mail"
)

// Mailbox is a mail.Sender that keeps every email instead of sending it.
// The app sends its emails (invites, reset links) in the background, after
// it has answered the request: so Wait for them.
type Mailbox struct {
	mu   sync.Mutex
	sent []mail.Message
}

var _ mail.Sender = (*Mailbox)(nil)

// Send keeps the email.
func (m *Mailbox) Send(_ context.Context, msg mail.Message) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.sent = append(m.sent, msg)
	return nil
}

// Sent returns the emails sent so far, the oldest first.
func (m *Mailbox) Sent() []mail.Message {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Clone(m.sent)
}

// Wait waits until at least n emails were sent, for 5 seconds at most, and
// returns them all. After 5 seconds it stops the test.
func (m *Mailbox) Wait(t testing.TB, n int) []mail.Message {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		if sent := m.Sent(); len(sent) >= n {
			return sent
		}
		if time.Now().After(deadline) {
			t.Fatalf("servertest: %d emails after 5 seconds, want %d", len(m.Sent()), n)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// WaitFor waits until an email to the address was sent, for 5 seconds at
// most, and returns the first one. After 5 seconds it stops the test. A
// test whose server sends many emails waits for its own this way.
func (m *Mailbox) WaitFor(t testing.TB, to string) mail.Message {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		for _, msg := range m.Sent() {
			if strings.EqualFold(msg.ToEmail, to) {
				return msg
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("servertest: no email to %s after 5 seconds", to)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// Google is a fake Google sign-in. It knows the access tokens that Add gave
// it, and refuses every other one, as Google does.
type Google struct {
	mu    sync.Mutex
	users map[string]auth.GoogleUser
}

var _ auth.GoogleVerifier = (*Google)(nil)

// Add makes accessToken sign in as u.
func (g *Google) Add(accessToken string, u auth.GoogleUser) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.users == nil {
		g.users = map[string]auth.GoogleUser{}
	}
	g.users[accessToken] = u
}

// Verify returns whose accessToken is, or an error that wraps
// auth.ErrInvalidGoogleToken.
func (g *Google) Verify(_ context.Context, accessToken string) (auth.GoogleUser, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	u, ok := g.users[accessToken]
	if !ok {
		return auth.GoogleUser{}, fmt.Errorf("servertest: an access token that Add never got: %w", auth.ErrInvalidGoogleToken)
	}
	return u, nil
}
