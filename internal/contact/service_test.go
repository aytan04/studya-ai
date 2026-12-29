package contact

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/aytan04/studya/internal/background"
	"github.com/aytan04/studya/internal/mail"
	"github.com/aytan04/studya/internal/observability/sentrytest"
	"github.com/aytan04/studya/internal/response"
)

// The inbox, the visitor's IP and their message in these tests.
const (
	testInbox = "team@example.com"
	testIP    = "192.0.2.1"
)

var testMessage = MessageRequest{
	Name:    "Ana Visitor",
	Email:   "ana@example.com",
	Subject: "Question about quizzes",
	Message: "Hello,\nhow do I share a quiz with my class?",
}

// savedMessage is a row of the fake repository.
type savedMessage struct {
	msg    MessageRequest
	ip     string
	status string
}

// fakeRepository keeps the messages in memory, as 'pending' until SetStatus.
// The id of a message is its place + 1. createErr and statusErr, when set,
// are what Create and SetStatus return instead.
type fakeRepository struct {
	mu        sync.Mutex
	saved     []savedMessage
	createErr error
	statusErr error
}

var _ Repository = (*fakeRepository)(nil)

func (f *fakeRepository) Create(_ context.Context, msg MessageRequest, ip string) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.createErr != nil {
		return 0, f.createErr
	}
	f.saved = append(f.saved, savedMessage{msg: msg, ip: ip, status: "pending"})
	return int64(len(f.saved)), nil
}

func (f *fakeRepository) SetStatus(_ context.Context, id int64, status string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.statusErr != nil {
		return f.statusErr
	}
	f.saved[id-1].status = status
	return nil
}

// rows returns a copy of the saved messages.
func (f *fakeRepository) rows() []savedMessage {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]savedMessage(nil), f.saved...)
}

// fakeMailer keeps the emails it gets. err, when set, is what Send returns
// instead; hook, when set, runs first, with Send's context.
type fakeMailer struct {
	mu   sync.Mutex
	sent []mail.Message
	err  error
	hook func(ctx context.Context)
}

var _ mail.Sender = (*fakeMailer)(nil)

func (f *fakeMailer) Send(ctx context.Context, m mail.Message) error {
	if f.hook != nil {
		f.hook(ctx)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return f.err
	}
	f.sent = append(f.sent, m)
	return nil
}

// emails returns a copy of the emails sent.
func (f *fakeMailer) emails() []mail.Message {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]mail.Message(nil), f.sent...)
}

// newTestService returns a service on repo and mailer that sends to inbox,
// and the buffer that gets its logs, one JSON object a line. Its background
// work runs at once, before Send returns.
func newTestService(repo *fakeRepository, mailer *fakeMailer, inbox string) (*Service, *bytes.Buffer) {
	var logs bytes.Buffer
	s := NewService(repo, mailer, inbox, slog.New(slog.NewJSONHandler(&logs, nil)))
	s.runAsync = func(work func()) { work() }
	return s, &logs
}

// logEntries decodes the log lines.
func logEntries(t *testing.T, logs *bytes.Buffer) []map[string]any {
	t.Helper()
	var entries []map[string]any
	for line := range strings.Lines(logs.String()) {
		var e map[string]any
		if err := json.Unmarshal([]byte(line), &e); err != nil {
			t.Fatalf("a log line is not JSON: %v: %s", err, line)
		}
		entries = append(entries, e)
	}
	return entries
}

// wantLog fails the test unless the logs hold one line at level with msg,
// and with each of the attributes in attrs. It returns that line.
func wantLog(t *testing.T, logs *bytes.Buffer, level, msg string, attrs map[string]any) map[string]any {
	t.Helper()
	for _, e := range logEntries(t, logs) {
		if e["level"] != level || e["msg"] != msg {
			continue
		}
		for k, v := range attrs {
			if e[k] != v {
				t.Errorf("log %q: %s = %v, want %v", msg, k, e[k], v)
			}
		}
		return e
	}
	t.Fatalf("no %s log %q in:\n%s", level, msg, logs.String())
	return nil
}

// wantNothingOfTheVisitor fails the test if the logs hold the visitor's
// name, address, subject or text: those stay in the database.
func wantNothingOfTheVisitor(t *testing.T, logs *bytes.Buffer) {
	t.Helper()
	for _, part := range []string{testMessage.Name, testMessage.Email, testMessage.Subject, "share a quiz"} {
		if strings.Contains(logs.String(), part) {
			t.Errorf("the log holds %q:\n%s", part, logs.String())
		}
	}
}

func TestSendSavesThenEmails(t *testing.T) {
	repo, mailer := &fakeRepository{}, &fakeMailer{}
	s, logs := newTestService(repo, mailer, testInbox)

	if err := s.Send(context.Background(), testMessage, testIP); err != nil {
		t.Fatalf("Send = %v, want nil", err)
	}

	rows := repo.rows()
	if len(rows) != 1 || rows[0].msg != testMessage || rows[0].ip != testIP {
		t.Fatalf("saved %+v, want the message from %s", rows, testIP)
	}
	want, err := mail.ContactEmail(testInbox, mail.ContactMessage{
		ID: 1, Name: testMessage.Name, Email: testMessage.Email, Subject: testMessage.Subject, Message: testMessage.Message,
	})
	if err != nil {
		t.Fatal(err)
	}
	if sent := mailer.emails(); len(sent) != 1 || !reflect.DeepEqual(sent[0], want) {
		t.Errorf("sent %+v, want the contact email of message 1", sent)
	}
	if rows := repo.rows(); rows[0].status != statusSent {
		t.Errorf("status = %q, want %q", rows[0].status, statusSent)
	}
	wantLog(t, logs, "INFO", "contact email sent", map[string]any{"contact_message_id": 1.0})
	wantNothingOfTheVisitor(t, logs)
}

// A bot fills the honeypot. It gets nil, as a person does, and nothing is
// saved or sent. Only the log tells, with the IP, so that a person whose
// browser filled the field by mistake can be found.
func TestSendDropsTheHoneypot(t *testing.T) {
	repo, mailer := &fakeRepository{}, &fakeMailer{}
	s, logs := newTestService(repo, mailer, testInbox)
	msg := testMessage
	msg.Website = "https://spam.example"

	if err := s.Send(context.Background(), msg, testIP); err != nil {
		t.Fatalf("Send = %v, want nil", err)
	}
	if rows, sent := repo.rows(), mailer.emails(); len(rows) != 0 || len(sent) != 0 {
		t.Errorf("saved %+v and sent %+v, want nothing", rows, sent)
	}
	wantLog(t, logs, "INFO", "contact message dropped: the honeypot field is filled", map[string]any{"ip": testIP})
	wantNothingOfTheVisitor(t, logs)
}

// The email fails in the background: the visitor already has their answer,
// so Send still returns nil. The row becomes 'failed', and the log says why,
// with the message's id, and nothing that the visitor wrote.
func TestSendEmailFails(t *testing.T) {
	events := sentrytest.Start(t)
	repo := &fakeRepository{}
	mailer := &fakeMailer{err: errors.New("brevo answered 502 Bad Gateway")}
	s, logs := newTestService(repo, mailer, testInbox)

	if err := s.Send(context.Background(), testMessage, testIP); err != nil {
		t.Fatalf("Send = %v, want nil", err)
	}
	if rows := repo.rows(); len(rows) != 1 || rows[0].status != statusFailed {
		t.Errorf("saved %+v, want one row, %q", rows, statusFailed)
	}
	wantLog(t, logs, "ERROR", "cannot send the contact email", map[string]any{
		"contact_message_id": 1.0,
		"error":              "brevo answered 502 Bad Gateway",
	})
	wantNothingOfTheVisitor(t, logs)
	// Sentry gets it too, as a warning.
	if e := events.One(t); e.Level != "warning" || e.Tags["email"] != "send the contact email" {
		t.Errorf("the event: level %q, tags %v", e.Level, e.Tags)
	}
}

// In development CONTACT_TO_EMAIL may be empty: the message is saved, nothing
// is sent, the row is 'failed', and a warning says why.
func TestSendWithoutAnInbox(t *testing.T) {
	repo, mailer := &fakeRepository{}, &fakeMailer{}
	s, logs := newTestService(repo, mailer, "")

	if err := s.Send(context.Background(), testMessage, testIP); err != nil {
		t.Fatalf("Send = %v, want nil", err)
	}
	if sent := mailer.emails(); len(sent) != 0 {
		t.Errorf("sent %+v, want nothing", sent)
	}
	if rows := repo.rows(); len(rows) != 1 || rows[0].status != statusFailed {
		t.Errorf("saved %+v, want one row, %q", rows, statusFailed)
	}
	wantLog(t, logs, "WARN", "CONTACT_TO_EMAIL is not set: the contact message is saved, not sent",
		map[string]any{"contact_message_id": 1.0})
}

// A message that cannot be saved is not sent either: Send returns the error,
// which keeps its cause. A check the database refuses stays a 400; anything
// else is a 500.
func TestSendCannotSave(t *testing.T) {
	for _, tt := range []struct {
		name   string
		err    error
		status int
	}{
		{"database down", errors.New("connection refused"), http.StatusInternalServerError},
		{"a CHECK refuses the row", &pgconn.PgError{Code: "23514"}, http.StatusBadRequest},
	} {
		t.Run(tt.name, func(t *testing.T) {
			repo, mailer := &fakeRepository{createErr: tt.err}, &fakeMailer{}
			s, _ := newTestService(repo, mailer, testInbox)
			s.runAsync = func(func()) { t.Error("Send started the email of a message it did not save") }

			err := s.Send(context.Background(), testMessage, testIP)
			if !errors.Is(err, tt.err) {
				t.Fatalf("Send = %v, want it to wrap %v", err, tt.err)
			}
			if got := response.FromError(err).Status; got != tt.status {
				t.Errorf("the client gets %d, want %d", got, tt.status)
			}
			if sent := mailer.emails(); len(sent) != 0 {
				t.Errorf("sent %+v, want nothing", sent)
			}
		})
	}
}

// The email went out, but its status cannot be saved: the log says so.
func TestSendCannotSaveTheStatus(t *testing.T) {
	repo := &fakeRepository{statusErr: errors.New("connection refused")}
	mailer := &fakeMailer{}
	s, logs := newTestService(repo, mailer, testInbox)

	if err := s.Send(context.Background(), testMessage, testIP); err != nil {
		t.Fatalf("Send = %v, want nil", err)
	}
	if sent := mailer.emails(); len(sent) != 1 {
		t.Errorf("sent %d emails, want 1", len(sent))
	}
	wantLog(t, logs, "ERROR", "cannot save the status of the contact message", map[string]any{
		"contact_message_id": 1.0,
		"status":             statusSent,
		"error":              "connection refused",
	})
}

// The email is sent after Send has returned: with NewService's own runAsync,
// in a goroutine of its own. The visitor does not wait for the mail server.
func TestSendDoesNotWaitForTheEmail(t *testing.T) {
	release := make(chan struct{})
	repo := &fakeRepository{}
	mailer := &fakeMailer{hook: func(context.Context) { <-release }}
	s := NewService(repo, mailer, testInbox, slog.New(slog.DiscardHandler))

	returned := make(chan error, 1)
	go func() { returned <- s.Send(context.Background(), testMessage, testIP) }()
	select {
	case err := <-returned:
		if err != nil {
			t.Fatalf("Send = %v, want nil", err)
		}
	case <-time.After(5 * time.Second):
		close(release)
		t.Fatal("Send waited for the email")
	}
	if sent := mailer.emails(); len(sent) != 0 {
		t.Fatalf("sent %d emails before the mail server answered", len(sent))
	}

	close(release)
	deadline := time.Now().Add(5 * time.Second)
	for repo.rows()[0].status != statusSent {
		if time.Now().After(deadline) {
			t.Fatalf("status %q 5 seconds after the mail server answered, want %q", repo.rows()[0].status, statusSent)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// The email's work keeps the request's values, such as its id, but not its
// end: the request is over by then. It has 30 seconds of its own.
func TestTheEmailOutlivesTheRequest(t *testing.T) {
	var (
		gotErr      error
		gotID       string
		gotDeadline time.Time
	)
	mailer := &fakeMailer{hook: func(ctx context.Context) {
		gotErr, gotID = ctx.Err(), response.RequestIDFrom(ctx)
		gotDeadline, _ = ctx.Deadline()
	}}
	s, _ := newTestService(&fakeRepository{}, mailer, testInbox)
	ctx, cancel := context.WithCancel(response.WithRequestID(context.Background(), "req-1"))
	cancel() // the request has ended

	if err := s.Send(ctx, testMessage, testIP); err != nil {
		t.Fatalf("Send = %v, want nil", err)
	}
	if gotErr != nil || gotID != "req-1" {
		t.Errorf("the email's context: err %v, request id %q; want no error, req-1", gotErr, gotID)
	}
	if left := time.Until(gotDeadline); left <= 25*time.Second || left > backgroundTimeout {
		t.Errorf("the email's context ends in %v, want about %v", left, backgroundTimeout)
	}
}

// A panic in the email's work is caught and logged: nothing else would
// catch it, and it would stop the server.
func TestAPanicInTheEmailIsLogged(t *testing.T) {
	events := sentrytest.Start(t)
	repo := &fakeRepository{}
	mailer := &fakeMailer{hook: func(context.Context) { panic("boom") }}
	s, logs := newTestService(repo, mailer, testInbox)

	if err := s.Send(context.Background(), testMessage, testIP); err != nil {
		t.Fatalf("Send = %v, want nil", err)
	}
	e := wantLog(t, logs, "ERROR", "panic recovered in background job", map[string]any{"job": "send the contact email", "panic": "boom"})
	if stack, _ := e["stack"].(string); !strings.Contains(stack, "contact.(*Service).deliver") {
		t.Errorf("the log's stack does not show deliver:\n%s", stack)
	}
	// It never got to record a status.
	if rows := repo.rows(); rows[0].status != "pending" {
		t.Errorf("status = %q, want pending", rows[0].status)
	}
	if e := events.One(t); e.Level != "fatal" || e.Tags["component"] != "email" || e.Message != "boom" {
		t.Errorf("the event: level %q, tags %v, message %q", e.Level, e.Tags, e.Message)
	}
}

// With SetBackground, the email runs on the server's jobs, so the server
// can wait for it before it stops.
func TestSetBackground(t *testing.T) {
	release := make(chan struct{})
	mailer := &fakeMailer{hook: func(context.Context) { <-release }}
	s := NewService(&fakeRepository{}, mailer, testInbox, slog.New(slog.DiscardHandler))
	jobs := &background.Jobs{}
	s.SetBackground(jobs)

	if err := s.Send(context.Background(), testMessage, testIP); err != nil {
		t.Fatalf("Send = %v, want nil", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if err := jobs.Wait(ctx); err == nil {
		t.Fatal("jobs.Wait did not wait for the email")
	}
	close(release)
	ctx, cancel = context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := jobs.Wait(ctx); err != nil {
		t.Fatalf("jobs.Wait = %v after the email ended", err)
	}
	if sent := mailer.emails(); len(sent) != 1 {
		t.Errorf("sent %d emails, want 1", len(sent))
	}
}
