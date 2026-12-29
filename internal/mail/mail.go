// Package mail builds the API's emails, such as the password reset link (see
// templates.go), and sends them.
//
// BrevoSender sends them through Brevo. In development without a Brevo key,
// LogSender only writes them to the log. NewSender picks between the two.
package mail

import (
	"context"
	"log/slog"

	"github.com/aytan04/studya/internal/config"
)

// Message is one email to one person. HTML and Text say the same thing: mail
// clients show the HTML, or the text where HTML is off. When ReplyToEmail is
// set, a reply goes there instead of to the sender: the contact form's email
// is answered to the visitor who wrote it (see ContactEmail).
type Message struct {
	ToEmail, ToName           string
	ReplyToEmail, ReplyToName string
	Subject                   string
	HTML, Text                string
}

// Sender sends emails. It is an interface so tests can pass a fake.
type Sender interface {
	Send(ctx context.Context, m Message) error
}

// NewSender returns a BrevoSender when BREVO_API_KEY is set, and a LogSender
// otherwise. That fallback is for development only: config.Load refuses
// production without the key, and if a Config skipped that check, NewSender
// panics rather than write reset links to the production log.
func NewSender(cfg *config.Config, logger *slog.Logger) Sender {
	if cfg.BrevoAPIKey != "" {
		return NewBrevoSender(cfg)
	}
	if cfg.IsProduction() {
		panic("mail.NewSender: BREVO_API_KEY is not set in production, which config.Load refuses")
	}
	logger.Info("BREVO_API_KEY is not set: emails are logged, not sent (dev mode)")
	return NewLogSender(logger)
}
