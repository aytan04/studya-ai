package mail

import (
	"context"
	"log/slog"
)

// LogSender is for development without a Brevo key. It sends nothing: it logs
// each email with its text body, so a reset link can be copied from the
// console. Such a link lets anyone set the password, which is why NewSender
// never picks a LogSender in production.
type LogSender struct {
	logger *slog.Logger
}

var _ Sender = (*LogSender)(nil)

func NewLogSender(logger *slog.Logger) *LogSender {
	return &LogSender{logger: logger}
}

// Send logs m and never fails. The HTML version stays out of the log: the text
// says the same and reads better there. The reply-to address is logged when
// m has one.
func (s *LogSender) Send(ctx context.Context, m Message) error {
	args := []any{"to", m.ToEmail, "subject", m.Subject}
	if m.ReplyToEmail != "" {
		args = append(args, "reply_to", m.ReplyToEmail)
	}
	s.logger.InfoContext(ctx, "email not sent (dev mode)", append(args, "text", m.Text)...)
	return nil
}
