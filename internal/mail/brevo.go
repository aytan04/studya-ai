package mail

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/aytan04/studya/internal/config"
)

// brevoBaseURL is Brevo's API. Tests point BrevoSender.baseURL at a fake.
const brevoBaseURL = "https://api.brevo.com/v3"

// maxErrorBody is how much of a refused request's answer goes into the error:
// plenty for Brevo's JSON about what was wrong, not a whole HTML error page.
const maxErrorBody = 4 << 10

// maxBrevoName is the most characters that Brevo takes in a display name:
// the sender's, a recipient's or the reply-to's (see brevoName). A user's
// name may have 100.
const maxBrevoName = 70

// BrevoSender sends emails with Brevo's transactional email API, from
// MAIL_FROM_EMAIL (a sender verified in Brevo) under MAIL_FROM_NAME.
type BrevoSender struct {
	apiKey  string
	from    brevoContact
	baseURL string
	client  *http.Client
}

var _ Sender = (*BrevoSender)(nil)

// NewBrevoSender sends to Brevo itself; tests can replace s.baseURL.
func NewBrevoSender(cfg *config.Config) *BrevoSender {
	return &BrevoSender{
		apiKey:  cfg.BrevoAPIKey,
		from:    brevoContact{Name: brevoName(cfg.MailFromName), Email: cfg.MailFromEmail},
		baseURL: brevoBaseURL,
		client: &http.Client{
			Timeout: 10 * time.Second,
			// Go copies custom headers like api-key to wherever a redirect points,
			// so a redirect is not followed: Send fails on its 3xx status instead.
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
	}
}

// brevoEmail is the body of POST /smtp/email. Without ReplyTo, a reply
// goes to the sender.
type brevoEmail struct {
	Sender      brevoContact   `json:"sender"`
	To          []brevoContact `json:"to"`
	ReplyTo     *brevoContact  `json:"replyTo,omitempty"`
	Subject     string         `json:"subject"`
	HTMLContent string         `json:"htmlContent,omitempty"`
	TextContent string         `json:"textContent,omitempty"`
}

// brevoContact is a sender or a recipient. Brevo needs no name.
type brevoContact struct {
	Name  string `json:"name,omitempty"`
	Email string `json:"email"`
}

// Send hands m to Brevo, which answers 201 with the new message's id; any 2xx
// counts as sent. Another status is an error with Brevo's answer, which says
// what was wrong, cut at maxErrorBody. No error ever holds the API key.
func (s *BrevoSender) Send(ctx context.Context, m Message) error {
	email := brevoEmail{
		Sender:      s.from,
		To:          []brevoContact{{Name: brevoName(m.ToName), Email: m.ToEmail}},
		Subject:     m.Subject,
		HTMLContent: m.HTML,
		TextContent: m.Text,
	}
	if m.ReplyToEmail != "" {
		email.ReplyTo = &brevoContact{Name: brevoName(m.ReplyToName), Email: m.ReplyToEmail}
	}
	body, err := json.Marshal(email)
	if err != nil {
		return fmt.Errorf("brevo: encode email: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.baseURL+"/smtp/email", bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("brevo: %w", err)
	}
	req.Header.Set("api-key", s.apiKey)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")

	resp, err := s.client.Do(req)
	if err != nil {
		// A *url.Error: the method, the URL and the cause, never the headers.
		return fmt.Errorf("brevo: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		return nil
	}

	answer, _ := io.ReadAll(io.LimitReader(resp.Body, maxErrorBody))
	detail := strings.TrimSpace(string(answer))
	if s.apiKey != "" {
		// Should an answer ever repeat the key, it still stays out of the error.
		detail = strings.ReplaceAll(detail, s.apiKey, "[redacted]")
	}
	if detail == "" {
		return fmt.Errorf("brevo answered %s", resp.Status)
	}
	return fmt.Errorf("brevo answered %s: %s", resp.Status, detail)
}

// brevoName cuts name to its first maxBrevoName characters (runes, not
// bytes, so a letter like ə stays whole), and drops a space that the cut
// leaves at the end. Brevo's docs give 70 as the most a name may have, so a
// longer one could make Brevo refuse the whole email.
func brevoName(name string) string {
	if utf8.RuneCountInString(name) <= maxBrevoName {
		return name
	}
	return strings.TrimRightFunc(string([]rune(name)[:maxBrevoName]), unicode.IsSpace)
}
