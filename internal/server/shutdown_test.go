package server_test

import (
	"context"
	"fmt"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/aytan04/studya/internal/mail"
	"github.com/aytan04/studya/internal/server"
	"github.com/aytan04/studya/internal/server/servertest"
	"github.com/aytan04/studya/internal/testutil"
)

// slowMailer takes a moment to send each email, as a real mail API does.
type slowMailer struct {
	mu   sync.Mutex
	sent []mail.Message
}

func (m *slowMailer) Send(_ context.Context, msg mail.Message) error {
	time.Sleep(200 * time.Millisecond)
	m.mu.Lock()
	defer m.mu.Unlock()
	m.sent = append(m.sent, msg)
	return nil
}

func (m *slowMailer) count() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.sent)
}

// The server may stop (Ctrl+C, a deploy) right after a request that sends
// an email, which goes out after the answer. main then waits for its
// background jobs, as this test does: the email is sent before Wait
// returns, and no goroutine of it is left. Each email has a server of its
// own, so that one sent outside the jobs cannot hide behind another.
func TestTheServerWaitsForItsEmails(t *testing.T) {
	for _, tt := range []struct {
		name    string
		service string // where the email is sent from
		send    func(t *testing.T, srv *servertest.Server)
	}{
		{"the reset link", "github.com/aytan04/studya/internal/auth.(*Service)", func(t *testing.T, srv *servertest.Server) {
			owner, _ := srv.User(t)
			testutil.MustOK(t, testutil.Do(t, srv, http.MethodPost, "/api/v1/auth/forgot-password", "", map[string]string{"email": owner.Email}))
		}},
		{"the invite", "github.com/aytan04/studya/internal/invite.(*Service)", func(t *testing.T, srv *servertest.Server) {
			_, token := srv.User(t)
			ws := createWorkspace(t, srv, token)
			testutil.MustStatus(t, testutil.Do(t, srv, http.MethodPost, fmt.Sprintf("/api/v1/workspaces/%d/invites", ws), token,
				map[string]string{"email": testutil.Email(), "role": "member"}), http.StatusCreated)
		}},
		{"the contact message", "github.com/aytan04/studya/internal/contact.(*Service)", func(t *testing.T, srv *servertest.Server) {
			testutil.MustOK(t, testutil.Do(t, srv, http.MethodPost, "/api/v1/contact", "", contactBody(contactSender(t, srv), "")))
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			mailer := &slowMailer{}
			srv := servertest.New(t, servertest.Options{NoProcessor: true, Change: func(d *server.Deps) { d.Mailer = mailer }})
			check := testutil.GoroutineCheck(t, tt.service)
			tt.send(t, srv)

			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			if err := srv.Background.Wait(ctx); err != nil {
				t.Fatalf("Wait = %v", err)
			}
			if n := mailer.count(); n != 1 {
				t.Errorf("%d emails sent when Wait returned, want 1", n)
			}
			check()
		})
	}
}
