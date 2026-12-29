package contact

import (
	"context"
	"fmt"
	"log/slog"
	"runtime/debug"
	"time"

	"github.com/aytan04/studya/internal/background"
	"github.com/aytan04/studya/internal/mail"
	"github.com/aytan04/studya/internal/observability"
	"github.com/aytan04/studya/internal/response"
)

// The values of contact_messages.status that the service writes. A new row
// is 'pending', the column's default, until its email has been tried.
const (
	statusSent   = "sent"
	statusFailed = "failed"
)

// Repository saves the messages of the contact form. It is an interface, so
// the service's tests can pass a fake.
type Repository interface {
	// Create saves msg, sent from the client IP ip ("" when unknown), as
	// 'pending', and returns its id.
	Create(ctx context.Context, msg MessageRequest, ip string) (int64, error)
	// SetStatus records whether the email of the message id went out:
	// statusSent or statusFailed.
	SetStatus(ctx context.Context, id int64, status string) error
}

// Service takes the messages of the contact form: it saves each one, then
// emails it to the team's inbox.
//
// It never emails the visitor anything, not even a "we got your message".
// Anyone can type any address into the form, so such an email would let
// strangers use us to send mail to people who never asked for it.
//
// TODO: a CAPTCHA, such as Cloudflare Turnstile, would stop more bots than
// the honeypot and the rate limit do. The frontend would show it, and Send
// would check its token with Cloudflare before it saves anything.
//
// TODO: delete old messages, for example after 90 days. Each row keeps a
// name, an email address and an IP, which are personal data.
type Service struct {
	repo   Repository
	mailer mail.Sender
	inbox  string // CONTACT_TO_EMAIL; empty in development: nothing is sent
	logger *slog.Logger
	// runAsync runs work the response does not wait for, sending the email:
	// in a goroutine of its own, or on the server's background.Jobs (see
	// SetBackground). Tests replace it to run the work at once. See
	// inBackground.
	runAsync func(func())
}

// backgroundTimeout bounds the work inBackground runs.
const backgroundTimeout = 30 * time.Second

// NewService sends the messages to inbox, CONTACT_TO_EMAIL, through mailer.
func NewService(repo Repository, mailer mail.Sender, inbox string, logger *slog.Logger) *Service {
	return &Service{
		repo:     repo,
		mailer:   mailer,
		inbox:    inbox,
		logger:   logger,
		runAsync: func(work func()) { go work() },
	}
}

// SetBackground makes the service send its emails on jobs instead of in a
// bare goroutine, as auth.Service.SetBackground does: main waits for jobs
// before the server stops. Call it before the service handles a request.
func (s *Service) SetBackground(jobs *background.Jobs) {
	s.runAsync = jobs.Run
}

// Send takes msg, which the handler has cleaned and checked, from the client
// IP ip. It saves msg and returns; the email to the inbox goes out in the
// background, so the visitor does not wait for the mail server.
//
// A filled honeypot (msg.Website) means a bot. Then Send saves and sends
// nothing, and still returns nil: the bot gets the same answer as a person,
// and does not learn about the trap. The handler checks the fields before,
// so a bot's mistakes get the same 400 as a person's, too.
func (s *Service) Send(ctx context.Context, msg MessageRequest, ip string) error {
	if msg.Website != "" {
		s.logger.InfoContext(ctx, "contact message dropped: the honeypot field is filled",
			"ip", ip, "request_id", response.RequestIDFrom(ctx))
		return nil
	}
	id, err := s.repo.Create(ctx, msg, ip)
	if err != nil {
		return fmt.Errorf("save contact message: %w", err)
	}
	s.inBackground(ctx, "send the contact email", func(ctx context.Context) {
		s.deliver(ctx, id, msg)
	})
	return nil
}

// deliver emails the message id to the inbox, and records how that went:
// 'sent' or 'failed'. The log names the message by its id only: its text and
// the visitor's address stay in the database.
func (s *Service) deliver(ctx context.Context, id int64, msg MessageRequest) {
	rid := response.RequestIDFrom(ctx)
	status := statusSent
	if s.inbox == "" {
		// Only in development: config.Load requires CONTACT_TO_EMAIL in production.
		status = statusFailed
		s.logger.WarnContext(ctx, "CONTACT_TO_EMAIL is not set: the contact message is saved, not sent",
			"contact_message_id", id, "request_id", rid)
	} else if err := s.send(ctx, id, msg); err != nil {
		status = statusFailed
		s.logger.ErrorContext(ctx, "cannot send the contact email",
			"contact_message_id", id, "request_id", rid, "error", err)
		observability.MailFailure(ctx, "send the contact email", err)
	} else {
		s.logger.InfoContext(ctx, "contact email sent", "contact_message_id", id, "request_id", rid)
	}
	if err := s.repo.SetStatus(ctx, id, status); err != nil {
		s.logger.ErrorContext(ctx, "cannot save the status of the contact message",
			"contact_message_id", id, "status", status, "request_id", rid, "error", err)
	}
}

// send builds the email of the message id and hands it to the mailer.
func (s *Service) send(ctx context.Context, id int64, msg MessageRequest) error {
	m, err := mail.ContactEmail(s.inbox, mail.ContactMessage{
		ID:      id,
		Name:    msg.Name,
		Email:   msg.Email,
		Subject: msg.Subject,
		Message: msg.Message,
	})
	if err != nil {
		return err
	}
	return s.mailer.Send(ctx, m)
}

// inBackground runs job through s.runAsync, as auth.Service.inBackground does.
// The request's ctx ends when the response is sent, so job gets one that keeps
// its values (the request id) but not its end, with 30 seconds of its own. A
// panic in job is logged, and reported to Sentry: no Recovery middleware is
// around it, and it would crash the server. name says in the log which job it
// was.
func (s *Service) inBackground(ctx context.Context, name string, job func(ctx context.Context)) {
	ctx = context.WithoutCancel(ctx)
	s.runAsync(func() {
		ctx, cancel := context.WithTimeout(ctx, backgroundTimeout)
		defer cancel()
		defer func() {
			if rec := recover(); rec != nil {
				s.logger.ErrorContext(ctx, "panic recovered in background job",
					"job", name,
					"panic", rec,
					"request_id", response.RequestIDFrom(ctx),
					"stack", string(debug.Stack()),
				)
				observability.Panic(ctx, observability.ComponentEmail, rec)
			}
		}()
		job(ctx)
	})
}
