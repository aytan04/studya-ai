package server_test

import (
	"context"
	"crypto/rand"
	"errors"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/aytan04/studya/internal/mail"
	"github.com/aytan04/studya/internal/observability/sentrytest"
	"github.com/aytan04/studya/internal/server"
	"github.com/aytan04/studya/internal/server/servertest"
	"github.com/aytan04/studya/internal/testutil"
)

// The contact form through the real router, on the test database. Its rows
// belong to no user, so NewUser's cleanup cannot delete them: each test
// writes from an address of its own, and deletes that address's rows at its
// end.

// contactThanks is the whole answer to a message that passes the checks.
const contactThanks = `{"success":true,"data":{"message":"Thanks! We will reply to your email soon."}}`

// contactSender returns an address that no other test writes from, and
// deletes the contact messages from it when the test ends.
func contactSender(t *testing.T, srv *servertest.Server) string {
	t.Helper()
	email := "contact-" + strings.ToLower(rand.Text()[:12]) + "@example.com"
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if _, err := srv.Pool.Exec(ctx, "DELETE FROM contact_messages WHERE email = $1", email); err != nil {
			t.Errorf("delete the contact messages of %s: %v", email, err)
		}
	})
	return email
}

// contactBody is a message from email; website is the honeypot.
func contactBody(email, website string) string {
	return `{"name": " Ana\r\nVisitor ", "email": "` + email + `", "subject": "Question about quizzes",
		"message": "Hello team,\r\nhow do I share a quiz?", "website": "` + website + `"}`
}

// contactRow is a row of contact_messages, as a test reads it back.
type contactRow struct {
	id                             int64
	name, subject, message, status string
	ip                             *string
}

// contactRows returns the messages from email, the oldest first, once the
// emails that the requests started have been sent.
func contactRows(t *testing.T, srv *servertest.Server, email string) []contactRow {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := srv.Background.Wait(ctx); err != nil {
		t.Fatalf("the contact emails were not sent in 10 seconds: %v", err)
	}
	rows, err := srv.Pool.Query(ctx, `SELECT id, name, subject, message, status, ip
		FROM contact_messages WHERE email = $1 ORDER BY id`, email)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var got []contactRow
	for rows.Next() {
		var r contactRow
		if err := rows.Scan(&r.id, &r.name, &r.subject, &r.message, &r.status, &r.ip); err != nil {
			t.Fatal(err)
		}
		got = append(got, r)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return got
}

// A message is saved clean, with the client's IP, then emailed to the
// inbox, with the visitor as the reply-to; then its row is 'sent'. The log
// holds nothing that the visitor wrote.
func TestContactForm(t *testing.T) {
	var logs lockedLog
	srv := servertest.New(t, servertest.Options{Logger: slog.New(slog.NewTextHandler(&logs, nil))})
	email := contactSender(t, srv)

	res := testutil.Do(t, srv, http.MethodPost, "/api/v1/contact", "", contactBody(email, ""))
	testutil.MustStatus(t, res, http.StatusOK)
	if string(res.Body) != contactThanks {
		t.Errorf("body = %s, want %s", res.Body, contactThanks)
	}

	rows := contactRows(t, srv, email)
	if len(rows) != 1 {
		t.Fatalf("%d rows from %s, want 1", len(rows), email)
	}
	r := rows[0]
	if r.name != "Ana Visitor" || r.subject != "Question about quizzes" || r.message != "Hello team,\nhow do I share a quiz?" ||
		r.ip == nil || *r.ip != "192.0.2.1" || r.status != "sent" {
		t.Errorf("row = %+v (ip %v), want the clean message from 192.0.2.1, sent", r, r.ip)
	}

	// One email, to the inbox: none to the visitor, whose address anyone
	// could have typed.
	sent := srv.Mail.Sent()
	if len(sent) != 1 || sent[0].ToEmail != servertest.ContactInbox {
		t.Fatalf("sent %+v, want one email, to %s", sent, servertest.ContactInbox)
	}
	m := sent[0]
	if m.ReplyToEmail != email || m.ReplyToName != "Ana Visitor" || m.Subject != "[studya contact] Question about quizzes" {
		t.Errorf("email: reply-to %q <%s>, subject %q", m.ReplyToName, m.ReplyToEmail, m.Subject)
	}
	for _, part := range []string{"\nHello team,\nhow do I share a quiz?\n", "This is contact message " + strconv.FormatInt(r.id, 10) + "."} {
		if !strings.Contains(m.Text, part) {
			t.Errorf("the email's text lacks %q:\n%s", part, m.Text)
		}
	}
	for _, part := range []string{email, "Ana Visitor", "share a quiz", "Question about quizzes"} {
		if strings.Contains(logs.String(), part) {
			t.Errorf("the log holds %q:\n%s", part, logs.String())
		}
	}
}

// The visitor's markup is only text. In the email's HTML it is escaped, so
// no <script> of theirs runs in the team's mail program; the text version of
// the email has it as typed, since plain text runs nothing.
func TestContactEscapesTheVisitor(t *testing.T) {
	srv := servertest.New(t, servertest.Options{})
	email := contactSender(t, srv)
	body := `{"name": "Ana <b>Bold</b>", "email": "` + email + `", "subject": "Hi <i>there</i>",
		"message": "Look: <script>alert(\"hi\")</script>", "website": ""}`

	testutil.MustStatus(t, testutil.Do(t, srv, http.MethodPost, "/api/v1/contact", "", body), http.StatusOK)

	if rows := contactRows(t, srv, email); len(rows) != 1 || rows[0].status != "sent" {
		t.Fatalf("rows %+v, want one, sent", rows)
	}
	sent := srv.Mail.Sent()
	if len(sent) != 1 {
		t.Fatalf("%d emails, want 1", len(sent))
	}
	m := sent[0]
	for _, markup := range []string{"<script", "<b>", "<i>"} {
		if strings.Contains(m.HTML, markup) {
			t.Errorf("the visitor's %s is markup in the HTML:\n%s", markup, m.HTML)
		}
	}
	for _, escaped := range []string{
		"Look: &lt;script&gt;alert(&#34;hi&#34;)&lt;/script&gt;",
		"Ana &lt;b&gt;Bold&lt;/b&gt;",
		"Hi &lt;i&gt;there&lt;/i&gt;",
	} {
		if !strings.Contains(m.HTML, escaped) {
			t.Errorf("the HTML lacks %q:\n%s", escaped, m.HTML)
		}
	}
	if !strings.Contains(m.Text, `Look: <script>alert("hi")</script>`) {
		t.Errorf("the text version lacks the message as typed:\n%s", m.Text)
	}
}

// A line break in the subject could start a new header line of the email
// ("Bcc: …"). CR and LF are taken out: the row and the email's subject are
// one line.
func TestContactSubjectStaysOnOneLine(t *testing.T) {
	srv := servertest.New(t, servertest.Options{})
	email := contactSender(t, srv)
	body := `{"name": "Ana", "email": "` + email + `", "subject": "Hi\r\nBcc: x@y.z",
		"message": "Hello team, a question.", "website": ""}`

	testutil.MustStatus(t, testutil.Do(t, srv, http.MethodPost, "/api/v1/contact", "", body), http.StatusOK)

	if rows := contactRows(t, srv, email); len(rows) != 1 || rows[0].subject != "Hi Bcc: x@y.z" {
		t.Errorf("rows %+v, want one, with the subject on one line", rows)
	}
	sent := srv.Mail.Sent()
	if len(sent) != 1 || sent[0].Subject != "[studya contact] Hi Bcc: x@y.z" || strings.ContainsAny(sent[0].Subject, "\r\n") {
		t.Errorf("emails %+v, want one, its subject on one line", sent)
	}
}

// A message of 9 characters, once trimmed, is too short: 400, with the
// field that is wrong, and nothing is saved or sent.
func TestContactMessageTooShort(t *testing.T) {
	srv := servertest.New(t, servertest.Options{})
	email := contactSender(t, srv)
	body := `{"name": "Ana", "email": "` + email + `", "subject": "Hi", "message": " 012345678 ", "website": ""}`

	res := testutil.MustFail(t, testutil.Do(t, srv, http.MethodPost, "/api/v1/contact", "", body),
		http.StatusBadRequest, "Validation failed")
	if !strings.Contains(string(res.Body), `"errors":[{"field":"message","message":"must be at least 10"}]`) {
		t.Errorf("body %s, want the message's field error only", res.Body)
	}
	if rows := contactRows(t, srv, email); len(rows) != 0 || len(srv.Mail.Sent()) != 0 {
		t.Errorf("%d rows and %d emails, want none", len(rows), len(srv.Mail.Sent()))
	}
}

// A bot that fills the honeypot gets the same status and body as a person,
// and nothing is saved or sent for it.
func TestContactHoneypot(t *testing.T) {
	srv := servertest.New(t, servertest.Options{})
	person, bot := contactSender(t, srv), contactSender(t, srv)

	personRes := testutil.Do(t, srv, http.MethodPost, "/api/v1/contact", "", contactBody(person, ""))
	botRes := testutil.Do(t, srv, http.MethodPost, "/api/v1/contact", "", contactBody(bot, "https://spam.example"))
	if botRes.Status != personRes.Status || string(botRes.Body) != string(personRes.Body) {
		t.Errorf("the bot got %s,\nthe person %s", botRes, personRes)
	}
	if rows := contactRows(t, srv, bot); len(rows) != 0 {
		t.Errorf("saved %+v for the bot, want nothing", rows)
	}
	if rows := contactRows(t, srv, person); len(rows) != 1 {
		t.Errorf("saved %d rows for the person, want 1", len(rows))
	}
	for _, m := range srv.Mail.Sent() {
		if m.ReplyToEmail == bot {
			t.Errorf("an email went out for the bot: %+v", m)
		}
	}
}

// 3 messages an hour per IP; the 4th gets 429. A message that the honeypot
// drops counts too: so a bot sees the same 429 as a person. A 429 is the
// client's: nothing goes to Sentry.
func TestContactRateLimit(t *testing.T) {
	events := sentrytest.Start(t)
	srv := servertest.New(t, servertest.Options{RateLimit: true})
	email := contactSender(t, srv)

	for i, website := range []string{"", "https://spam.example", ""} {
		res := testutil.Do(t, srv, http.MethodPost, "/api/v1/contact", "", contactBody(email, website))
		if res.Status != http.StatusOK {
			t.Fatalf("message %d: %s; want 200", i+1, res)
		}
	}
	res := testutil.MustFail(t, testutil.Do(t, srv, http.MethodPost, "/api/v1/contact", "", contactBody(email, "")),
		http.StatusTooManyRequests, "Too many requests, try again later")
	if res.Header.Get("Retry-After") == "" || res.Header.Get("X-RateLimit-Limit") != "3" {
		t.Errorf("headers %v, want Retry-After and X-RateLimit-Limit: 3", res.Header)
	}
	if rows := contactRows(t, srv, email); len(rows) != 2 {
		t.Errorf("%d rows, want the 2 messages that were not the bot's", len(rows))
	}
	events.None(t)
}

// failingMailer refuses every email, as Brevo does when it is down.
type failingMailer struct{}

func (failingMailer) Send(context.Context, mail.Message) error {
	return errors.New("brevo answered 503 Service Unavailable")
}

// The visitor gets their answer before the email is tried. When it fails,
// or when there is no inbox (development), the row says 'failed'.
func TestContactEmailNotSent(t *testing.T) {
	tests := []struct {
		name   string
		change func(*server.Deps)
	}{
		{"the mail server refuses it", func(d *server.Deps) { d.Mailer = failingMailer{} }},
		{"no CONTACT_TO_EMAIL", func(d *server.Deps) { d.Config.ContactToEmail = "" }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv := servertest.New(t, servertest.Options{Change: tt.change})
			email := contactSender(t, srv)

			res := testutil.Do(t, srv, http.MethodPost, "/api/v1/contact", "", contactBody(email, ""))
			testutil.MustStatus(t, res, http.StatusOK)
			if rows := contactRows(t, srv, email); len(rows) != 1 || rows[0].status != "failed" {
				t.Errorf("rows %+v, want one, failed", rows)
			}
			if sent := srv.Mail.Sent(); len(sent) != 0 {
				t.Errorf("the mailbox got %+v, want nothing", sent)
			}
		})
	}
}
